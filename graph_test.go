package katabira

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGraphNeighborhood(t *testing.T) {
	nodes := map[string]*node{
		"a": {ID: "a"},
		"b": {ID: "b", Deps: []string{"a"}},
		"c": {ID: "c", Deps: []string{"a"}},
		"d": {ID: "d", Deps: []string{"b", "c"}},
	}
	for _, tt := range []struct {
		depth int
		want  []string
	}{
		{0, []string{"b"}},
		{1, []string{"a", "b", "d"}},
		{2, []string{"a", "b", "c", "d"}},
	} {
		selected, err := graphNeighborhood(nodes, "b", tt.depth)
		if err != nil {
			t.Fatal(err)
		}
		if len(selected) != len(tt.want) {
			t.Fatalf("depth %d selected %v, want %v", tt.depth, selected, tt.want)
		}
		for _, id := range tt.want {
			if !selected[id] {
				t.Fatalf("depth %d missing %s: %v", tt.depth, id, selected)
			}
		}
	}
	if _, err := graphNeighborhood(nodes, "missing", 1); err == nil {
		t.Fatal("expected unknown node error")
	}
	mermaid := graphMermaid(nodes, map[string]bool{"a": true, "b": true}, "b")
	if !strings.Contains(mermaid, "n0 --> n1") || strings.Contains(mermaid, "n2") {
		t.Fatalf("unexpected Mermaid graph:\n%s", mermaid)
	}
	list := graphDependencyList(nodes, map[string]bool{"a": true, "b": true, "c": true, "d": true})
	if !strings.Contains(list, "d <- b, c") {
		t.Fatalf("missing converging dependencies:\n%s", list)
	}
}

func TestDrawProjectGraph(t *testing.T) {
	project := t.TempDir()
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := drawProjectGraph(project, "criteria", 0, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "criteria (focus)") || strings.Contains(output.String(), "gemini") {
		t.Fatalf("depth 0 drawing:\n%s", output.String())
	}
	output.Reset()
	if err := drawProjectGraph(project, "criteria", 1, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "gemini") || !strings.Contains(output.String(), "prepare-report") || strings.Contains(output.String(), "synthesis") {
		t.Fatalf("depth 1 drawing:\n%s", output.String())
	}
	if !strings.Contains(output.String(), "criteria (skill): Decide the criteria for comparing LLMs and where to save the report") ||
		!strings.Contains(output.String(), "prepare-report (shell): Create the report directory") {
		t.Fatalf("node descriptions are missing:\n%s", output.String())
	}
	if err := drawProjectGraph(project, "criteria", -1, io.Discard); err == nil {
		t.Fatal("expected negative depth error")
	}
	if _, err := os.Stat(filepath.Join(project, ".katabira")); !os.IsNotExist(err) {
		t.Fatalf("graph command created run artifacts: %v", err)
	}
}
