package katabira

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/cloudtasks/v2"
	"gopkg.in/yaml.v3"
)

// recordingTaskCreator records the tasks it is asked to create. With err set
// it still records the task before failing, like a Cloud Tasks call whose
// response is lost after the task was created.
type recordingTaskCreator struct {
	mu    sync.Mutex
	queue []string
	tasks []*cloudtasks.Task
	// ctxErrs and deadlines hold the context's state when each call was made.
	ctxErrs   []error
	deadlines []bool
	err       error
	// onCreate runs for each task before createTask returns.
	onCreate func(task *cloudtasks.Task)
}

func (c *recordingTaskCreator) createTask(ctx context.Context, queueName string, task *cloudtasks.Task) error {
	c.mu.Lock()
	c.queue = append(c.queue, queueName)
	c.tasks = append(c.tasks, task)
	_, hasDeadline := ctx.Deadline()
	c.ctxErrs = append(c.ctxErrs, ctx.Err())
	c.deadlines = append(c.deadlines, hasDeadline)
	onCreate, err := c.onCreate, c.err
	c.mu.Unlock()
	if onCreate != nil {
		onCreate(task)
	}
	return err
}

func (c *recordingTaskCreator) lastMessage(t *testing.T) cloudTasksRunMessage {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tasks) == 0 {
		t.Fatal("no task was created")
	}
	data, err := base64.StdEncoding.DecodeString(c.tasks[len(c.tasks)-1].HttpRequest.Body)
	if err != nil {
		t.Fatal(err)
	}
	var message cloudTasksRunMessage
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	return message
}

type stubAuthenticator struct{ err error }

func (a stubAuthenticator) Authenticate(*http.Request) error { return a.err }

func (stubAuthenticator) Challenge() string { return `Bearer realm="katabira"` }

const cloudTasksProfile = `profiles:
  main:
    providers:
      ollama: {}
    async:
      type: cloud-tasks
      queue: projects/p/locations/asia-northeast1/queues/katabira
      url: https://svc.example.com/_katabira/tasks
      service-account: tasks@p.iam.gserviceaccount.com
`

