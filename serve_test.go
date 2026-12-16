package katabira

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSampleEndpointsBuildTwoModelDAGs(t *testing.T) {
	project := filepath.Join(t.TempDir(), "sample")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"GOOGLE_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "KATABIRA_WEBHOOK_TOKEN"} {
		t.Setenv(name, "test")
	}
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(server.endpoints) != 3 || server.maxConcurrentRuns != 10 {
		t.Fatalf("endpoints = %d, max concurrent runs = %d", len(server.endpoints), server.maxConcurrentRuns)
	}
	want := map[string][]string{
		"gemini-claude": {"claude", "gemini"},
		"gemini-gpt":    {"gemini", "gpt"},
		"claude-gpt":    {"claude", "gpt"},
	}
	for _, ep := range server.endpoints {
		if len(ep.plan.nodes) != 6 {
			t.Errorf("%s: %d nodes", ep.config.Tag, len(ep.plan.nodes))
		}
		if !slices.Equal(ep.plan.nodes["synthesis"].Deps, want[ep.config.Tag]) {
			t.Errorf("%s: synthesis deps = %v", ep.config.Tag, ep.plan.nodes["synthesis"].Deps)
		}
	}
	all, err := prepareProject(t.Context(), project, "", "", "", "", "all", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.nodes) != 7 || len(all.nodes["synthesis"].Deps) != 3 {
		t.Fatalf("all nodes = %d, deps = %v", len(all.nodes), all.nodes["synthesis"].Deps)
	}
}

func TestServeStartupFailsWithoutProviderCredentials(t *testing.T) {
	project := filepath.Join(t.TempDir(), "sample")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("KATABIRA_WEBHOOK_TOKEN", "token")
	if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `provider "gemini"`) {
		t.Fatalf("startup error = %v", err)
	}
}

