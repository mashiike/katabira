package katabira

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestInitAndPrepareSample(t *testing.T) {
	project := filepath.Join(t.TempDir(), "llm-comparison")
	if err := initProject(project, strings.NewReader("\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(project, ".katabira")); !os.IsNotExist(err) {
		t.Fatalf(".katabira exists after init: %v", err)
	}
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 7 {
		t.Fatalf("got %d nodes, want 7", len(nodes))
	}
	if err := loadNodes(nodes, filepath.Join(project, ".katabira", "runs", "test-run")); err != nil {
		t.Fatal(err)
	}
	if err := loadNodeSchemas(project, nodes); err != nil {
		t.Fatal(err)
	}
	checks := map[string][]string{
		"criteria":       nil,
		"gemini":         {"criteria"},
		"claude":         {"criteria"},
		"gpt":            {"criteria"},
		"synthesis":      {"claude", "gemini", "gpt"},
		"prepare-report": {"criteria"},
		"write-report":   {"prepare-report", "synthesis"},
	}
	for id, want := range checks {
		if !slices.Equal(nodes[id].Deps, want) {
			t.Errorf("%s deps = %v, want %v", id, nodes[id].Deps, want)
		}
	}
	for id := range checks {
		if nodes[id].Schema == "" {
			t.Errorf("%s has no output schema", id)
		}
	}
	if enforcedSchema(nodes["criteria"]) == "" || enforcedSchema(nodes["prepare-report"]) == "" {
		t.Fatal("skill and shell node schemas should be enforced")
	}
	if nodes["write-report"].Meta.AllowedTools != "Edit(reports/**)" || len(nodes["write-report"].AllowRules) != 1 {
		t.Fatal("write-report tool declaration was not loaded")
	}
}

func TestSkillSubtreeIsNotNode(t *testing.T) {
	project := t.TempDir()
	files := map[string]string{
		"nodes/sample/criteria/SKILL.md":          "---\nname: criteria\ndescription: test\n---\nbody",
		"nodes/sample/criteria/prepare-report.sh": "echo not-a-node",
		"nodes/sample/real.sh":                    "echo a-node",
	}
	for path, content := range files {
		full := filepath.Join(project, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes["prepare-report"] != nil || nodes["criteria"] == nil || nodes["real"] == nil {
		t.Fatalf("wrong discovery: %v", nodes)
	}
}

func TestPrepareReportShell(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadNodes(nodes, filepath.Join(project, ".katabira", "runs", "test-run")); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(project, ".katabira", "runs", "test-run")
	criteriaDir := filepath.Join(runDir, "nodes", "criteria")
	shellDir := filepath.Join(runDir, "nodes", "prepare-report")
	for _, dir := range []string{criteriaDir, shellDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	reportDir := "reports/example with spaces"
	result := nodeResult{
		Status: "success",
		Raw:    `{"report_dir":"` + reportDir + `"}`,
		Output: json.RawMessage(`{"report_dir":"` + reportDir + `"}`),
	}
	if err := writeJSON(filepath.Join(criteriaDir, "result.json"), result); err != nil {
		t.Fatal(err)
	}
	prepared, err := renderNodeTemplate(nodes["prepare-report"].Source, nodeTemplateVars{Execute: true, RunID: "test-run", Ref: func(id string) (string, error) {
		return filepath.Join(criteriaDir, "result.json"), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shellDir, "rendered.sh"), []byte(prepared), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadNodeSchemas(project, nodes); err != nil {
		t.Fatal(err)
	}
	got := runShell(context.Background(), project, shellDir, prepared, nodes["prepare-report"].Schema)
	if got.Status != "success" {
		t.Fatalf("shell result: %+v", got)
	}
	if len(got.Output) == 0 || got.Raw == "" {
		t.Fatalf("shell outputs = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(project, reportDir)); err != nil {
		t.Fatal(err)
	}
}

func TestRunStopsBeforeNodesWhenProviderCannotBeBuilt(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "")
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	err := runProject(context.Background(), project, strings.NewReader("比較してください"), &output)
	if err == nil || !strings.Contains(err.Error(), `provider "gemini"`) || !strings.Contains(err.Error(), "auth.api_key") {
		t.Fatalf("run without API key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(project, ".katabira", "runs")); !os.IsNotExist(err) {
		t.Fatalf("run directory was created: %v", err)
	}
}

func TestRunPersistsFailureAndSkipsDependents(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "test")
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	withScriptedModel(t, finalJSON(`{"status":"failed","remarks":"model failed"}`))
	var output strings.Builder
	if err := runProject(context.Background(), project, strings.NewReader("比較してください"), &output); err == nil {
		t.Fatal("run with a failing node unexpectedly succeeded")
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("run directory: %v, %v", runs, err)
	}
	runDir := filepath.Join(project, ".katabira", "runs", runs[0].Name())
	data, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state runNodeStatus
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if state.NodeStatus["criteria"] != "failed" || state.NodeStatus["prepare-report"] != "skipped" || state.NodeStatus["write-report"] != "skipped" {
		t.Fatalf("unexpected state: %v", state)
	}
	if _, err := os.Stat(filepath.Join(runDir, "nodes", "write-report", "result.json")); err != nil {
		t.Fatalf("skipped result was not persisted: %v", err)
	}
}

func TestShellOutputSchemaFailureKeepsRawOutput(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    output:\n      - {name: count, type: integer}\n",
		"nodes/a.sh":       `printf '{"status":"success","output":{"count":"bad"}}' > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	var stdout strings.Builder
	if err := runProject(t.Context(), project, strings.NewReader("request"), &stdout); err == nil {
		t.Fatal("run with invalid shell output unexpectedly succeeded")
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	data, err := os.ReadFile(filepath.Join(project, ".katabira", "runs", runs[0].Name(), "nodes", "a", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result nodeResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	var raw struct{ Count string }
	if err := json.Unmarshal([]byte(result.Raw), &raw); err != nil {
		t.Fatal(err)
	}
	if result.Status != "failed" || raw.Count != "bad" || len(result.Output) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestResumeReusesSuccessfulNodes(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "nodes"), 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nnodes:\n  +provider: gemini\n  +model: unused\n",
		"nodes/a.sh":   "#!/bin/sh\nprintf '{\"status\":\"success\",\"output\":{\"value\":1}}' > \"$KATABIRA_RESULT_FILE\"\n",
		"nodes/b.sh":   "#!/bin/sh\n# {{ ref('a') }}\nexit 1\n",
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(project, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	var output strings.Builder
	if err := runProject(context.Background(), project, strings.NewReader("request"), &output); err == nil {
		t.Fatal("initial run unexpectedly succeeded")
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("run directory: %v, %v", runs, err)
	}
	files["nodes/b.sh"] = "#!/bin/sh\n# {{ ref('a') }}\nprintf '{\"status\":\"success\",\"output\":{\"value\":2}}' > \"$KATABIRA_RESULT_FILE\"\n"
	if err := os.WriteFile(filepath.Join(project, "nodes/b.sh"), []byte(files["nodes/b.sh"]), 0644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := runProjectWithResume(context.Background(), project, strings.NewReader(""), &output, runs[0].Name()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "a: reused") || !strings.Contains(output.String(), "b: success") {
		t.Fatalf("resume output: %s", output.String())
	}
}

func TestRunWritesRunFormatVersion(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/a.sh":   "#!/bin/sh\nprintf '{\"status\":\"success\",\"output\":\"ok\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	if err := runProject(context.Background(), project, strings.NewReader("request"), io.Discard); err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("run directory: %v, %v", runs, err)
	}
	runDir := filepath.Join(project, ".katabira", "runs", runs[0].Name())
	for _, file := range []string{"selection.json", "state.json", "nodes/a/result.json"} {
		data, err := os.ReadFile(filepath.Join(runDir, file))
		if err != nil {
			t.Fatal(err)
		}
		var saved struct {
			RunFormatVersion string `json:"run-format-version"`
		}
		if err := json.Unmarshal(data, &saved); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if saved.RunFormatVersion != "v0" {
			t.Fatalf("%s run-format-version = %q", file, saved.RunFormatVersion)
		}
	}
}

func TestResumeRejectsOtherRunFormatVersion(t *testing.T) {
	setVersion := func(version any) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			t.Helper()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var saved map[string]any
			if err := json.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			if version == nil {
				delete(saved, "run-format-version")
			} else {
				saved["run-format-version"] = version
			}
			if err := writeJSON(path, saved); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name    string
		file    string
		mutate  func(*testing.T, string)
		wantErr string
	}{
		{"成功した result.json に版がない", "nodes/a/result.json", setVersion(nil), "run-format-version"},
		{"成功した result.json の版が違う", "nodes/a/result.json", setVersion("v9"), "run-format-version"},
		{"失敗した result.json の版が違う", "nodes/b/result.json", setVersion("v9"), "run-format-version"},
		{"selection.json に版がない", "selection.json", setVersion(nil), "run-format-version"},
		{"selection.json の版が違う", "selection.json", setVersion("v9"), "run-format-version"},
		{"selection.json がない", "selection.json", func(t *testing.T, path string) {
			t.Helper()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, "resume selection is missing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			project := writeProject(t, map[string]string{
				"katabira.yml": "config-version: v0\nname: test\n",
				"nodes/a.sh":   "#!/bin/sh\nprintf '{\"status\":\"success\",\"output\":\"ok\"}' > \"$KATABIRA_RESULT_FILE\"\n",
				"nodes/b.sh":   "#!/bin/sh\n# {{ ref('a') }}\nexit 1\n",
			})
			if err := runProject(context.Background(), project, strings.NewReader("request"), io.Discard); err == nil {
				t.Fatal("initial run unexpectedly succeeded")
			}
			runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
			if err != nil || len(runs) != 1 {
				t.Fatalf("run directory: %v, %v", runs, err)
			}
			tc.mutate(t, filepath.Join(project, ".katabira", "runs", runs[0].Name(), tc.file))
			var output strings.Builder
			err = runProjectWithResume(context.Background(), project, strings.NewReader(""), &output, runs[0].Name())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q, output:\n%s", err, tc.wantErr, output.String())
			}
		})
	}
}

func TestRunRendersTemplateTwiceWithExecute(t *testing.T) {
	const success = `printf '{"status":"success","output":{"run":"%s"}}' {{ run_id | shell_quote }} > "$KATABIRA_RESULT_FILE"` + "\n"
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nnodes:\n  +provider: gemini\n  +model: m\n",
		"nodes/a.sh":   success,
		"nodes/b.sh":   "{% if execute %}test -f {{ ref('a') | shell_quote }}\n{% endif %}" + success,
		"nodes/c.sh":   "{% if execute %}test -f {{ ref('z') | shell_quote }}\n{% endif %}" + success,
		"nodes/d.sh":   "test -f {{ ref('z') | shell_quote }}\n" + success,
		"nodes/z.sh":   success,
	})
	var out strings.Builder
	err := runProject(t.Context(), project, strings.NewReader("go"), &out)
	if err == nil {
		t.Fatalf("run succeeded, want c to fail; output:\n%s", out.String())
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	runID := runs[0].Name()
	read := func(id string) nodeResult {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(project, ".katabira", "runs", runID, "nodes", id, "result.json"))
		if err != nil {
			t.Fatal(err)
		}
		var result nodeResult
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	b := read("b")
	var output struct{ Run string }
	if err := json.Unmarshal([]byte(b.Raw), &output); err != nil {
		t.Fatal(err)
	}
	var objectOutput struct{ Run string }
	if err := json.Unmarshal(b.Output, &objectOutput); err != nil || objectOutput.Run != runID {
		t.Errorf("b output = %s, raw = %q, err = %v; a node without a schema keeps the object it wrote", b.Output, b.Raw, err)
	}
	if b.Status != "success" || output.Run != runID {
		t.Errorf("b = %+v; a ran earlier, so the execute-only ref should resolve and run_id should be %s", b, runID)
	}
	if got := read("c"); got.Status != "failed" || !strings.Contains(got.Remarks, `ref "z" has no successful result`) {
		t.Errorf("c = %+v; z had not run yet", got)
	}
	if got := read("d"); got.Status != "success" {
		t.Errorf("d = %+v; a ref found while parsing must run z first", got)
	}
}

func TestSplitSkillFollowsAgentSkillsFrontmatter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		frontmatter string
		wantErr     bool
		want        map[string]string
	}{
		{"metadata に katabira の設定を文字列で書ける", "name: a\ndescription: d\nmetadata:\n  provider: bedrock\n  model: m\n  tags: \"x y\"\n  bash-envs: \"GH_TOKEN AWS_PROFILE\"\n", false,
			map[string]string{"provider": "bedrock", "model": "m", "tags": "x y", "bash-envs": "GH_TOKEN AWS_PROFILE"}},
		{"仕様の license と compatibility と他クライアントの metadata キーを受け付ける", "name: a\ndescription: d\nlicense: MIT\ncompatibility: any\nmetadata:\n  author: example-org\n  version: \"1.0\"\n", false,
			map[string]string{"author": "example-org", "version": "1.0"}},
		{"最上位の agent は仕様にないので拒否する", "name: a\ndescription: d\nagent:\n  provider: bedrock\n", true, nil},
		{"metadata の値の配列は拒否する", "name: a\ndescription: d\nmetadata:\n  tags: [x, y]\n", true, nil},
		{"metadata の値のブロック配列も拒否する", "name: a\ndescription: d\nmetadata:\n  bash-envs:\n    - GH_TOKEN\n", true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			meta, body, err := splitSkill("---\n" + tt.frontmatter + "---\nbody\n")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("splitSkill succeeded with metadata %v", meta.Metadata)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if body != "body\n" || !maps.Equal(meta.Metadata, tt.want) {
				t.Fatalf("metadata = %v, body = %q", meta.Metadata, body)
			}
		})
	}
}

func TestResumeDoesNotReadPreviousShellResult(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/a.sh":   "#!/bin/sh\nprintf '{\"status\":\"success\",\"output\":\"STALE\"}' > \"$KATABIRA_RESULT_FILE\"\nexit 1\n",
	})
	if err := runProject(context.Background(), project, strings.NewReader("request"), io.Discard); err == nil {
		t.Fatal("initial run unexpectedly succeeded")
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("run directory: %v, %v", runs, err)
	}
	if err := os.WriteFile(filepath.Join(project, "nodes", "a.sh"), []byte("#!/bin/sh\nexit 0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if err := runProjectWithResume(context.Background(), project, strings.NewReader(""), &output, runs[0].Name()); err == nil {
		t.Fatalf("resume reused the previous shell result: %s", output.String())
	}
	if !strings.Contains(output.String(), "a: failed") {
		t.Fatalf("resume output: %s", output.String())
	}
}

func TestRunShellKillsChildProcessesOnCancel(t *testing.T) {
	nodeDir := t.TempDir()
	pidFile := filepath.Join(nodeDir, "child.pid")
	script := "sleep 30 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(filepath.Join(nodeDir, "rendered.sh"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan nodeResult, 1)
	go func() { done <- runShell(ctx, nodeDir, nodeDir, script, "") }()
	var pid int
	deadline := time.Now().Add(10 * time.Second)
	for pid == 0 {
		if data, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(data), "\n") {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(data))); err != nil {
				t.Fatal(err)
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	deadline = time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("child process %d survived cancellation", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
