package katabira

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestNodeTimeoutFailsTheNode(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":   "config-version: v0\nname: test\nnodes:\n  slow:\n    +timeout: 200ms\n",
		"nodes/slow.sh":  "sleep 10\n",
		"nodes/after.sh": "# {{ ref('slow') }}\n" + `printf '{"status":"success","output":"after"}' > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	started := time.Now()
	err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard)
	if err == nil || errors.Is(err, errRunCanceled) {
		t.Fatalf("run error = %v; a node timeout fails the run without canceling it", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("run took %s; the node should stop after 200ms", elapsed)
	}
	runID := onlyRunID(t, project)
	if slow := readNodeResult(t, project, runID, "slow"); slow.Status != "failed" || !strings.Contains(slow.Remarks, "node timed out after 200ms") {
		t.Fatalf("slow = %+v", slow)
	}
	if after := readNodeResult(t, project, runID, "after"); after.Status != "skipped" {
		t.Fatalf("after = %+v; the downstream node of a timed out node is skipped", after)
	}
}

func TestRunTimeoutFailsTheRun(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":   "config-version: v0\nname: test\nrun:\n  timeout: 300ms\n",
		"nodes/first.sh": "sleep 10\n",
	})
	err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard)
	if !errors.Is(err, errRunTimedOut) || errors.Is(err, errRunCanceled) {
		t.Fatalf("run error = %v; want run timed out, not canceled", err)
	}
	if first := readNodeResult(t, project, onlyRunID(t, project), "first"); first.Status != "failed" || !strings.Contains(first.Remarks, "run timed out after 300ms") {
		t.Fatalf("first = %+v", first)
	}
}

func TestTimeoutSettings(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"負の run.timeout", map[string]string{"katabira.yml": "config-version: v0\nname: test\nrun:\n  timeout: -1s\n"}, "run.timeout must be positive"},
		{"負の +timeout", map[string]string{"katabira.yml": "config-version: v0\nname: test\nnodes:\n  +timeout: -1s\n"}, "timeout must be positive"},
		{"読めない metadata timeout", map[string]string{"katabira.yml": "config-version: v0\nname: test\n", "nodes/a/SKILL.md": "---\nname: a\ndescription: d\nmetadata:\n  provider: gemini\n  model: m\n  timeout: soon\n---\nbody\n"}, "metadata timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{"nodes/z.sh": "echo z\n"}
			for path, content := range tt.files {
				files[path] = content
			}
			project := writeProject(t, files)
			if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("run error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestNodeTimeoutPrecedence(t *testing.T) {
	tree := &nodeConfigTree{config: nodeConfig{Timeout: time.Minute}, children: map[string]*nodeConfigTree{"a": {config: nodeConfig{Timeout: 2 * time.Minute}}}}
	nodes := map[string]*node{
		"a": {ID: "a", Kind: "shell", ConfigPath: []string{"a"}},
		"b": {ID: "b", Kind: "shell", ConfigPath: []string{"b"}, SchemaConfig: nodeConfig{Timeout: 3 * time.Minute}},
		"c": {ID: "c", Kind: "shell"},
	}
	if err := resolveNodeConfigs(nodes, tree, nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]time.Duration{"a": 2 * time.Minute, "b": 3 * time.Minute, "c": time.Minute} {
		if got := nodes[id].Config.Timeout; got != want {
			t.Errorf("%s timeout = %s, want %s", id, got, want)
		}
	}
}