func TestPrepareCloudTasksRunDelivery(t *testing.T) {
	t.Setenv("KATABIRA_TEST_QUEUE", "projects/p/locations/l/queues/from-env")
	t.Setenv("KATABIRA_TEST_ASYNC_TYPE", "in-memory")
	const valid = "type: cloud-tasks\nqueue: projects/p/locations/l/queues/q\nservice-account: sa@p.iam.gserviceaccount.com\n"
	tests := []struct {
		name         string
		section      string
		wantDelivery bool
		wantErr      string
		wantQueue    string
		wantPath     string
		wantAudience string
	}{
		{name: "未設定なら in-memory", section: ""},
		{name: "null なら in-memory", section: "~"},
		{name: "in-memory を明示", section: "type: in-memory"},
		{name: "in-memory に未知のキー", section: "type: in-memory\nqueue: x", wantErr: "field queue not found"},
		{name: "type を省略", section: "queue: projects/p/locations/l/queues/q", wantErr: "async.type must be one of"},
		{name: "未知の type", section: "type: sqs", wantErr: "async.type must be one of"},
		{name: "type を env() で書いても切り替わらない", section: "type: \"{{ env('KATABIRA_TEST_ASYNC_TYPE') }}\"", wantErr: "async.type must be one of"},
		{
			name:         "audience は url が既定、queue は env() を展開",
			section:      "type: cloud-tasks\nqueue: \"{{ env('KATABIRA_TEST_QUEUE') }}\"\nurl: https://svc.example.com/_katabira/tasks\nservice-account: sa@p.iam.gserviceaccount.com",
			wantDelivery: true,
			wantQueue:    "projects/p/locations/l/queues/from-env",
			wantPath:     "/_katabira/tasks",
			wantAudience: "https://svc.example.com/_katabira/tasks",
		},
		{
			name:         "audience を明示",
			section:      valid + "url: https://svc.example.com/tasks\naudience: https://svc.example.com",
			wantDelivery: true,
			wantQueue:    "projects/p/locations/l/queues/q",
			wantPath:     "/tasks",
			wantAudience: "https://svc.example.com",
		},
		{
			name:         "パスのない url は / で受ける",
			section:      valid + "url: https://svc.example.com",
			wantDelivery: true,
			wantQueue:    "projects/p/locations/l/queues/q",
			wantPath:     "/",
			wantAudience: "https://svc.example.com",
		},
		{name: "queue 名が不正", section: "type: cloud-tasks\nqueue: q\nurl: https://svc.example.com/tasks\nservice-account: sa", wantErr: "queue must be a queue name"},
		{name: "url がない", section: valid, wantErr: "url must be"},
		{name: "http の url は ID トークンが平文になるので拒否", section: valid + "url: http://svc.example.com/tasks", wantErr: "url must be an https URL"},
		{name: "url に user info", section: valid + "url: https://u:p@svc.example.com/tasks", wantErr: "url must be"},
		{name: "url に query", section: valid + "url: https://svc.example.com/tasks?x=1", wantErr: "url must be"},
		{name: "url に fragment", section: valid + "url: https://svc.example.com/tasks#x", wantErr: "url must be"},
		{name: "url のパスが endpoint と衝突", section: valid + "url: https://svc.example.com/hook", wantErr: "also an endpoint path"},
		{name: "service-account がない", section: "type: cloud-tasks\nqueue: projects/p/locations/l/queues/q\nurl: https://svc.example.com/tasks", wantErr: "service-account is required"},
		{name: "未知のキー", section: valid + "url: https://svc.example.com/tasks\nregion: x", wantErr: "field region not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var section yaml.Node
			if tt.section != "" {
				var doc yaml.Node
				if err := yaml.Unmarshal([]byte(tt.section), &doc); err != nil {
					t.Fatal(err)
				}
				section = *doc.Content[0]
			}
			d, err := prepareCloudTasksRunDelivery(&section, []string{"/hook"}, 10*time.Minute)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (d != nil) != tt.wantDelivery {
				t.Fatalf("delivery = %+v, want delivery %v", d, tt.wantDelivery)
			}
			if d == nil {
				return
			}
			if d.queueName != tt.wantQueue || d.deliveryPath != tt.wantPath || d.audience != tt.wantAudience {
				t.Fatalf("queue %q path %q audience %q", d.queueName, d.deliveryPath, d.audience)
			}
			auth, ok := d.authenticator.(*oidcAuth)
			if !ok {
				t.Fatalf("authenticator is %T", d.authenticator)
			}
			if auth.issuer != googleIDTokenIssuer || auth.audience != tt.wantAudience || auth.claims["email"] != "sa@p.iam.gserviceaccount.com" || len(auth.claims) != 1 {
				t.Fatalf("authenticator = %+v", auth)
			}
		})
	}
}

func TestNewAsyncRunSubmitterFollowsProfile(t *testing.T) {
	files := map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n",
		"nodes/a.sh":   "true\n",
	}
	inMemory := writeProject(t, files)
	files["profiles.yml"] = cloudTasksProfile
	cloudTasks := writeProject(t, files)
	var work sync.WaitGroup
	for _, tt := range []struct {
		name    string
		project string
		want    bool
	}{
		{name: "profiles.yml なしは in-memory", project: inMemory, want: false},
		{name: "cloud-tasks を選んだ profile", project: cloudTasks, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, err := prepareServer(t.Context(), tt.project, "", "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(server.close)
			submitter := newAsyncRunSubmitter(t.Context(), server, &work)
			_, isCloudTasks := submitter.(*cloudTasksRunDelivery)
			if isCloudTasks != tt.want || submitter.executesOnSubmit() == tt.want {
				t.Fatalf("submitter = %T", submitter)
			}
		})
	}
}

func TestPrepareServerRejectsDeliveryPathOfEndpoint(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /_katabira/tasks\n    auth: {type: none}\n",
		"profiles.yml": cloudTasksProfile,
		"nodes/a.sh":   "true\n",
	})
	_, err := prepareServer(t.Context(), project, "", "")
	if err == nil || !strings.Contains(err.Error(), "also an endpoint path") {
		t.Fatalf("error = %v", err)
	}
}