func TestWebhookAcceptsValidatedInputAndRunsSelectedNodes(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /one\n    auth: {type: none}\n    methods: [POST, PATCH]\n    tag: one\n    input:\n      - {name: request, type: string}\n    response: {content-type: application/json, body: '{\"run_id\": {{ run_id | tojson }}}'}\n  - path: /all\n    auth: {type: none}\n    response: {content-type: application/json, body: '{\"run_id\": {{ run_id | tojson }}}'}\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [one]}\n  - name: b\n    config: {tags: [two]}\n",
		"nodes/a.sh":       "printf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
		"nodes/b.sh":       "printf '{\"status\":\"success\",\"output\":\"b\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, &work, newInMemorySubmitter(context.Background(), server, &work))
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if path == "/one" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if got := request(http.MethodOptions, "/one", ""); got.Code != http.StatusNoContent || !strings.Contains(got.Header().Get("Allow"), "PATCH") {
		t.Fatalf("OPTIONS: %d %v", got.Code, got.Header())
	}
	if got := request(http.MethodGet, "/one", ""); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", got.Code)
	}
	if got := request(http.MethodPost, "/one", `{"request":1}`); got.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid input: %d %s", got.Code, got.Body.String())
	}
	accepted := request(http.MethodPatch, "/one", `{"request":"hello"}`)
	if accepted.Code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", accepted.Code, accepted.Body.String())
	}
	var response struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(accepted.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	work.Wait()
	runDir := runDirectory(project, response.RunID)
	if _, err := os.Stat(filepath.Join(runDir, "nodes", "a", "result.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "nodes", "b")); !os.IsNotExist(err) {
		t.Fatalf("unselected node b exists: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil || !strings.Contains(string(data), `"status": "success"`) || !strings.Contains(string(data), `"run-format-version": "v0"`) {
		t.Fatalf("run status: %s %v", data, err)
	}
	all := request(http.MethodPost, "/all", "free text")
	if all.Code != http.StatusAccepted {
		t.Fatalf("free input: %d %s", all.Code, all.Body.String())
	}
	work.Wait()
	if err := json.Unmarshal(all.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runDirectory(project, response.RunID), "nodes", "b", "result.json")); err != nil {
		t.Fatal(err)
	}
}

func TestEndpointRejectsUnselectedDependencyAtStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n    auth: {type: none}\n    tag: selected\n",
		"nodes/schema.yml": "nodes:\n  - name: b\n    config: {tags: [selected]}\n",
		"nodes/a.sh":       "echo a\n",
		"nodes/b.sh":       "# {{ ref('a') }}\n",
	})
	if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `unknown ref "a"`) {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestEndpointRejectsUnknownSelectedNodeAtStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n    auth: {type: none}\n",
		"nodes/a.sh":   "{% if selected('typo') %}echo nope{% endif %}\n",
	})
	if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `unknown selected node "typo"`) {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestEndpointRejectsExecuteOnlyRefAtStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n    auth: {type: none}\n",
		"nodes/a.sh":   "echo a\n",
		"nodes/b.sh":   "{% if execute %}# {{ ref('a') }}{% endif %}\n",
	})
	if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `was not declared during preparation`) {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestEndpointRejectsEmptyInputSchema(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n    auth: {type: none}\n    input: []\n",
		"nodes/a.sh":   "echo a\n",
	})
	if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), "input must list at least one field") {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestRunTagExecutesOnlyTaggedNodes(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [one]}\n  - name: b\n    config: {tags: [two]}\n",
		"nodes/a.sh":       "printf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
		"nodes/b.sh":       "printf '{\"status\":\"success\",\"output\":\"b\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	if err := runProjectWithTag(context.Background(), project, strings.NewReader("hello"), io.Discard, "", "", "", "one", ""); err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	runDir := runDirectory(project, runs[0].Name())
	if _, err := os.Stat(filepath.Join(runDir, "nodes", "a", "result.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "nodes", "b")); !os.IsNotExist(err) {
		t.Fatalf("unselected node b exists: %v", err)
	}
}

func TestWebhookAuthenticatesBeforeStartingRuns(t *testing.T) {
	issuer := newTestIssuer(t)
	issuer.down.Store(true)
	t.Setenv("KATABIRA_TEST_TOKEN", "secret-token")
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n" +
			"  - path: /bearer\n    auth:\n      type: bearer\n      token: \"{{ env('KATABIRA_TEST_TOKEN') }}\"\n" +
			"  - path: /oidc\n    auth:\n      type: oidc\n      issuer: " + issuer.server.URL + "\n      audience: katabira\n      claims: {sub: x}\n",
		"nodes/a.sh": "printf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, &work, newInMemorySubmitter(context.Background(), server, &work))
	request := func(method, path, authorization string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader("hello"))
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	runs := func() int {
		entries, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return len(entries)
	}
	if got := request(http.MethodPost, "/bearer", ""); got.Code != http.StatusUnauthorized || got.Header().Get("WWW-Authenticate") != `Bearer realm="katabira"` {
		t.Fatalf("no token: %d %v", got.Code, got.Header())
	}
	if got := request(http.MethodPost, "/bearer", "Bearer wrong"); got.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", got.Code)
	}
	if got := request(http.MethodOptions, "/bearer", ""); got.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS: %d", got.Code)
	}
	if got := request(http.MethodPost, "/oidc", "Bearer token"); got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") != "30" {
		t.Fatalf("issuer down: %d %v", got.Code, got.Header())
	}
	if n := runs(); n != 0 {
		t.Fatalf("rejected requests created %d runs", n)
	}
	if got := request(http.MethodPost, "/bearer", "Bearer secret-token"); got.Code != http.StatusAccepted {
		t.Fatalf("valid token: %d %s", got.Code, got.Body.String())
	}
	work.Wait()
	if n := runs(); n != 1 {
		t.Fatalf("runs = %d, want 1", n)
	}
}

