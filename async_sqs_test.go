package katabira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"gopkg.in/yaml.v3"
)

// fakeSQS is an in-memory queue. Sent messages wait in pending until a
// receive call takes them; deleted and visibility changes are recorded.
type fakeSQS struct {
	mu          sync.Mutex
	sent        []string
	pending     []types.Message
	deleted     []string
	visibility  map[string][]int32
	sendErr     error
	maxSize     string
	visTimeout  string
	nextID      int
	receiveCall chan struct{}
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, aws.ToString(in.MessageBody))
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	return &sqs.SendMessageOutput{MessageId: aws.String("m")}, nil
}

func (f *fakeSQS) enqueue(body string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := "msg-" + strconv.Itoa(f.nextID)
	f.pending = append(f.pending, types.Message{MessageId: aws.String(id), ReceiptHandle: aws.String("rh-" + id), Body: aws.String(body)})
	return id
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	n := min(int(in.MaxNumberOfMessages), len(f.pending))
	messages := f.pending[:n]
	f.pending = f.pending[n:]
	f.mu.Unlock()
	if f.receiveCall != nil {
		select {
		case f.receiveCall <- struct{}{}:
		default:
		}
	}
	if len(messages) == 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return &sqs.ReceiveMessageOutput{Messages: messages}, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, aws.ToString(in.ReceiptHandle))
	return &sqs.DeleteMessageOutput{}, nil
}

func (f *fakeSQS) ChangeMessageVisibility(_ context.Context, in *sqs.ChangeMessageVisibilityInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.visibility == nil {
		f.visibility = map[string][]int32{}
	}
	f.visibility[aws.ToString(in.ReceiptHandle)] = append(f.visibility[aws.ToString(in.ReceiptHandle)], in.VisibilityTimeout)
	return &sqs.ChangeMessageVisibilityOutput{}, nil
}

func (f *fakeSQS) GetQueueAttributes(context.Context, *sqs.GetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	attrs := map[string]string{}
	if f.maxSize != "" {
		attrs["MaximumMessageSize"] = f.maxSize
	}
	if f.visTimeout != "" {
		attrs["VisibilityTimeout"] = f.visTimeout
	}
	return &sqs.GetQueueAttributesOutput{Attributes: attrs}, nil
}

func (f *fakeSQS) deletedHandles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

const sqsProfile = `profiles:
  main:
    providers:
      ollama: {}
    async:
      type: sqs
      queue-url: https://sqs.ap-northeast-1.amazonaws.com/123456789012/katabira
`

const sqsKatabiraYML = "config-version: v0\nname: test\nrun: {timeout: 10m}\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    input:\n      - {name: request, type: string}\n  - path: /sync\n    invocation: sync\n    auth: {type: none}\n"

type sqsServeFixture struct {
	project string
	server  *preparedServer
	queue   *fakeSQS
	handler http.Handler
	work    *sync.WaitGroup
}

func newSQSServeFixture(t *testing.T, queue *fakeSQS) *sqsServeFixture {
	t.Helper()
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("KATABIRA_TEST_COUNT", count)
	project := writeProject(t, map[string]string{"katabira.yml": sqsKatabiraYML, "profiles.yml": sqsProfile, "nodes/a.sh": countingNode})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.close)
	if server.sqs == nil {
		t.Fatal("profile did not select SQS")
	}
	server.sqs.client = queue
	if err := server.sqs.connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	f := &sqsServeFixture{project: project, server: server, queue: queue, work: &sync.WaitGroup{}}
	f.handler = newWebhookHandler(t.Context(), server, f.work, server.sqs)
	return f
}

func (f *sqsServeFixture) message(t *testing.T, endpoint, input string) (string, string) {
	t.Helper()
	id, err := newRunID()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(asyncRunMessage{RunFormatVersion: runFormatVersion, RunID: id, Endpoint: endpoint, InputMediaType: "application/json", Input: []byte(input)})
	if err != nil {
		t.Fatal(err)
	}
	return id, string(data)
}

