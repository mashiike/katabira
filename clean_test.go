package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanProjectRemovesOnlyRuns(t *testing.T) {
	project := t.TempDir()
	runFile := filepath.Join(project, ".katabira", "runs", "run-1", "input.txt")
	for _, path := range []string{runFile, filepath.Join(project, ".katabira", "keep.txt"), filepath.Join(project, "reports", "report.md")} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	if err := cleanProject(project, true, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Would remove") {
		t.Fatalf("dry run output = %q", output.String())
	}
	if _, err := os.Stat(runFile); err != nil {
		t.Fatalf("dry run removed a file: %v", err)
	}
	output.Reset()
	if err := cleanProject(project, false, &output); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(project, ".katabira", "runs")); !os.IsNotExist(err) {
		t.Fatalf("runs still exists: %v", err)
	}
	for _, path := range []string{filepath.Join(project, ".katabira", "keep.txt"), filepath.Join(project, "reports", "report.md")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("clean removed %s: %v", path, err)
		}
	}
	output.Reset()
	if err := cleanProject(project, false, &output); err != nil || !strings.Contains(output.String(), "No run artifacts") {
		t.Fatalf("second clean: %q, %v", output.String(), err)
	}
}

func TestCleanProjectRejectsSymlinkedArtifactDirectories(t *testing.T) {
	for _, symlink := range []string{".katabira", filepath.Join(".katabira", "runs")} {
		t.Run(symlink, func(t *testing.T) {
			project := t.TempDir()
			outside := t.TempDir()
			outsideFile := filepath.Join(outside, "keep.txt")
			if err := os.WriteFile(outsideFile, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(project, symlink)
			if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			if err := cleanProject(project, false, &bytes.Buffer{}); err == nil {
				t.Fatal("clean accepted symlinked artifact directory")
			}
			if _, err := os.Stat(outsideFile); err != nil {
				t.Fatalf("outside file changed: %v", err)
			}
		})
	}
}