func TestWebhookUsesInjectedSubmitterForAsyncRuns(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nserve: {max-concurrent-runs: 1}\nendpoints:\n  - path: /async\n    auth: {type: none}\n  - path: /sync\n    auth: {type: none}\n    invocation: sync\n",
		"nodes/a.sh":   `printf '{"status":"success","output":"a"}' > "$KATABIRA_RESULT_FILE"`,
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.close)
	var jobs []acceptedRun
	var work sync.WaitGroup
	handler := newWebhookHandler(t.Context(), server, &work, inMemorySubmitter(func(_ context.Context, job acceptedRun, release func()) error {
		jobs = append(jobs, job)
		if len(jobs) == 1 {
			return errors.New("submit failed")
		}
		release()
		if len(jobs) == 2 {
			return errors.New("submit failed after releasing slot")
		}
		return nil
	}))
	post := func(path string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"request":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	if got := post("/async"); got != http.StatusInternalServerError {
		t.Fatalf("failed submission: got %d, want 500", got)
	}
	done := make(chan int, 1)
	go func() { done <- post("/async") }()
	select {
	case got := <-done:
		if got != http.StatusInternalServerError {
			t.Fatalf("failed submission after release: got %d, want 500", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler blocked after submitter released the slot and returned an error")
	}
	if got := post("/async"); got != http.StatusAccepted {
		t.Fatalf("submission after failure: got %d, want 202", got)
	}
	if got := post("/sync"); got != http.StatusOK {
		t.Fatalf("sync request: got %d, want 200", got)
	}
	if len(jobs) != 3 {
		t.Fatalf("submitted %d jobs, want 3", len(jobs))
	}
	job := jobs[2]
	if job.id == "" || job.endpoint != "/async" || job.mediaType != "application/json" || string(job.body) != `{"request":"hello"}` {
		t.Fatalf("unexpected submitted job: %+v", job)
	}
	if _, err := os.Stat(filepath.Join(runDirectory(project, job.id), "selection.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accepted job ran before the submitter started it: stat error = %v", err)
	}
}

func TestServeLimitsConcurrentRuns(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	t.Setenv("KATABIRA_TEST_RELEASE", release)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nserve:\n  max-concurrent-runs: 2\nendpoints:\n  - path: /hook\n    auth: {type: none}\n  - path: /typed\n    auth: {type: none}\n    input:\n      - {name: request, type: string}\n  - path: /secure\n    auth: {type: bearer, token: t0k}\n",
		"nodes/a.sh":   "while [ ! -f \"$KATABIRA_TEST_RELEASE\" ]; do sleep 0.05; done\nprintf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if server.maxConcurrentRuns != 2 {
		t.Fatalf("max concurrent runs = %d", server.maxConcurrentRuns)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, &work, newInMemorySubmitter(context.Background(), server, &work))
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Error(err)
		}
		work.Wait()
	})
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader("go")))
		return w
	}
	runs := func() int {
		entries, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	t.Setenv("KATABIRA_RUNS_DIR", filepath.Join(release, "runs"))
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := post(); got.Code != http.StatusInternalServerError {
		t.Fatalf("POST with an unwritable runs directory: %d %s", got.Code, got.Body.String())
	}
	if err := os.Remove(release); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KATABIRA_RUNS_DIR", "")
	for i := range 2 {
		if got := post(); got.Code != http.StatusAccepted {
			t.Fatalf("POST %d: %d %s", i+1, got.Code, got.Body.String())
		}
	}
	if got := post(); got.Code != http.StatusTooManyRequests {
		t.Fatalf("third POST while two run: %d %s", got.Code, got.Body.String())
	}
	send := func(path, body, authorization string) int {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if path == "/typed" {
			r.Header.Set("Content-Type", "application/json")
		}
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if code := send("/typed", "not json", ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid body while full: %d, want 422 because input is validated before a slot is taken", code)
	}
	if code := send("/typed", `{"request":"go"}`, ""); code != http.StatusTooManyRequests {
		t.Fatalf("other endpoint with a valid body while full: %d, want 429", code)
	}
	if code := send("/secure", "go", ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request while full: %d, want 401", code)
	}
	if code := send("/secure", "go", "Bearer t0k"); code != http.StatusTooManyRequests {
		t.Fatalf("authenticated request to another endpoint while full: %d, want 429", code)
	}
	if n := runs(); n != 2 {
		t.Fatalf("runs = %d, want 2 (the rejected request must not create a run)", n)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	work.Wait()
	if got := post(); got.Code != http.StatusAccepted {
		t.Fatalf("POST after the first run finished: %d %s", got.Code, got.Body.String())
	}
	work.Wait()
}

func TestServeRejectsInvalidConcurrencyLimit(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nserve:\n  max-concurrent-runs: 0\nendpoints:\n  - path: /hook\n    auth: {type: none}\n",
		"nodes/a.sh":   "true\n",
	})
	if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), "max-concurrent-runs must be at least 1") {
		t.Fatalf("err = %v", err)
	}
}

