package katabira

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBashProcessEnv(t *testing.T) {
	t.Parallel()
	environ := []string{
		"PATH=/opt/homebrew/bin:.::relative/bin:/usr/bin",
		"HOME=/home/u",
		"LC_ALL=ja_JP.UTF-8",
		"GH_TOKEN=gh",
		"AWS_SECRET_ACCESS_KEY=aws",
		"FOO_TOKEN=foo",
		"NODE_ONLY=n",
	}
	got := bashProcessEnv([]string{"GH_TOKEN", "UNSET_VAR", "NODE_ONLY"}, environ)
	want := []string{
		"GH_TOKEN=gh",
		"HOME=/home/u",
		"LC_ALL=ja_JP.UTF-8",
		"NODE_ONLY=n",
		"PATH=/opt/homebrew/bin:/usr/bin",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := bashProcessEnv(nil, []string{"HOME=/h"}); !slices.Contains(got, "PATH="+fallbackBashPath) {
		t.Fatalf("missing PATH fallback: %q", got)
	}
}

func TestRunBashCommandUsesOnlyGivenEnvironment(t *testing.T) {
	t.Setenv("FOO_TOKEN", "should-not-leak")
	env := bashProcessEnv(nil, os.Environ())
	resp, err := runBashCommand(t.Context(), t.TempDir(), "env", env, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resp.Output, "FOO_TOKEN") {
		t.Fatalf("secret leaked:\n%s", resp.Output)
	}
	for _, line := range strings.Split(resp.Output, "\n") {
		if strings.HasPrefix(line, "PATH=") && slices.Contains(strings.Split(strings.TrimPrefix(line, "PATH="), ":"), ".") {
			t.Fatalf("PATH contains the current directory: %s", line)
		}
	}
}

func TestRunBashCommandExitCodeTimeoutAndTruncation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := []string{"PATH=" + fallbackBashPath}
	resp, err := runBashCommand(t.Context(), dir, "echo out; echo err >&2; exit 3", env, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ExitCode != 3 || !strings.Contains(resp.Output, "out") || !strings.Contains(resp.Output, "err") {
		t.Fatalf("resp = %+v", resp)
	}
	start := time.Now()
	resp, err = runBashCommand(t.Context(), dir, "sh -c 'echo $$ > child.pid; exec sleep 30' | cat", env, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.TimedOut || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout not enforced: %+v after %v", resp, time.Since(start))
	}
	data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("child process %d survived the timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	resp, err = runBashCommand(t.Context(), dir, "yes katabira | head -c 200000", env, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Truncated || len(resp.Output) != bashOutputLimit {
		t.Fatalf("truncated=%v len=%d", resp.Truncated, len(resp.Output))
	}
}

func TestFileToolsHideDeniedPaths(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Glob Grep Edit", []string{"Read(.env*)"})
	mustWrite(t, filepath.Join(f.project, "docs", "a.md"), "hello katabira\n")
	mustWrite(t, filepath.Join(f.project, "docs", "sub", "b.md"), "katabira again\n")
	mustWrite(t, filepath.Join(f.project, ".env"), "TOKEN=katabira\n")
	mustWrite(t, filepath.Join(f.project, ".katabira", "runs", "r", "result.json"), "katabira\n")
	mustWrite(t, filepath.Join(f.project, "nodes", "n.sh"), "echo katabira\n")

	globbed, err := f.policy.glob(expandableArgs{Pattern: "**"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"docs/a.md", "docs/sub/b.md", "nodes/n.sh"}; !slices.Equal(globbed.Paths, want) {
		t.Fatalf("glob = %v, want %v", globbed.Paths, want)
	}
	globbed, err = f.policy.glob(expandableArgs{Pattern: "*.md", Path: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"docs/a.md"}; !slices.Equal(globbed.Paths, want) {
		t.Fatalf("glob in docs = %v, want %v", globbed.Paths, want)
	}

	grepped, err := f.policy.grep(grepArgs{Pattern: "katabira"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/a.md:1:hello katabira", "docs/sub/b.md:1:katabira again", "nodes/n.sh:1:echo katabira"}
	if !slices.Equal(grepped.Matches, want) {
		t.Fatalf("grep = %v, want %v", grepped.Matches, want)
	}
	grepped, err = f.policy.grep(grepArgs{Pattern: "katabira", Glob: "*.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(grepped.Matches) != 2 {
		t.Fatalf("grep with glob = %v", grepped.Matches)
	}

	if _, err := f.policy.read(readArgs{Path: ".env"}); err == nil {
		t.Fatal("denied file was readable")
	}
	got, err := f.policy.read(readArgs{Path: "docs/a.md"})
	if err != nil || got.Content != "hello katabira\n" {
		t.Fatalf("read = %+v, %v", got, err)
	}
	written, err := f.policy.write(writeArgs{Path: "out/new.md", Content: "x"})
	if err != nil || written.Path != "out/new.md" {
		t.Fatalf("write = %+v, %v", written, err)
	}
	if _, err := f.policy.write(writeArgs{Path: "nodes/n.sh", Content: "x"}); err == nil {
		t.Fatal("write to nodes/ succeeded")
	}
}

func TestReadTruncatesLargeFiles(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read", nil)
	mustWrite(t, filepath.Join(f.project, "big.txt"), strings.Repeat("a", readLimitBytes+10))
	got, err := f.policy.read(readArgs{Path: "big.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || len(got.Content) != readLimitBytes {
		t.Fatalf("truncated=%v len=%d", got.Truncated, len(got.Content))
	}
}

func TestBuiltinToolsFollowAllowedTools(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		allowed string
		want    []string
	}{
		{"", nil},
		{"Read", []string{"Read"}},
		{"Read(docs/**) Glob Grep", []string{"Glob", "Grep", "Read"}},
		{"Edit(reports/**)", []string{"Write"}},
		{"Write Bash(git:*)", []string{"Bash", "Write"}},
	} {
		f := newPolicyFixture(t, tt.allowed, nil)
		tools, err := builtinTools(f.policy, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name())
		}
		slices.Sort(names)
		if !slices.Equal(names, tt.want) {
			t.Errorf("%q: tools = %v, want %v", tt.allowed, names, tt.want)
		}
	}
}

func TestProtectedDigestDetectsChanges(t *testing.T) {
	t.Parallel()
	project := writeProject(t, map[string]string{
		"katabira.yml":     "name: x\n",
		"profiles.yml":     "profiles: {}\n",
		"nodes/a.sh":       "echo a\n",
		"nodes/b/SKILL.md": "b\n",
		"reports/r.md":     "free to change\n",
	})
	runDir := filepath.Join(project, ".katabira", "runs", "r")
	mustWrite(t, filepath.Join(runDir, "nodes", "done", "result.json"), "{}")
	before, err := protectedDigest(project, runDir, []string{"done"}, "")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(project, "reports", "r.md"), "changed\n")
	after, err := protectedDigest(project, runDir, []string{"done"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if changed := diffDigest(before, after); len(changed) != 0 {
		t.Fatalf("unprotected change reported: %v", changed)
	}
	mustWrite(t, filepath.Join(project, "nodes", "a.sh"), "echo hacked\n")
	mustWrite(t, filepath.Join(project, "nodes", "new.sh"), "echo new\n")
	mustWrite(t, filepath.Join(project, ".mcp.json"), "{}")
	mustWrite(t, filepath.Join(project, "profiles.yml"), "profiles: {changed: {}}\n")
	mustWrite(t, filepath.Join(runDir, "nodes", "done", "result.json"), `{"forged":true}`)
	if err := os.Remove(filepath.Join(project, "katabira.yml")); err != nil {
		t.Fatal(err)
	}
	after, err = protectedDigest(project, runDir, []string{"done"}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := diffDigest(before, after)
	want := []string{".katabira/runs/r/nodes/done/result.json", ".mcp.json", "katabira.yml", "nodes/a.sh", "nodes/new.sh", "profiles.yml"}
	if !slices.Equal(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
}

func TestProtectedDigestDetectsSelectedExternalProfileChange(t *testing.T) {
	t.Parallel()
	project := writeProject(t, map[string]string{"nodes/a.sh": "echo a\n"})
	profile := filepath.Join(t.TempDir(), "custom.yml")
	mustWrite(t, profile, "profiles: {}\n")
	runDir := filepath.Join(project, ".katabira", "runs", "r")
	before, err := protectedDigest(project, runDir, nil, profile)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, profile, "profiles: {changed: {}}\n")
	after, err := protectedDigest(project, runDir, nil, profile)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(profile)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(project, canonical)
	if err != nil {
		t.Fatal(err)
	}
	if got := diffDigest(before, after); !slices.Contains(got, rel) {
		t.Fatalf("changed = %v", got)
	}
}

func TestProtectedDigestDetectsProfileSymlinkTargetChange(t *testing.T) {
	t.Parallel()
	project := writeProject(t, map[string]string{"nodes/a.sh": "echo a\n"})
	profileTarget := filepath.Join(t.TempDir(), "actual.yml")
	mustWrite(t, profileTarget, "profiles: {}\n")
	profileLink := filepath.Join(project, "profiles.yml")
	mustSymlink(t, profileTarget, profileLink)
	runDir := filepath.Join(project, ".katabira", "runs", "r")
	before, err := protectedDigest(project, runDir, nil, profileLink)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, profileTarget, "profiles: {changed: {}}\n")
	after, err := protectedDigest(project, runDir, nil, profileLink)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(profileTarget)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(project, canonical)
	if err != nil {
		t.Fatal(err)
	}
	if got := diffDigest(before, after); !slices.Contains(got, rel) {
		t.Fatalf("changed = %v", got)
	}
}

func TestReadRejectsNonRegularFilesAndGrepTruncatesLines(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Grep", nil)
	if err := syscall.Mkfifo(filepath.Join(f.project, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(f.project, "long.txt"), "katabira"+strings.Repeat("x", grepMatchLineBytes*2)+"\n")
	if _, err := f.policy.read(readArgs{Path: "pipe"}); !errors.Is(err, errNotRegularFile) {
		t.Fatalf("Read of a FIFO: err = %v", err)
	}
	var direct grepResponse
	if more, err := f.policy.grepFile(regexp.MustCompile("x"), filepath.Join(f.project, "pipe"), &direct); !more || err != nil {
		t.Fatalf("grepFile on a FIFO = %v, %v", more, err)
	}
	got, err := f.policy.grep(grepArgs{Pattern: "katabira"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Matches) != 1 || len(got.Matches[0]) > len("long.txt:1:")+grepMatchLineBytes+len("...") {
		t.Fatalf("matches = %q", got.Matches)
	}
}
