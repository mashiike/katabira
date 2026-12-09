package katabira

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillsInstallForProject(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		skillsDir string
		path      string
	}{
		{"", ".agents/skills/katabira-project/SKILL.md"},
		{".claude/skills", ".claude/skills/katabira-project/SKILL.md"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			args := []string{"skills", "install", "--project", project}
			if tt.skillsDir != "" {
				args = append(args, "--skills-dir", tt.skillsDir)
			}
			var output bytes.Buffer
			if err := runCLI(context.Background(), args, strings.NewReader(""), &output); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, filepath.FromSlash(tt.path))
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "name: katabira-project") || !strings.Contains(output.String(), filepath.Dir(path)) {
				t.Fatalf("skill or output is wrong: %q", output.String())
			}
			if err := runCLI(context.Background(), args, strings.NewReader(""), io.Discard); err != nil {
				t.Fatalf("reinstalling identical skill: %v", err)
			}
			if err := os.WriteFile(path, []byte("user edit"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := runCLI(context.Background(), args, strings.NewReader(""), io.Discard); err != nil {
				t.Fatalf("install over managed skill: %v", err)
			}
			data, err = os.ReadFile(path)
			if err != nil || string(data) != "user edit" {
				t.Fatalf("user edit was changed: %q, %v", data, err)
			}
		})
	}
}

func TestSkillsInstallRequiresProject(t *testing.T) {
	project := t.TempDir()
	if err := installProjectEditingSkill(project, "", io.Discard); err == nil {
		t.Fatal("expected a missing katabira configuration error")
	}
	if _, err := os.Stat(filepath.Join(project, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("unexpected skill directory: %v", err)
	}
}

func TestSkillsInstallKeepsUnmanagedSkill(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, ".agents", "skills", "katabira-project", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("user skill"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := installProjectEditingSkill(project, "", io.Discard); err == nil {
		t.Fatal("expected a conflict with an unmanaged skill")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "user skill" {
		t.Fatalf("unmanaged skill was changed: %q, %v", data, err)
	}
}