func TestServeReadTimeoutSettings(t *testing.T) {
	for _, tt := range []struct {
		name    string
		serve   string
		want    time.Duration
		wantErr string
	}{
		{"省略時は 30 秒", "", 30 * time.Second, ""},
		{"指定した値", "serve:\n  read-timeout: 5s\n", 5 * time.Second, ""},
		{"0 は不可", "serve:\n  read-timeout: 0s\n", 0, "serve.read-timeout must be positive"},
		{"時間でない値は不可", "serve:\n  read-timeout: soon\n", 0, "into time.Duration"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project := writeProject(t, map[string]string{
				"katabira.yml": "config-version: v0\nname: test\n" + tt.serve + "endpoints:\n  - path: /hook\n    auth: {type: none}\n",
				"nodes/a.sh":   "true\n",
			})
			server, err := prepareServer(t.Context(), project, "", "")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if server.readTimeout != tt.want {
				t.Fatalf("read timeout = %v, want %v", server.readTimeout, tt.want)
			}
		})
	}
}

func TestServeListenerDropsSlowRequests(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "slow body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	go func() { done <- serveListener(ctx, listener, handler, 200*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := io.WriteString(conn, "POST /hook HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\npartial"); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("connection was not closed by the server: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("slow request held the connection for %v", elapsed)
	}
	if strings.HasPrefix(string(response), "HTTP/1.1 202") {
		t.Fatalf("slow request was accepted: %q", response)
	}
}

func TestServeCancelsRunsOnShutdown(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	t.Setenv("KATABIRA_TEST_STARTED", started)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    response: {content-type: application/json, body: '{\"run_id\": {{ run_id | tojson }}}'}\n",
		"nodes/a.sh":   "touch \"$KATABIRA_TEST_STARTED\"\nwhile true; do sleep 0.05; done\n",
		"nodes/b.sh":   "printf '{\"status\":\"success\",\"output\":\"b\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	serverCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var work sync.WaitGroup
	handler := newWebhookHandler(serverCtx, server, &work, newInMemorySubmitter(serverCtx, server, &work))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader("go")))
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", w.Code, w.Body.String())
	}
	var accepted struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("node a did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	work.Wait()
	runDir := filepath.Join(project, ".katabira", "runs", accepted.RunID)
	var record struct {
		Status string `json:"status"`
	}
	data, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Status != "canceled" {
		t.Fatalf("run.json status = %q, want canceled", record.Status)
	}
	var result nodeResult
	data, err = os.ReadFile(filepath.Join(runDir, "nodes", "a", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "canceled" {
		t.Fatalf("node a status = %q, want canceled", result.Status)
	}
	if _, err := os.Stat(filepath.Join(runDir, "nodes", "b", "result.json")); !os.IsNotExist(err) {
		t.Fatalf("node b ran after cancellation: %v", err)
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader("go")))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST after shutdown: %d", w.Code)
	}
}

func TestServeRecordsPanickingRunAsFailed(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    response: {content-type: application/json, body: '{\"run_id\": {{ run_id | tojson }}}'}\n",
		"nodes/a.sh":   "printf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	broken := *server.endpoints[0].plan
	broken.order = []string{"missing-node"}
	server.endpoints[0].plan = &broken
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, &work, newInMemorySubmitter(context.Background(), server, &work))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader("go")))
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", w.Code, w.Body.String())
	}
	work.Wait()
	var accepted struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(project, ".katabira", "runs", accepted.RunID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Status != "failed" || !strings.Contains(record.Error, "panicked") {
		t.Fatalf("run.json = %s", data)
	}
}

