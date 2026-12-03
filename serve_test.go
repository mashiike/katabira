package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestSampleEndpointsBuildTwoModelDAGs(t *testing.T) {
	project := filepath.Join(t.TempDir(), "sample")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"GOOGLE_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
		t.Setenv(name, "test")
	}
	endpoints, err := prepareEndpoints(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 3 {
		t.Fatalf("endpoints = %d", len(endpoints))
	}
	want := map[string][]string{
		"gemini-claude": {"claude", "gemini"},
		"gemini-gpt":    {"gemini", "gpt"},
		"claude-gpt":    {"claude", "gpt"},
	}
	for _, ep := range endpoints {
		if len(ep.plan.nodes) != 6 {
			t.Errorf("%s: %d nodes", ep.config.Tag, len(ep.plan.nodes))
		}
		if !slices.Equal(ep.plan.nodes["synthesis"].Deps, want[ep.config.Tag]) {
			t.Errorf("%s: synthesis deps = %v", ep.config.Tag, ep.plan.nodes["synthesis"].Deps)
		}
	}
	all, err := prepareProject(t.Context(), project, "", "", "", "all")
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
	if _, err := prepareEndpoints(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `provider "gemini"`) {
		t.Fatalf("startup error = %v", err)
	}
}

func TestWebhookAcceptsValidatedInputAndRunsSelectedNodes(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /one\n    methods: [POST, PATCH]\n    tag: one\n    input:\n      - {name: request, type: string}\n  - path: /all\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [one]}\n  - name: b\n    config: {tags: [two]}\n",
		"nodes/a.sh":       "printf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
		"nodes/b.sh":       "printf '{\"status\":\"success\",\"output\":\"b\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	endpoints, err := prepareEndpoints(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), endpoints, nil, &work)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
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
	if err != nil || !strings.Contains(string(data), `"status": "success"`) {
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
		"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n    tag: selected\n",
		"nodes/schema.yml": "nodes:\n  - name: b\n    config: {tags: [selected]}\n",
		"nodes/a.sh":       "echo a\n",
		"nodes/b.sh":       "# {{ ref('a') }}\n",
	})
	if _, err := prepareEndpoints(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `unknown ref "a"`) {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestEndpointRejectsUnknownSelectedNodeAtStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n",
		"nodes/a.sh":   "{% if selected('typo') %}echo nope{% endif %}\n",
	})
	if _, err := prepareEndpoints(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `unknown selected node "typo"`) {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestEndpointRejectsExecuteOnlyRefAtStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n",
		"nodes/a.sh":   "echo a\n",
		"nodes/b.sh":   "{% if execute %}# {{ ref('a') }}{% endif %}\n",
	})
	if _, err := prepareEndpoints(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), `was not declared during preparation`) {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestEndpointRejectsEmptyInputSchema(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /broken\n    input: []\n",
		"nodes/a.sh":   "echo a\n",
	})
	if _, err := prepareEndpoints(t.Context(), project, "", ""); err == nil || !strings.Contains(err.Error(), "input must list at least one field") {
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
	if err := runProjectWithTag(context.Background(), project, strings.NewReader("hello"), io.Discard, "", "", "", "one"); err != nil {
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
