package katabira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-lambda-go/events"
)

// rejectTerminalRunStore accepts every record except terminal run.json writes
// while the simulated outage is active.
type rejectTerminalRunStore struct {
	*memRunStore
	reject bool
}

func (s *rejectTerminalRunStore) put(ctx context.Context, id, name string, data []byte) error {
	if name == "run.json" && s.reject {
		var record struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(data, &record); err != nil {
			return err
		}
		if record.Status == "success" || record.Status == "failed" {
			return errors.New("terminal status write unavailable")
		}
	}
	return s.memRunStore.put(ctx, id, name, data)
}

func TestQueueRedeliveryPublishesLocalRunResult(t *testing.T) {
	for _, name := range []string{"Cloud Tasks success", "Cloud Tasks failed", "SQS Lambda success"} {
		t.Run(name, func(t *testing.T) {
			store := &rejectTerminalRunStore{
				memRunStore: &memRunStore{loc: runStoreLocation{uri: "mem://test"}, objects: map[string][]byte{}},
				reject:      true,
			}
			var project, id string
			var deliversAndAcknowledges func() bool
			status := "success"
			if name == "SQS Lambda success" {
				f := newSQSServeFixture(t, &fakeSQS{})
				project = f.project
				var body string
				id, body = f.message(t, "/hook", `{"request":"hi"}`)
				ep, _ := f.server.endpoint("/hook")
				ep.plan.store = store
				event := events.SQSEvent{Records: []events.SQSMessage{{MessageId: "delivery", Body: body, EventSource: "aws:sqs"}}}
				deliversAndAcknowledges = func() bool {
					resp := f.server.sqs.handleEvent(t.Context(), f.server, f.work, event)
					if len(resp.BatchItemFailures) != 0 && (len(resp.BatchItemFailures) != 1 || resp.BatchItemFailures[0].ItemIdentifier != "delivery") {
						t.Fatalf("unexpected batch response: %+v", resp)
					}
					return len(resp.BatchItemFailures) == 0
				}
			} else {
				t.Setenv("KATABIRA_TEST_COUNT", filepath.Join(t.TempDir(), "count"))
				node := countingNode
				if name == "Cloud Tasks failed" {
					status = "failed"
					node = "echo ran >> \"$KATABIRA_TEST_COUNT\"\nexit 1\n"
				}
				f := newCloudTasksServeFixture(t,
					"config-version: v0\nname: test\nrun: {timeout: 10m}\nendpoints:\n  - path: /hook\n    auth: {type: none}\n",
					map[string]string{"nodes/a.sh": node},
				)
				project = f.project
				msg := f.newMessage(t, "/hook", "go")
				id = msg.RunID
				ep, _ := f.server.endpoint("/hook")
				ep.plan.store = store
				deliversAndAcknowledges = func() bool {
					w := f.deliver(t, msg)
					switch w.Code {
					case http.StatusOK:
						return true
					case http.StatusInternalServerError:
						return false
					default:
						t.Fatalf("unexpected delivery response: %d %s", w.Code, w.Body)
						return false
					}
				}
			}

			// Both the original delivery and a redelivery during the outage
			// must remain unacknowledged, with only one execution.
			for i := range 2 {
				if deliversAndAcknowledges() {
					t.Fatalf("delivery %d acknowledged with an unpublished result", i+1)
				}
				if got := readRunStatus(t, project, id); got != status {
					t.Fatalf("local status = %q, want %q", got, status)
				}
			}
			store.reject = false
			if !deliversAndAcknowledges() {
				t.Fatal("redelivery was not acknowledged after recovery")
			}
			// A worker without the local copy now sees the shared result.
			if err := os.RemoveAll(runDirectory(project, id)); err != nil {
				t.Fatal(err)
			}
			if !deliversAndAcknowledges() {
				t.Fatal("redelivery without local records was not acknowledged")
			}
			if got, err := settledRunStatus(t.Context(), store, runDirectory(project, id)); err != nil || got != status {
				t.Fatalf("shared status = %q, %v; want %q", got, err, status)
			}
			if got := countLines(t, mustEnv(t, "KATABIRA_TEST_COUNT")); got != 1 {
				t.Fatalf("node ran %d times, want 1", got)
			}
		})
	}
}