func TestSyncEndpointResponds(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	t.Setenv("KATABIRA_TEST_STARTED", started)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n" +
			"  - path: /ok\n    auth: {type: none}\n    tag: ok\n    invocation: sync\n    response:\n      content-type: application/json\n      body: '{\"summary\": {{ output(\"z\").summary | tojson }}, \"count\": {{ output(\"z\").count }}, \"run\": {{ run_id | tojson }}}'\n" +
			"  - path: /fail\n    auth: {type: none}\n    tag: fail\n    invocation: sync\n    response: {content-type: text/plain, body: never}\n" +
			"  - path: /skip\n    auth: {type: none}\n    tag: skip\n    invocation: sync\n    response:\n      content-type: text/plain\n      body: \"{% if status('after') == 'success' %}{{ output('after') }}{% else %}{{ status('after') }}{% endif %}\"\n" +
			"  - path: /empty\n    auth: {type: none}\n    tag: ok\n" +
			"  - path: /unguarded\n    auth: {type: none}\n    tag: skip\n    invocation: sync\n    response: {content-type: text/plain, body: \"{{ output('after') }}\"}\n" +
			"  - path: /default\n    auth: {type: none}\n    tag: ok\n    invocation: sync\n" +
			"  - path: /kick\n    auth: {type: none}\n    tag: ok\n    response: {content-type: text/plain, body: 'started {{ run_id }}'}\n" +
			"  - path: /slow\n    auth: {type: none}\n    tag: slow\n    invocation: sync\n",
		"nodes/schema.yml": zOutputSchemaYAML + "    config: {tags: [ok]}\n  - name: broken\n    config: {tags: [fail]}\n  - name: gate\n    config: {tags: [skip]}\n  - name: after\n    config: {tags: [skip]}\n  - name: slow\n    config: {tags: [slow]}\n",
		"nodes/z.sh":       zScriptWritingSummaryCountTags,
		"nodes/broken.sh":  "exit 1\n",
		"nodes/gate.sh":    `printf '{"status":"skip_downstream","output":"stop"}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/after.sh":   "# {{ ref('gate') }}\n" + `printf '{"status":"success","output":"after"}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/slow.sh":    "touch \"$KATABIRA_TEST_STARTED\"\nwhile true; do sleep 0.05; done\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	serverCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var work sync.WaitGroup
	handler := newWebhookHandler(serverCtx, server, &work, newInMemorySubmitter(serverCtx, server, &work))
	request := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader("go")))
		return w
	}

	ok := request("/ok")
	if ok.Code != http.StatusOK || ok.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("/ok: %d %v %s", ok.Code, ok.Header(), ok.Body.String())
	}
	var body struct {
		Summary string `json:"summary"`
		Count   int    `json:"count"`
		Run     string `json:"run"`
	}
	if err := json.Unmarshal(ok.Body.Bytes(), &body); err != nil {
		t.Fatalf("/ok body %q: %v", ok.Body.String(), err)
	}
	if body.Summary != "say \"hi\"\nbye" || body.Count != 3 || body.Run == "" {
		t.Fatalf("/ok body = %+v", body)
	}

	fail := request("/fail")
	if fail.Code != http.StatusInternalServerError || fail.Body.Len() != 0 {
		t.Fatalf("/fail: %d %q; want 500 with an empty body", fail.Code, fail.Body.String())
	}

	skip := request("/skip")
	if skip.Code != http.StatusOK || skip.Body.String() != "skipped" {
		t.Fatalf("/skip: %d %q", skip.Code, skip.Body.String())
	}

	empty := request("/empty")
	work.Wait()
	if empty.Code != http.StatusAccepted || empty.Body.Len() != 0 || empty.Header().Get("Content-Type") != "" {
		t.Fatalf("/empty: %d %q", empty.Code, empty.Body.String())
	}

	unguarded := request("/unguarded")
	if unguarded.Code != http.StatusInternalServerError || !strings.Contains(unguarded.Body.String(), "cannot render response") {
		t.Fatalf("/unguarded: %d %q; want 500 when the body reads a skipped node", unguarded.Code, unguarded.Body.String())
	}

	if got := request("/default"); got.Code != http.StatusOK || got.Body.Len() != 0 || got.Header().Get("Content-Type") != "" {
		t.Fatalf("/default: %d %v %q; want 200 with an empty body", got.Code, got.Header(), got.Body.String())
	}

	kick := request("/kick")
	work.Wait()
	if kick.Code != http.StatusAccepted || kick.Header().Get("Content-Type") != "text/plain" || !strings.HasPrefix(kick.Body.String(), "started 2") {
		t.Fatalf("/kick: %d %v %q", kick.Code, kick.Header(), kick.Body.String())
	}

	slow := make(chan *httptest.ResponseRecorder, 1)
	go func() { slow <- request("/slow") }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slow node did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if got := <-slow; got.Code != http.StatusServiceUnavailable || got.Body.Len() != 0 {
		t.Fatalf("/slow after shutdown: %d %s", got.Code, got.Body.String())
	}
}