func TestPrepareSQSRunQueue(t *testing.T) {
	t.Setenv("KATABIRA_TEST_QUEUE_URL", "https://sqs.us-east-1.amazonaws.com/000000000000/from-env")
	tests := []struct {
		name    string
		section string
		wantURL string
		wantErr string
	}{
		{name: "queue-url", section: "type: sqs\nqueue-url: https://sqs.us-east-1.amazonaws.com/1/q", wantURL: "https://sqs.us-east-1.amazonaws.com/1/q"},
		{name: "env() で指定", section: "type: sqs\nqueue-url: \"{{ env('KATABIRA_TEST_QUEUE_URL') }}\"", wantURL: "https://sqs.us-east-1.amazonaws.com/000000000000/from-env"},
		{name: "ローカルのエミュレーター", section: "type: sqs\nqueue-url: http://localhost:9324/000000000000/q", wantURL: "http://localhost:9324/000000000000/q"},
		{name: "queue-url なし", section: "type: sqs", wantErr: "queue-url is required"},
		{name: "キューのパスがない", section: "type: sqs\nqueue-url: https://sqs.us-east-1.amazonaws.com/", wantErr: "queue-url must be a queue URL"},
		{name: "キュー名だけ", section: "type: sqs\nqueue-url: katabira", wantErr: "queue-url must be a queue URL"},
		{name: "未知のキー", section: "type: sqs\nqueue-url: https://sqs.us-east-1.amazonaws.com/1/q\nqueue: x", wantErr: "queue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(tt.section), &doc); err != nil {
				t.Fatal(err)
			}
			q, err := prepareAsyncQueue(doc.Content[0], []string{"/hook"}, 10*time.Minute)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if q.sqs == nil || q.cloudTasks != nil {
				t.Fatalf("queue = %+v, want SQS", q)
			}
			if q.sqs.queueURL != tt.wantURL {
				t.Fatalf("queue url %q, want %q", q.sqs.queueURL, tt.wantURL)
			}
		})
	}
}

func TestSQSConnectReadsQueueAttributes(t *testing.T) {
	q := &sqsRunQueue{queueURL: "https://sqs.us-east-1.amazonaws.com/1/q", maxMessageBytes: sqsDefaultMaxMessageBytes, client: &fakeSQS{maxSize: "1048576", visTimeout: "900"}}
	if err := q.connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if q.maxMessageBytes != 1<<20 || q.visibilityTimeout != 15*time.Minute {
		t.Fatalf("max %d visibility %s", q.maxMessageBytes, q.visibilityTimeout)
	}
	q.client = &fakeSQS{maxSize: "big"}
	if err := q.connect(t.Context()); err == nil || !strings.Contains(err.Error(), "MaximumMessageSize") {
		t.Fatalf("error = %v", err)
	}
}

