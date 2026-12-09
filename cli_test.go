package katabira

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
)

func TestCLIWithoutArgumentsShowsHelp(t *testing.T) {
	var output bytes.Buffer
	if err := runCLI(context.Background(), nil, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Usage: katabira <command>", "katabira init my-project", "katabira run --project my-project"} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("help does not contain %q:\n%s", expected, output.String())
		}
	}
}

func TestCLIParsing(t *testing.T) {
	for _, tt := range []struct {
		name  string
		args  []string
		check func(*testing.T, cli)
	}{
		{"init default directory", []string{"init"}, func(t *testing.T, c cli) {
			if c.Init.Directory != "." {
				t.Fatalf("directory = %q", c.Init.Directory)
			}
		}},
		{"init directory", []string{"init", "example"}, func(t *testing.T, c cli) {
			if c.Init.Directory != "example" {
				t.Fatalf("directory = %q", c.Init.Directory)
			}
		}},
		{"run options", []string{"run", "--project", "example", "--profiles", "other.yml", "--profile", "staging", "--resume", "run-id"}, func(t *testing.T, c cli) {
			if c.Run.Project != "example" || c.Run.Profiles != "other.yml" || c.Run.Profile != "staging" || c.Run.Resume != "run-id" {
				t.Fatalf("run options = %+v", c.Run)
			}
		}},
		{"run tag", []string{"run", "--tag", "gemini-claude"}, func(t *testing.T, c cli) {
			if c.Run.Tag != "gemini-claude" {
				t.Fatalf("tag = %q", c.Run.Tag)
			}
		}},
		{"serve options", []string{"serve", "--project", "example", "--listen", "127.0.0.1:9090"}, func(t *testing.T, c cli) {
			if c.Serve.Project != "example" || c.Serve.Listen != "127.0.0.1:9090" {
				t.Fatalf("serve options = %+v", c.Serve)
			}
		}},
		{"legacy run options", []string{"run", "-project=example", "-profile", "staging"}, func(t *testing.T, c cli) {
			if c.Run.Project != "example" || c.Run.Profile != "staging" {
				t.Fatalf("run options = %+v", c.Run)
			}
		}},
		{"graph focus and depth", []string{"graph", "synthesis", "--project", "example", "--depth", "3"}, func(t *testing.T, c cli) {
			if c.Graph.Node != "synthesis" || c.Graph.Project != "example" || c.Graph.Depth != 3 {
				t.Fatalf("graph options = %+v", c.Graph)
			}
		}},
		{"clean dry run", []string{"clean", "--project", "example", "--dry-run"}, func(t *testing.T, c cli) {
			if c.Clean.Project != "example" || !c.Clean.DryRun {
				t.Fatalf("clean options = %+v", c.Clean)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var commands cli
			parser, err := kong.New(&commands, kong.Name("katabira"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parser.Parse(normalizeLegacyRunFlags(tt.args)); err != nil {
				t.Fatal(err)
			}
			tt.check(t, commands)
		})
	}
}

func TestKongInitCommand(t *testing.T) {
	project := filepath.Join(t.TempDir(), "example")
	if err := runCLI(context.Background(), []string{"init", project}, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{"katabira.yml", "nodes/sample/gemini/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(project, relative)); err != nil {
			t.Fatal(err)
		}
	}
	if err := runCLI(context.Background(), []string{"init", project, "extra"}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("expected extra argument to be rejected")
	}
}

func TestCLIAcceptsGoRunSeparator(t *testing.T) {
	project := filepath.Join(t.TempDir(), "example")
	if err := initProject(project, strings.NewReader("\n\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runCLI(context.Background(), []string{"--", "graph", "criteria", "--project", project, "--depth", "0"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "criteria (focus)") {
		t.Fatalf("graph output = %q", output.String())
	}
}

func TestContextReaderReturnsWhenCanceled(t *testing.T) {
	t.Parallel()
	pr, pw := io.Pipe()
	defer func() {
		if err := pw.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(contextReader{ctx: ctx, r: pr})
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read did not return after cancellation")
	}
}

func TestCLIPrintsVersion(t *testing.T) {
	type exited struct{ code int }
	saved := exitCLI
	t.Cleanup(func() { exitCLI = saved })
	exitCLI = func(code int) { panic(exited{code}) }
	var out strings.Builder
	func() {
		var runErr error
		defer func() {
			if recovered := recover(); recovered != (exited{0}) {
				t.Fatalf("exit = %v (runCLI returned %v), want exit 0 after printing the version", recovered, runErr)
			}
		}()
		runErr = runCLI(t.Context(), []string{"--version"}, strings.NewReader(""), &out)
	}()
	if got := strings.TrimSpace(out.String()); got != "katabira "+version {
		t.Fatalf("--version printed %q, want %q", got, "katabira "+version)
	}
}