func TestEndpointResponseSettingsAreCheckedAtStartup(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		want     string
	}{
		{"async で output", "invocation: async\n    response: {content-type: text/plain, body: \"{{ output('z') }}\"}", "not available in an async response"},
		{"選ばれていないノード", "tag: ok\n    invocation: sync\n    response: {content-type: text/plain, body: \"{{ output('other') }}\"}", `output "other" is not selected by this endpoint`},
		{"知らないノード", "invocation: sync\n    response: {content-type: text/plain, body: \"{{ status('nope') }}\"}", `unknown status "nope"`},
		{"項目名の誤り", "invocation: sync\n    response: {content-type: text/plain, body: \"{{ output('z').summry }}\"}", "endpoint /hook: response.body:"},
		{"content-type がない", "invocation: sync\n    response: {body: x}", "response.content-type is required when response is set"},
		{"content-type だけ", "response: {content-type: text/plain}", "response.body is required"},
		{"不正な invocation", "invocation: later", "invocation must be sync or async"},
		{"不正な content-type", "invocation: sync\n    response: {content-type: json, body: x}", "response.content-type"},
		{"実行時だけ呼ぶ output", "invocation: sync", `output "z" was not declared during preparation`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := writeProject(t, map[string]string{
				"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    " + tt.endpoint + "\n",
				"nodes/schema.yml": zOutputSchemaYAML + "    config: {tags: [ok]}\n",
				"nodes/z.sh":       zScriptWritingSummaryCountTags,
				"nodes/other.sh":   "echo other\n",
				"nodes/late.sh":    "{% if execute %}echo {{ output('z').summary | shell_quote }}{% endif %}\n",
			})
			if tt.name != "実行時だけ呼ぶ output" {
				if err := os.Remove(filepath.Join(project, "nodes", "late.sh")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := prepareServer(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("prepare error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestSampleCommentedEndpointsAreValid(t *testing.T) {
	project := filepath.Join(t.TempDir(), "sample")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"GOOGLE_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "KATABIRA_WEBHOOK_TOKEN"} {
		t.Setenv(name, "test")
	}
	configPath := filepath.Join(project, "katabira.yml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	uncommented := regexp.MustCompile(`(?m)^  # (- |  )`).ReplaceAllString(string(data), "  $1")
	if err := os.WriteFile(configPath, []byte(uncommented), 0600); err != nil {
		t.Fatal(err)
	}
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	invocations := map[string]string{}
	for _, ep := range server.endpoints {
		invocations[ep.config.Path] = ep.config.Invocation
	}
	if len(server.endpoints) != 5 || invocations["/compare/gemini-claude/sync"] != invocationSync || invocations["/compare/gemini-claude/async"] != invocationAsync {
		t.Fatalf("endpoints = %v", invocations)
	}
}