// cloudTasksServeFixture is a serve prepared with a Cloud Tasks profile whose
// task creator only records the tasks, and whose deliveries authenticate
// through a stub.
type cloudTasksServeFixture struct {
	project  string
	server   *preparedServer
	delivery *cloudTasksRunDelivery
	creator  *recordingTaskCreator
	handler  http.Handler
	work     *sync.WaitGroup
	cancel   context.CancelFunc
}

func newCloudTasksServeFixture(t *testing.T, katabiraYML string, nodes map[string]string) *cloudTasksServeFixture {
	t.Helper()
	files := map[string]string{"katabira.yml": katabiraYML, "profiles.yml": cloudTasksProfile}
	for path, content := range nodes {
		files[path] = content
	}
	project := writeProject(t, files)
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.close)
	if server.cloudTasks == nil {
		t.Fatal("profile did not select Cloud Tasks")
	}
	creator := &recordingTaskCreator{}
	server.cloudTasks.creator = creator
	server.cloudTasks.authenticator = stubAuthenticator{}
	f := &cloudTasksServeFixture{project: project, server: server, delivery: server.cloudTasks, creator: creator, work: &sync.WaitGroup{}}
	f.restart(t)
	return f
}

// restart builds a new handler with a fresh server context, as a new serve
// process sharing the same run directory would.
func (f *cloudTasksServeFixture) restart(t *testing.T) {
	serverCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f.cancel = cancel
	f.handler = newWebhookHandler(serverCtx, f.server, f.work, f.delivery)
}

func (f *cloudTasksServeFixture) post(path, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f *cloudTasksServeFixture) deliver(t *testing.T, message cloudTasksRunMessage) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return f.post(f.delivery.deliveryPath, "application/json", string(data))
}

func (f *cloudTasksServeFixture) newMessage(t *testing.T, endpoint, input string) cloudTasksRunMessage {
	t.Helper()
	id, err := newRunID()
	if err != nil {
		t.Fatal(err)
	}
	return cloudTasksRunMessage{RunFormatVersion: runFormatVersion, RunID: id, Endpoint: endpoint, Input: []byte(input)}
}

func (f *cloudTasksServeFixture) runIDs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(runArtifactsDirectory(f.project))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, entry := range entries {
		ids = append(ids, entry.Name())
	}
	return ids
}

