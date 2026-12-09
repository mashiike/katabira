package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const inputDumpScript = "printf '%s' {{ input() | tojson | shell_quote }} > \"$KATABIRA_TEST_DUMP\"\n" +
	`printf '{"status":"success","output":"ok"}' > "$KATABIRA_RESULT_FILE"` + "\n"

func readDump(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRunInputFollowsContentType(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		stdin       string
		want        string
	}{
		{"指定なしは JSON でも文字列", "", `{"channel":"x"}`, `"{\"channel\":\"x\"}"`},
		{"指定なしの数字も文字列", "", "123", `"123"`},
		{"application/json は JSON の値", "application/json", `{"channel":"x"}`, `{"channel":"x"}`},
		{"パラメータ付きの application/json", "application/json; charset=utf-8", `[1,2]`, `[1,2]`},
		{"+json の型も JSON", "application/problem+json", `{"channel":"x"}`, `{"channel":"x"}`},
		{"text/plain は文字列", "text/plain", "hello", `"hello"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dump := filepath.Join(t.TempDir(), "dump")
			t.Setenv("KATABIRA_TEST_DUMP", dump)
			project := writeProject(t, map[string]string{
				"katabira.yml": "config-version: v0\nname: test\n",
				"nodes/a.sh":   inputDumpScript,
			})
			if err := runProjectWithTag(t.Context(), project, strings.NewReader(tt.stdin), io.Discard, "", "", "", "", tt.contentType); err != nil {
				t.Fatal(err)
			}
			if got := readDump(t, dump); got != tt.want {
				t.Fatalf("input() | tojson = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestRunRejectsInputThatIsNotItsContentType(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/a.sh":   inputDumpScript,
	})
	err := runProjectWithTag(t.Context(), project, strings.NewReader("Compare these LLMs"), io.Discard, "", "", "", "", "application/json")
	if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("run error = %v, want invalid JSON", err)
	}
	if _, err := os.Stat(filepath.Join(project, ".katabira", "runs")); !os.IsNotExist(err) {
		t.Fatalf("runs directory: %v; a rejected input must not create a run", err)
	}
	if err := runProjectWithTag(t.Context(), project, strings.NewReader("x"), io.Discard, "", "", "", "", "json"); err == nil || !strings.Contains(err.Error(), "invalid content type") {
		t.Fatalf("run error = %v, want invalid content type", err)
	}
	if err := runProjectWithTag(t.Context(), project, nil, io.Discard, "r1", "", "", "", "application/json"); err == nil || !strings.Contains(err.Error(), "--resume") {
		t.Fatalf("run error = %v, want --content-type refused with --resume", err)
	}
}

func TestResumeKeepsInputMediaType(t *testing.T) {
	dir := t.TempDir()
	dump, marker := filepath.Join(dir, "dump"), filepath.Join(dir, "failed-once")
	t.Setenv("KATABIRA_TEST_DUMP", dump)
	t.Setenv("KATABIRA_TEST_MARKER", marker)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/a.sh":   "if [ ! -e \"$KATABIRA_TEST_MARKER\" ]; then touch \"$KATABIRA_TEST_MARKER\"; exit 1; fi\n" + inputDumpScript,
	})
	if err := runProjectWithTag(t.Context(), project, strings.NewReader(`{"channel":"x"}`), io.Discard, "", "", "", "", "application/json"); err == nil {
		t.Fatal("first run succeeded; a.sh fails once")
	}
	runID := onlyRunID(t, project)
	if err := runProjectWithTag(t.Context(), project, nil, io.Discard, runID, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := readDump(t, dump); got != `{"channel":"x"}` {
		t.Fatalf("input() after resume = %s; the resumed run must keep application/json", got)
	}
}

func TestInputFieldsWithoutSchemaAreReadWhenTheNodeRuns(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		stdin       string
		want        string
	}{
		{"JSON の項目は読める", "application/json", `{"channel":"x"}`, "x"},
		{"項目のない値はノードの実行時に失敗する", "", `{"channel":"x"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dump := filepath.Join(t.TempDir(), "dump")
			t.Setenv("KATABIRA_TEST_DUMP", dump)
			project := writeProject(t, map[string]string{
				"katabira.yml": "config-version: v0\nname: test\n",
				"nodes/a.sh": "printf '%s' {{ input().channel | shell_quote }} > \"$KATABIRA_TEST_DUMP\"\n" +
					`printf '{"status":"success","output":"ok"}' > "$KATABIRA_RESULT_FILE"` + "\n",
			})
			err := runProjectWithTag(t.Context(), project, strings.NewReader(tt.stdin), io.Discard, "", "", "", "", tt.contentType)
			if tt.want == "" {
				if err == nil || strings.Contains(err.Error(), "prepare") {
					t.Fatalf("run error = %v; reading a field that is not there must fail when the node runs, not while preparing", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := readDump(t, dump); got != tt.want {
				t.Fatalf("input().channel = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEndpointInputFollowsContentType(t *testing.T) {
	echo := `printf '{"status":"success","output":%s}' {{ input() | tojson | shell_quote }} > "$KATABIRA_RESULT_FILE"` + "\n"
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n" +
			"  - path: /typed\n    auth: {type: none}\n    tag: typed\n    invocation: sync\n    input:\n      - {name: channel, type: string}\n      - {name: count, type: integer, required: false}\n" +
			"    response: {content-type: application/json, body: \"{{ output('typed') | tojson }}\"}\n" +
			"  - path: /free\n    methods: [POST, GET]\n    auth: {type: none}\n    tag: free\n    invocation: sync\n" +
			"    response: {content-type: application/json, body: \"{{ output('free') | tojson }}\"}\n",
		"nodes/schema.yml": "nodes:\n  - name: typed\n    config: {tags: [typed]}\n  - name: free\n    config: {tags: [free]}\n",
		"nodes/typed.sh":   "# {{ input().channel }}\n" + echo,
		"nodes/free.sh":    echo,
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, nil, &work)
	tests := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		wantCode    int
		wantBody    string
	}{
		{"スキーマありの JSON", "", "/typed", "application/json", `{"channel":"x"}`, http.StatusOK, `{"channel":"x","count":null}`},
		{"スキーマありで JSON の後に余計なデータがあれば 422", "", "/typed", "application/json", `{"channel":"x"} x`, http.StatusUnprocessableEntity, ""},
		{"スキーマありで int64 に収まらない整数は 422", "", "/typed", "application/json", `{"channel":"x","count":1e30}`, http.StatusUnprocessableEntity, ""},
		{"スキーマありに text/plain は 415", "", "/typed", "text/plain", `{"channel":"x"}`, http.StatusUnsupportedMediaType, ""},
		{"スキーマありに Content-Type なしは 415", "", "/typed", "", `{"channel":"x"}`, http.StatusUnsupportedMediaType, ""},
		{"スキーマありで形が違えば 422", "", "/typed", "application/json", `{"channel":1}`, http.StatusUnprocessableEntity, ""},
		{"スキーマなしの JSON は JSON の値", "", "/free", "application/json", `{"channel":"x"}`, http.StatusOK, `{"channel":"x"}`},
		{"スキーマなしの +json も JSON の値", "", "/free", "application/problem+json", `[1,"a"]`, http.StatusOK, `[1,"a"]`},
		{"スキーマなしで JSON と名乗って JSON でなければ 400", "", "/free", "application/json", "hello", http.StatusBadRequest, ""},
		{"スキーマなしの text/plain は JSON に見えても文字列", "", "/free", "text/plain", `{"channel":"x"}`, http.StatusOK, `"{\"channel\":\"x\"}"`},
		{"スキーマなしで JSON と名乗る空の本文は 400", "", "/free", "application/json", "", http.StatusBadRequest, ""},
		{"スキーマなしの空の本文は空の文字列", "", "/free", "", "", http.StatusOK, `""`},
		{"スキーマなしで大きな数は桁を保つ", "", "/free", "application/json", `[12345678901234567890,1.0,1e400]`, http.StatusOK, `[12345678901234567890,1.0,1e400]`},
		{"本文のない GET はクエリ文字列を文字列で渡す", http.MethodGet, "/free?a=1", "application/json", "", http.StatusOK, `"a=1"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := tt.method
			if method == "" {
				method = http.MethodPost
			}
			r := httptest.NewRequest(method, tt.path, strings.NewReader(tt.body))
			if tt.contentType != "" {
				r.Header.Set("Content-Type", tt.contentType)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.wantCode {
				t.Fatalf("status = %d %s, want %d", w.Code, w.Body.String(), tt.wantCode)
			}
			if tt.wantBody != "" && w.Body.String() != tt.wantBody {
				t.Fatalf("body = %s, want %s", w.Body.String(), tt.wantBody)
			}
		})
	}
	work.Wait()
	ran := 0
	for _, tt := range tests {
		if tt.wantCode == http.StatusOK {
			ran++
		}
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != ran {
		t.Fatalf("runs = %d, %v; want %d, one per accepted request, so that rejected requests create no run", len(runs), err, ran)
	}
}

func TestEndpointInputFieldsWithoutSchemaPassStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /free\n    auth: {type: none}\n",
		"nodes/a.sh":   "echo {{ input().channel | shell_quote }}\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatalf("prepare error = %v; reading a field of an input without a schema is discouraged but allowed", err)
	}
	server.close()
}

func TestRunCLIPassesContentType(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "dump")
	t.Setenv("KATABIRA_TEST_DUMP", dump)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/a.sh":   inputDumpScript,
	})
	args := []string{"run", "--project", project, "--content-type", "application/json"}
	if err := runCLI(t.Context(), args, strings.NewReader(`{"channel":"x"}`), io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readDump(t, dump); got != `{"channel":"x"}` {
		t.Fatalf("input() | tojson = %s, want the JSON value", got)
	}
}

func TestInputCallsReturnFreshValues(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "dump")
	t.Setenv("KATABIRA_TEST_DUMP", dump)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/a.sh":   "{% if execute %}# {{ input().reverse() }}{% endif %}\n" + `printf '{"status":"success","output":"a"}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/b.sh":   "# {{ ref('a') }}\n" + inputDumpScript,
	})
	if err := runProjectWithTag(t.Context(), project, strings.NewReader(`[1,2,3]`), io.Discard, "", "", "", "", "application/json"); err != nil {
		t.Fatal(err)
	}
	if got := readDump(t, dump); got != `[1,2,3]` {
		t.Fatalf("input() in b = %s; a change made by a must not reach b", got)
	}
}

func TestInputMediaType(t *testing.T) {
	tests := []struct {
		contentType string
		want        string
		json        bool
	}{
		{"application/json", "application/json", true},
		{"Application/JSON; charset=utf-8", "application/json", true},
		{"application/json; charset", "application/json", true},
		{"application/problem+json", "application/problem+json", true},
		{"text/x+json", "text/x+json", false},
		{"application/jsonx", "application/jsonx", false},
		{"text/plain", "text/plain", false},
		{"json", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.contentType, func(t *testing.T) {
			got := inputMediaType(tt.contentType)
			if got != tt.want || isJSONMediaType(got) != tt.json {
				t.Fatalf("inputMediaType(%q) = %q (JSON %v), want %q (JSON %v)", tt.contentType, got, isJSONMediaType(got), tt.want, tt.json)
			}
		})
	}
}

func TestGraphDrawsNodesThatReadFields(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /typed\n    auth: {type: none}\n    input:\n      - {name: channel, type: string}\n",
		"nodes/schema.yml": zOutputSchemaYAML,
		"nodes/z.sh":       zScriptWritingSummaryCountTags,
		"nodes/a.sh":       "echo {{ input().channel | shell_quote }} {{ output('z').summary | shell_quote }}\n",
	})
	var out strings.Builder
	if err := drawProjectGraph(project, "", 2, &out); err != nil {
		t.Fatalf("graph: %v; graph must draw nodes that read fields of input() and output()", err)
	}
	if !strings.Contains(out.String(), "a (shell)") {
		t.Fatalf("graph = %s", out.String())
	}
}

func TestResumeRestoresEndpointInputSchema(t *testing.T) {
	dir := t.TempDir()
	dump, marker := filepath.Join(dir, "dump"), filepath.Join(dir, "failed-once")
	t.Setenv("KATABIRA_TEST_DUMP", dump)
	t.Setenv("KATABIRA_TEST_MARKER", marker)
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\nendpoints:\n  - path: /typed\n    auth: {type: none}\n    tag: typed\n    invocation: sync\n    input:\n      - {name: channel, type: string}\n      - {name: count, type: integer, required: false}\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [typed]}\n",
		"nodes/a.sh":       "if [ ! -e \"$KATABIRA_TEST_MARKER\" ]; then touch \"$KATABIRA_TEST_MARKER\"; exit 1; fi\n" + inputDumpScript,
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, nil, &work)
	r := httptest.NewRequest(http.MethodPost, "/typed", strings.NewReader(`{"channel":"x"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	work.Wait()
	server.close()
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("first request = %d; a.sh fails once", w.Code)
	}
	runID := onlyRunID(t, project)
	if err := runProjectWithTag(t.Context(), project, nil, io.Discard, runID, "", "", "typed", ""); err != nil {
		t.Fatal(err)
	}
	if got := readDump(t, dump); got != `{"channel":"x","count":null}` {
		t.Fatalf("input() after resume = %s; the resumed run must decode with the endpoint's input schema", got)
	}
	if err := os.WriteFile(filepath.Join(project, "katabira.yml"), []byte("config-version: v0\nname: test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err = runProjectWithTag(t.Context(), project, nil, io.Discard, runID, "", "", "typed", "")
	if err == nil || !strings.Contains(err.Error(), "no longer has") {
		t.Fatalf("resume error = %v; want the missing endpoint reported", err)
	}
}