func TestSQSSubmitsAcceptedRun(t *testing.T) {
	f := newSQSServeFixture(t, &fakeSQS{})
	r := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(`{"request":"hi"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("webhook: %d %s", w.Code, w.Body)
	}
	if len(f.queue.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(f.queue.sent))
	}
	var message asyncRunMessage
	if err := json.Unmarshal([]byte(f.queue.sent[0]), &message); err != nil {
		t.Fatal(err)
	}
	if message.Endpoint != "/hook" || string(message.Input) != `{"request":"hi"}` || message.InputMediaType != "application/json" {
		t.Fatalf("message = %+v", message)
	}
	if got := readRunStatus(t, f.project, message.RunID); got != "accepted" {
		t.Fatalf("run status %q, want accepted", got)
	}
	if n := countLines(t, mustEnv(t, "KATABIRA_TEST_COUNT")); n != 0 {
		t.Fatalf("node ran %d times on submit", n)
	}
}

func mustEnv(t *testing.T, key string) string {
	t.Helper()
	v, ok := os.LookupEnv(key)
	if !ok {
		t.Fatalf("%s is not set", key)
	}
	return v
}

func TestSQSSubmitFailures(t *testing.T) {
	t.Run("大きすぎる本文は 413", func(t *testing.T) {
		f := newSQSServeFixture(t, &fakeSQS{maxSize: "64"})
		r := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(`{"request":"`+strings.Repeat("x", 100)+`"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
		if len(f.queue.sent) != 0 {
			t.Fatalf("sent %d messages", len(f.queue.sent))
		}
	})
	t.Run("送信の失敗は run を failed にする", func(t *testing.T) {
		f := newSQSServeFixture(t, &fakeSQS{sendErr: errors.New("boom")})
		r := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(`{"request":"hi"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
		var message asyncRunMessage
		if err := json.Unmarshal([]byte(f.queue.sent[0]), &message); err != nil {
			t.Fatal(err)
		}
		if got := readRunStatus(t, f.project, message.RunID); got != "failed" {
			t.Fatalf("run status %q, want failed", got)
		}
	})
}

func TestSQSHandleEvent(t *testing.T) {
	f := newSQSServeFixture(t, &fakeSQS{})
	okID, okBody := f.message(t, "/hook", `{"request":"hi"}`)
	_, syncBody := f.message(t, "/sync", `{"request":"hi"}`)
	event := events.SQSEvent{Records: []events.SQSMessage{
		{MessageId: "ok", Body: okBody, EventSource: "aws:sqs"},
		{MessageId: "broken", Body: "{", EventSource: "aws:sqs"},
		{MessageId: "sync-endpoint", Body: syncBody, EventSource: "aws:sqs"},
	}}
	response := f.server.sqs.handleEvent(t.Context(), f.server, f.work, event)
	var failed []string
	for _, item := range response.BatchItemFailures {
		failed = append(failed, item.ItemIdentifier)
	}
	if strings.Join(failed, ",") != "broken,sync-endpoint" {
		t.Fatalf("batch item failures %v", failed)
	}
	if got := readRunStatus(t, f.project, okID); got != "success" {
		t.Fatalf("run status %q, want success", got)
	}
	count := mustEnv(t, "KATABIRA_TEST_COUNT")
	if n := countLines(t, count); n != 1 {
		t.Fatalf("node ran %d times", n)
	}

	// A redelivery of a settled run is acknowledged without running it.
	response = f.server.sqs.handleEvent(t.Context(), f.server, f.work, events.SQSEvent{Records: []events.SQSMessage{{MessageId: "again", Body: okBody, EventSource: "aws:sqs"}}})
	if len(response.BatchItemFailures) != 0 {
		t.Fatalf("redelivery failures %v", response.BatchItemFailures)
	}
	if n := countLines(t, count); n != 1 {
		t.Fatalf("node ran %d times after redelivery", n)
	}

	// With every slot taken, the message is delivered again later.
	slots := f.server.runSlots()
	for range cap(slots) {
		slots <- struct{}{}
	}
	_, busyBody := f.message(t, "/hook", `{"request":"hi"}`)
	response = f.server.sqs.handleEvent(t.Context(), f.server, f.work, events.SQSEvent{Records: []events.SQSMessage{{MessageId: "busy", Body: busyBody, EventSource: "aws:sqs"}}})
	if len(response.BatchItemFailures) != 1 || response.BatchItemFailures[0].ItemIdentifier != "busy" {
		t.Fatalf("busy failures %v", response.BatchItemFailures)
	}
	for range cap(slots) {
		<-slots
	}

	// While the server stops, messages are left for redelivery.
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	response = f.server.sqs.handleEvent(stopped, f.server, f.work, events.SQSEvent{Records: []events.SQSMessage{{MessageId: "stopping", Body: busyBody, EventSource: "aws:sqs"}}})
	if len(response.BatchItemFailures) != 1 {
		t.Fatalf("stopping failures %v", response.BatchItemFailures)
	}
	if out, err := json.Marshal(response); err != nil || !strings.Contains(string(out), `"batchItemFailures":[{"itemIdentifier":"stopping"}]`) {
		t.Fatalf("response JSON %s %v", out, err)
	}
}

func TestSQSPollExecutesAndDeletes(t *testing.T) {
	queue := &fakeSQS{visTimeout: "2"}
	f := newSQSServeFixture(t, queue)
	id, body := f.message(t, "/hook", `{"request":"hi"}`)
	queue.enqueue(body)
	queue.enqueue("not a message")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.server.sqs.poll(ctx, f.server, f.work)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(queue.deletedHandles()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("message was not deleted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	f.work.Wait()
	if got := queue.deletedHandles(); len(got) != 1 || got[0] != "rh-msg-1" {
		t.Fatalf("deleted %v", got)
	}
	if got := readRunStatus(t, f.project, id); got != "success" {
		t.Fatalf("run status %q, want success", got)
	}
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if got := queue.visibility["rh-msg-2"]; len(got) != 1 || got[0] != int32(sqsRetryVisibility.Seconds()) {
		t.Fatalf("visibility of the broken message %v", got)
	}
}

func TestSQSEventRecords(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    bool
	}{
		{name: "SQS", payload: `{"Records":[{"messageId":"1","eventSource":"aws:sqs","body":"x"}]}`, want: true},
		{name: "Function URL", payload: `{"version":"2.0","rawPath":"/hook","requestContext":{"http":{"method":"POST"}}}`},
		{name: "SNS", payload: `{"Records":[{"EventSource":"aws:sns"}]}`},
		{name: "空の Records", payload: `{"Records":[]}`},
		{name: "SQS と別のイベントの混在", payload: `{"Records":[{"eventSource":"aws:sqs"},{"eventSource":"aws:s3"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, ok := sqsEventRecords(json.RawMessage(tt.payload)); ok != tt.want {
				t.Fatalf("got %v, want %v", ok, tt.want)
			}
		})
	}
}