func readRunStatus(t *testing.T, project, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(runDirectory(project, id), "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return record.Status
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

const countingNode = "echo ran >> \"$KATABIRA_TEST_COUNT\"\nprintf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n"

func TestCloudTasksSubmitsAcceptedRun(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("KATABIRA_TEST_COUNT", count)
	f := newCloudTasksServeFixture(t,
		"config-version: v0\nname: test\nrun: {timeout: 10m}\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    input:\n      - {name: request, type: string}\n",
		map[string]string{"nodes/a.sh": countingNode})
	r := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(`{"request":"hi"}`))
	r.Header.Set("Content-Type", "application/json")
	requestCtx, cancelRequest := context.WithCancel(r.Context())
	cancelRequest()
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r.WithContext(requestCtx))
	if w.Code != http.StatusAccepted {
		t.Fatalf("webhook: %d %s", w.Code, w.Body)
	}
	if len(f.creator.tasks) != 1 {
		t.Fatalf("created %d tasks, want 1", len(f.creator.tasks))
	}
	if err := f.creator.ctxErrs[0]; err != nil {
		t.Fatalf("task creation used the canceled request context: %v", err)
	}
	if !f.creator.deadlines[0] {
		t.Fatal("task creation has no deadline")
	}
	task := f.creator.tasks[0]
	if f.creator.queue[0] != "projects/p/locations/asia-northeast1/queues/katabira" {
		t.Fatalf("queue = %q", f.creator.queue[0])
	}
	req := task.HttpRequest
	if task.DispatchDeadline != "1800s" || req.HttpMethod != http.MethodPost || req.Url != "https://svc.example.com/_katabira/tasks" || req.Headers["Content-Type"] != "application/json" {
		t.Fatalf("task = %+v, request = %+v", task, req)
	}
	if req.OidcToken == nil || req.OidcToken.ServiceAccountEmail != "tasks@p.iam.gserviceaccount.com" || req.OidcToken.Audience != "https://svc.example.com/_katabira/tasks" {
		t.Fatalf("oidc token = %+v", req.OidcToken)
	}
	message := f.creator.lastMessage(t)
	if message.RunFormatVersion != runFormatVersion || message.Endpoint != "/hook" || message.InputMediaType != "application/json" || string(message.Input) != `{"request":"hi"}` || !runIDPattern.MatchString(message.RunID) {
		t.Fatalf("message = %+v", message)
	}
	runDir := runDirectory(f.project, message.RunID)
	if got := readRunStatus(t, f.project, message.RunID); got != "accepted" {
		t.Fatalf("status before delivery = %q", got)
	}
	if _, err := os.Stat(filepath.Join(runDir, "selection.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run executed before delivery: %v", err)
	}

	if w := f.deliver(t, message); w.Code != http.StatusOK {
		t.Fatalf("delivery to the accepting instance: %d %s", w.Code, w.Body)
	}
	if got := readRunStatus(t, f.project, message.RunID); got != "success" {
		t.Fatalf("status after delivery = %q", got)
	}
	var selection runSelection
	data, err := os.ReadFile(filepath.Join(runDir, "selection.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &selection); err != nil {
		t.Fatal(err)
	}
	if selection.InputMediaType != "application/json" || selection.Endpoint != "/hook" {
		t.Fatalf("selection = %+v", selection)
	}
	if w := f.deliver(t, message); w.Code != http.StatusOK {
		t.Fatalf("redelivery: %d %s", w.Code, w.Body)
	}
	if got := countLines(t, count); got != 1 {
		t.Fatalf("node ran %d times, want 1", got)
	}

	if err := os.RemoveAll(runDir); err != nil {
		t.Fatal(err)
	}
	if w := f.deliver(t, message); w.Code != http.StatusOK {
		t.Fatalf("delivery to an instance without the run: %d %s", w.Code, w.Body)
	}
	input, err := os.ReadFile(filepath.Join(runDir, "input.txt"))
	if err != nil || string(input) != `{"request":"hi"}` {
		t.Fatalf("input.txt = %q, %v", input, err)
	}
	if got := readRunStatus(t, f.project, message.RunID); got != "success" {
		t.Fatalf("status on the other instance = %q", got)
	}
}

func TestCloudTasksSubmitFailures(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("KATABIRA_TEST_COUNT", count)
	f := newCloudTasksServeFixture(t,
		"config-version: v0\nname: test\nrun: {timeout: 10m}\nendpoints:\n  - path: /hook\n    tag: hook\n    auth: {type: none}\n  - path: /wait\n    tag: wait\n    auth: {type: none}\n",
		map[string]string{
			"nodes/a.sh":       countingNode,
			"nodes/wait.sh":    "while [ ! -f \"$KATABIRA_TEST_RELEASE\" ]; do sleep 0.05; done\nprintf '{\"status\":\"success\",\"output\":\"w\"}' > \"$KATABIRA_RESULT_FILE\"\n",
			"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [hook]}\n  - name: wait\n    config: {tags: [wait]}\n",
		})

	t.Run("task に入らない本文は run を作らずに 413", func(t *testing.T) {
		for _, size := range []int{760 << 10, 11 << 20} {
			if w := f.post("/hook", "", strings.Repeat("x", size)); w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%d bytes: got %d", size, w.Code)
			}
		}
		if ids := f.runIDs(t); len(ids) != 0 {
			t.Fatalf("runs = %v", ids)
		}
		if len(f.creator.tasks) != 0 {
			t.Fatalf("created %d tasks", len(f.creator.tasks))
		}
		if w := f.post("/hook", "", strings.Repeat("x", 750<<10)); w.Code != http.StatusAccepted {
			t.Fatalf("750 KiB: got %d %s", w.Code, w.Body)
		}
	})

	t.Run("task 作成が失敗と返っても、作られていた task の配送は実行する", func(t *testing.T) {
		f.creator.err = errors.New("response lost")
		defer func() { f.creator.err = nil }()
		if w := f.post("/hook", "", "go"); w.Code != http.StatusInternalServerError {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
		message := f.creator.lastMessage(t)
		if got := readRunStatus(t, f.project, message.RunID); got != "failed" {
			t.Fatalf("status after failed submission = %q", got)
		}
		if w := f.deliver(t, message); w.Code != http.StatusOK {
			t.Fatalf("delivery: %d %s", w.Code, w.Body)
		}
		if got := readRunStatus(t, f.project, message.RunID); got != "success" {
			t.Fatalf("status after delivery = %q", got)
		}
		if got := countLines(t, count); got != 1 {
			t.Fatalf("node ran %d times, want 1", got)
		}
	})

	t.Run("配送が実行中に task 作成が失敗と返っても、failed にしない", func(t *testing.T) {
		release := filepath.Join(t.TempDir(), "release")
		t.Setenv("KATABIRA_TEST_RELEASE", release)
		done := make(chan int, 1)
		f.creator.err = errors.New("response lost")
		f.creator.onCreate = func(task *cloudtasks.Task) {
			message := f.creator.lastMessage(t)
			go func() { done <- f.deliver(t, message).Code }()
			waitForFile(t, filepath.Join(runDirectory(f.project, message.RunID), "selection.json"))
		}
		defer func() { f.creator.err, f.creator.onCreate = nil, nil }()
		if w := f.post("/wait", "", "go"); w.Code != http.StatusInternalServerError {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
		message := f.creator.lastMessage(t)
		if got := readRunStatus(t, f.project, message.RunID); got != "accepted" {
			t.Fatalf("status while the delivery executes = %q", got)
		}
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := <-done; got != http.StatusOK {
			t.Fatalf("delivery: %d", got)
		}
		if got := readRunStatus(t, f.project, message.RunID); got != "success" {
			t.Fatalf("status = %q", got)
		}
	})

	t.Run("配送が先に run を終えていれば、task 作成の失敗で failed に上書きしない", func(t *testing.T) {
		f.creator.err = errors.New("response lost")
		f.creator.onCreate = func(*cloudtasks.Task) {
			if w := f.deliver(t, f.creator.lastMessage(t)); w.Code != http.StatusOK {
				t.Errorf("delivery during task creation: %d %s", w.Code, w.Body)
			}
		}
		defer func() { f.creator.err, f.creator.onCreate = nil, nil }()
		if w := f.post("/hook", "", "go"); w.Code != http.StatusInternalServerError {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
		message := f.creator.lastMessage(t)
		if got := readRunStatus(t, f.project, message.RunID); got != "success" {
			t.Fatalf("status = %q, want the delivered run's success", got)
		}
	})
}

func TestCloudTasksDelivery(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("KATABIRA_TEST_RELEASE", release)
	t.Setenv("KATABIRA_TEST_COUNT", count)
	f := newCloudTasksServeFixture(t,
		"config-version: v0\nname: test\nrun: {timeout: 10m}\nserve: {max-concurrent-runs: 1}\nendpoints:\n"+
			"  - path: /hook\n    tag: hook\n    auth: {type: none}\n"+
			"  - path: /typed\n    tag: hook\n    auth: {type: none}\n    input:\n      - {name: request, type: string}\n"+
			"  - path: /fail\n    tag: fail\n    auth: {type: none}\n"+
			"  - path: /wait\n    tag: wait\n    auth: {type: none}\n"+
			"  - path: /sync\n    tag: hook\n    auth: {type: none}\n    invocation: sync\n"+
			"  - path: /sync-wait\n    tag: wait\n    auth: {type: none}\n    invocation: sync\n",
		map[string]string{
			"nodes/a.sh":       countingNode,
			"nodes/fail.sh":    "echo ran >> \"$KATABIRA_TEST_COUNT\"\nexit 1\n",
			"nodes/wait.sh":    "while [ ! -f \"$KATABIRA_TEST_RELEASE\" ]; do sleep 0.05; done\nprintf '{\"status\":\"success\",\"output\":\"w\"}' > \"$KATABIRA_RESULT_FILE\"\n",
			"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [hook]}\n  - name: fail\n    config: {tags: [fail]}\n  - name: wait\n    config: {tags: [wait]}\n",
		})
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Error(err)
		}
		f.work.Wait()
	})

	t.Run("ワークフローの失敗は 200 で答え、再配送しても実行しない", func(t *testing.T) {
		before := countLines(t, count)
		m := f.newMessage(t, "/fail", "go")
		for range 2 {
			if w := f.deliver(t, m); w.Code != http.StatusOK {
				t.Fatalf("got %d %s", w.Code, w.Body)
			}
		}
		if got := readRunStatus(t, f.project, m.RunID); got != "failed" {
			t.Fatalf("status = %q", got)
		}
		if got := countLines(t, count) - before; got != 1 {
			t.Fatalf("failing node ran %d times, want 1", got)
		}
	})

	t.Run("壊れた配送は 400 で run を作らない", func(t *testing.T) {
		valid := f.newMessage(t, "/hook", "go")
		tests := []struct {
			name    string
			message cloudTasksRunMessage
			raw     string
		}{
			{name: "パスを含む run ID", message: cloudTasksRunMessage{RunFormatVersion: runFormatVersion, RunID: "../escape", Endpoint: "/hook"}},
			{name: "知らない endpoint", message: f.newMessage(t, "/unknown", "go")},
			{name: "sync endpoint", message: f.newMessage(t, "/sync", "go")},
			{name: "形式バージョン違い", message: cloudTasksRunMessage{RunFormatVersion: "v-old", RunID: valid.RunID, Endpoint: "/hook"}},
			{name: "スキーマに合わない入力", message: cloudTasksRunMessage{RunFormatVersion: runFormatVersion, RunID: valid.RunID, Endpoint: "/typed", InputMediaType: "application/json", Input: []byte(`{"other":1}`)}},
			{name: "JSON と称する壊れた入力", message: cloudTasksRunMessage{RunFormatVersion: runFormatVersion, RunID: valid.RunID, Endpoint: "/hook", InputMediaType: "application/json", Input: []byte(`{`)}},
			{name: "未知のフィールド", raw: `{"run-format-version":"` + runFormatVersion + `","run-id":"` + valid.RunID + `","endpoint":"/hook","extra":1}`},
			{name: "後ろに余計なデータ", raw: `{"run-format-version":"` + runFormatVersion + `","run-id":"` + valid.RunID + `","endpoint":"/hook"} {}`},
			{name: "JSON でない", raw: "nope"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var w *httptest.ResponseRecorder
				if tt.raw != "" {
					w = f.post(f.delivery.deliveryPath, "application/json", tt.raw)
				} else {
					w = f.deliver(t, tt.message)
				}
				if w.Code != http.StatusBadRequest {
					t.Fatalf("got %d %s", w.Code, w.Body)
				}
			})
		}
		if _, err := os.Stat(runDirectory(f.project, valid.RunID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused delivery created a run: %v", err)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(runArtifactsDirectory(f.project)), "escape")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("delivery escaped the runs directory: %v", err)
		}
	})

	t.Run("POST 以外は 405", func(t *testing.T) {
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, f.delivery.deliveryPath, nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("got %d", w.Code)
		}
	})

	t.Run("認証の失敗は 401、認証できないときは 503 で、run を作らない", func(t *testing.T) {
		defer func() { f.delivery.authenticator = stubAuthenticator{} }()
		for _, tc := range []struct {
			err  error
			want int
		}{
			{err: errors.New("denied"), want: http.StatusUnauthorized},
			{err: errAuthUnavailable, want: http.StatusServiceUnavailable},
		} {
			f.delivery.authenticator = stubAuthenticator{err: tc.err}
			m := f.newMessage(t, "/hook", "go")
			if w := f.deliver(t, m); w.Code != tc.want {
				t.Fatalf("%v: got %d", tc.err, w.Code)
			}
			if _, err := os.Stat(runDirectory(f.project, m.RunID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unauthenticated delivery created a run: %v", err)
			}
		}
	})

	t.Run("実行中の再配送は 409、枠が埋まれば配送と sync は 429、async の受付は枠を使わない", func(t *testing.T) {
		waiting := f.newMessage(t, "/wait", "go")
		done := make(chan int, 1)
		go func() { done <- f.deliver(t, waiting).Code }()
		waitForFile(t, filepath.Join(runDirectory(f.project, waiting.RunID), "selection.json"))
		if w := f.deliver(t, waiting); w.Code != http.StatusConflict {
			t.Fatalf("redelivery while executing: %d", w.Code)
		}
		deferred := f.newMessage(t, "/hook", "go")
		if w := f.deliver(t, deferred); w.Code != http.StatusTooManyRequests {
			t.Fatalf("delivery beyond the slot: %d", w.Code)
		}
		if w := f.post("/sync", "", "go"); w.Code != http.StatusTooManyRequests {
			t.Fatalf("sync request while the slot is taken: %d", w.Code)
		}
		tasksBefore := len(f.creator.tasks)
		if w := f.post("/hook", "", "go"); w.Code != http.StatusAccepted {
			t.Fatalf("async webhook while the slot is taken: %d", w.Code)
		}
		if got := len(f.creator.tasks) - tasksBefore; got != 1 {
			t.Fatalf("created %d tasks, want 1", got)
		}
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := <-done; got != http.StatusOK {
			t.Fatalf("waiting delivery: %d", got)
		}
		if w := f.deliver(t, deferred); w.Code != http.StatusOK {
			t.Fatalf("deferred delivery once the slot is free: %d", w.Code)
		}
		if got := readRunStatus(t, f.project, deferred.RunID); got != "success" {
			t.Fatalf("deferred run status = %q", got)
		}
		tasksBefore = len(f.creator.tasks)
		if w := f.post("/sync", "", "go"); w.Code != http.StatusOK {
			t.Fatalf("sync request: %d %s", w.Code, w.Body)
		}
		if len(f.creator.tasks) != tasksBefore {
			t.Fatal("sync request created a task")
		}
	})

	t.Run("実行中の sync run と同じ run ID の配送は 409", func(t *testing.T) {
		if err := os.Remove(release); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		before := map[string]bool{}
		for _, id := range f.runIDs(t) {
			before[id] = true
		}
		done := make(chan int, 1)
		go func() { done <- f.post("/sync-wait", "", "go").Code }()
		var syncID string
		deadline := time.Now().Add(5 * time.Second)
		for syncID == "" {
			for _, id := range f.runIDs(t) {
				if !before[id] {
					syncID = id
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("sync run did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		waitForFile(t, filepath.Join(runDirectory(f.project, syncID), "selection.json"))
		m := f.newMessage(t, "/wait", "go")
		m.RunID = syncID
		if w := f.deliver(t, m); w.Code != http.StatusConflict {
			t.Fatalf("delivery into an executing sync run: %d %s", w.Code, w.Body)
		}
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := <-done; got != http.StatusOK {
			t.Fatalf("sync request: %d", got)
		}
	})

	t.Run("停止で中断した run は 503 で再配送させ、再配送で最初から実行する", func(t *testing.T) {
		if err := os.Remove(release); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		m := f.newMessage(t, "/wait", "go")
		done := make(chan int, 1)
		go func() { done <- f.deliver(t, m).Code }()
		waitForFile(t, filepath.Join(runDirectory(f.project, m.RunID), "selection.json"))
		f.cancel()
		if got := <-done; got != http.StatusServiceUnavailable {
			t.Fatalf("canceled delivery: %d", got)
		}
		if got := readRunStatus(t, f.project, m.RunID); got != "canceled" {
			t.Fatalf("status = %q", got)
		}
		if w := f.deliver(t, f.newMessage(t, "/hook", "go")); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("delivery while stopping: %d", w.Code)
		}
		f.restart(t)
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if w := f.deliver(t, m); w.Code != http.StatusOK {
			t.Fatalf("redelivery after restart: %d %s", w.Code, w.Body)
		}
		if got := readRunStatus(t, f.project, m.RunID); got != "success" {
			t.Fatalf("status after redelivery = %q", got)
		}
	})
}
