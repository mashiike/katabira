package katabira

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

const (
	readLimitBytes     = 256 << 10
	grepLimitLines     = 200
	globLimitEntries   = 500
	grepFileLimit      = 4 << 20
	grepMatchLineBytes = 2000
	bashOutputLimit    = 64 << 10
	bashTimeout        = 120 * time.Second
	fallbackBashPath   = "/usr/bin:/bin:/usr/sbin:/sbin"
)

var defaultBashEnvs = []string{"PATH", "HOME", "USER", "LANG", "TMPDIR"}

type readArgs struct {
	Path string `json:"path"`
}

type readResponse struct {
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

type expandableArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
}

type globResponse struct {
	Paths     []string `json:"paths"`
	Truncated bool     `json:"truncated,omitempty"`
}

type grepArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
	Glob    string `json:"glob,omitempty"`
}

type grepResponse struct {
	Matches   []string `json:"matches"`
	Truncated bool     `json:"truncated,omitempty"`
}

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type writeResponse struct {
	Path string `json:"path"`
}

type bashArgs struct {
	Command string `json:"command"`
}

type bashResponse struct {
	Output    string `json:"output"`
	ExitCode  int    `json:"exit_code"`
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timed_out,omitempty"`
}

func builtinTools(policy *toolPolicy, bashEnv []string) ([]tool.Tool, error) {
	var tools []tool.Tool
	add := func(t tool.Tool, err error) error {
		if err != nil {
			return err
		}
		tools = append(tools, t)
		return nil
	}
	if policy.hasTool("Read") {
		if err := add(functiontool.New(functiontool.Config{
			Name:        "Read",
			Description: "Read a text file. Relative paths are resolved from the project directory. Returns at most 256 KiB.",
		}, func(_ agent.Context, args readArgs) (readResponse, error) {
			return policy.read(args)
		})); err != nil {
			return nil, err
		}
	}
	if policy.hasTool("Glob") {
		if err := add(functiontool.New(functiontool.Config{
			Name:        "Glob",
			Description: "List files whose path relative to path (default: the project directory) matches a glob pattern such as **/*.md.",
		}, func(_ agent.Context, args expandableArgs) (globResponse, error) {
			return policy.glob(args)
		})); err != nil {
			return nil, err
		}
	}
	if policy.hasTool("Grep") {
		if err := add(functiontool.New(functiontool.Config{
			Name:        "Grep",
			Description: "Search files under path (default: the project directory) for a Go regular expression. Optional glob filters file paths. Returns path:line:text.",
		}, func(_ agent.Context, args grepArgs) (grepResponse, error) {
			return policy.grep(args)
		})); err != nil {
			return nil, err
		}
	}
	if policy.hasTool("Write", "Edit") {
		if err := add(functiontool.New(functiontool.Config{
			Name:        "Write",
			Description: "Write the full content to a file, creating parent directories and replacing any existing file. Relative paths are resolved from the project directory.",
		}, func(_ agent.Context, args writeArgs) (writeResponse, error) {
			return policy.write(args)
		})); err != nil {
			return nil, err
		}
	}
	if policy.hasTool("Bash") {
		if err := add(functiontool.New(functiontool.Config{
			Name:        "Bash",
			Description: "Run a shell command with /bin/sh in the project directory. Only plain commands joined by &&, ||, ;, and | are accepted.",
		}, func(ctx agent.Context, args bashArgs) (bashResponse, error) {
			return policy.bash(ctx, args, bashEnv)
		})); err != nil {
			return nil, err
		}
	}
	return tools, nil
}

func (p *toolPolicy) read(args readArgs) (readResponse, error) {
	resolved, err := p.checkRead(args.Path)
	if err != nil {
		return readResponse{}, err
	}
	f, err := openRegularFile(resolved)
	if err != nil {
		return readResponse{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, readLimitBytes+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return readResponse{}, err
	}
	if len(data) > readLimitBytes {
		return readResponse{Content: string(data[:readLimitBytes]), Truncated: true}, nil
	}
	return readResponse{Content: string(data)}, nil
}

func (p *toolPolicy) walkReadable(root string, visit func(resolved, display string) (bool, error)) error {
	if root == "" {
		root = "."
	}
	base, err := p.checkRead(root)
	if err != nil {
		return err
	}
	return filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path != base && isSkippableFSError(walkErr) {
				return nil
			}
			return walkErr
		}
		if _, err := p.checkRead(path); err != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		more, err := visit(path, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		if !more {
			return filepath.SkipAll
		}
		return nil
	})
}

func (p *toolPolicy) glob(args expandableArgs) (globResponse, error) {
	pattern, err := parsePathPattern("/"+strings.TrimPrefix(args.Pattern, "/"), false)
	if err != nil {
		return globResponse{}, err
	}
	resp := globResponse{Paths: []string{}}
	err = p.walkReadable(args.Path, func(resolved, rel string) (bool, error) {
		if !matchSegments(pattern.segments, strings.Split(rel, "/")) {
			return true, nil
		}
		if len(resp.Paths) == globLimitEntries {
			resp.Truncated = true
			return false, nil
		}
		resp.Paths = append(resp.Paths, p.displayPath(resolved))
		return true, nil
	})
	sort.Strings(resp.Paths)
	return resp, err
}

func (p *toolPolicy) grep(args grepArgs) (grepResponse, error) {
	re, err := regexp.Compile(args.Pattern)
	if err != nil {
		return grepResponse{}, err
	}
	var filter *pathPattern
	if args.Glob != "" {
		if filter, err = parsePathPattern(args.Glob, false); err != nil {
			return grepResponse{}, err
		}
	}
	resp := grepResponse{Matches: []string{}}
	err = p.walkReadable(args.Path, func(resolved, rel string) (bool, error) {
		if filter != nil && !filter.matches(strings.Split(rel, "/"), false) {
			return true, nil
		}
		return p.grepFile(re, resolved, &resp)
	})
	return resp, err
}

// openRegularFile opens path for reading only if it is a regular file. It
// opens without blocking and checks the opened file, so a FIFO or device
// cannot stall the caller and cannot be swapped in after the check.
func openRegularFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: path, Err: errNotRegularFile}
	}
	if err != nil {
		if closeErr := f.Close(); closeErr != nil {
			return nil, errors.Join(err, closeErr)
		}
		return nil, err
	}
	return f, nil
}

var errNotRegularFile = errors.New("not a regular file")

func (p *toolPolicy) grepFile(re *regexp.Regexp, path string, resp *grepResponse) (bool, error) {
	f, err := openRegularFile(path)
	if err != nil {
		if isSkippableFSError(err) || errors.Is(err, errNotRegularFile) {
			return true, nil
		}
		return false, err
	}
	var data []byte
	info, err := f.Stat()
	if err == nil && info.Size() <= grepFileLimit {
		data, err = io.ReadAll(io.LimitReader(f, grepFileLimit+1))
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if isSkippableFSError(err) {
			return true, nil
		}
		return false, err
	}
	if len(data) > grepFileLimit {
		return true, nil
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return true, nil
	}
	display := p.displayPath(path)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64<<10), grepFileLimit)
	for line := 1; scanner.Scan(); line++ {
		if !re.Match(scanner.Bytes()) {
			continue
		}
		if len(resp.Matches) == grepLimitLines {
			resp.Truncated = true
			return false, nil
		}
		text := scanner.Text()
		if len(text) > grepMatchLineBytes {
			text = strings.ToValidUTF8(text[:grepMatchLineBytes], "") + "..."
		}
		resp.Matches = append(resp.Matches, fmt.Sprintf("%s:%d:%s", display, line, text))
	}
	return true, scanner.Err()
}

func isSkippableFSError(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)
}

func (p *toolPolicy) write(args writeArgs) (writeResponse, error) {
	resolved, err := p.checkWrite(args.Path)
	if err != nil {
		return writeResponse{}, err
	}
	if info, err := os.Stat(resolved); err == nil && info.IsDir() {
		return writeResponse{}, fmt.Errorf("%s is a directory", args.Path)
	}
	dir := filepath.Dir(resolved)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return writeResponse{}, err
	}
	if err := writeFileAtomic(resolved, args.Content); err != nil {
		return writeResponse{}, err
	}
	return writeResponse{Path: p.displayPath(resolved)}, nil
}

func writeFileAtomic(path, content string) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".katabira-write-*")
	if err != nil {
		return err
	}
	_, err = temp.WriteString(content)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(temp.Name(), 0644)
	}
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		if removeErr := os.Remove(temp.Name()); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			return errors.Join(err, removeErr)
		}
		return err
	}
	return nil
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	room := b.limit - b.buf.Len()
	if room < len(data) {
		b.truncated = true
		if room > 0 {
			b.buf.Write(data[:room])
		}
		return len(data), nil
	}
	b.buf.Write(data)
	return len(data), nil
}

func (p *toolPolicy) bash(ctx context.Context, args bashArgs, env []string) (bashResponse, error) {
	if err := p.checkBash(args.Command); err != nil {
		return bashResponse{}, err
	}
	return runBashCommand(ctx, p.projectLexical, args.Command, env, bashTimeout)
}

func runBashCommand(ctx context.Context, dir, command string, env []string, timeout time.Duration) (bashResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out := &limitedBuffer{limit: bashOutputLimit}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	resp := bashResponse{Output: out.buf.String(), Truncated: out.truncated}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		resp.TimedOut, resp.ExitCode = true, -1
		return resp, nil
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		resp.ExitCode = exitErr.ExitCode()
	default:
		return bashResponse{}, err
	}
	return resp, nil
}

func bashProcessEnv(names []string, environ []string) []string {
	values := map[string]string{}
	var order []string
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, seen := values[name]; !seen {
			order = append(order, name)
		}
		values[name] = value
	}
	wanted := map[string]bool{}
	for _, list := range [][]string{defaultBashEnvs, names} {
		for _, name := range list {
			wanted[name] = true
		}
	}
	for _, name := range order {
		if strings.HasPrefix(name, "LC_") {
			wanted[name] = true
		}
	}
	var env []string
	for _, name := range order {
		if !wanted[name] || name == "PATH" {
			continue
		}
		env = append(env, name+"="+values[name])
	}
	path, ok := values["PATH"]
	if !ok {
		path = fallbackBashPath
	}
	env = append(env, "PATH="+sanitizePath(path))
	sort.Strings(env)
	return env
}

func sanitizePath(path string) string {
	var kept []string
	for _, entry := range strings.Split(path, ":") {
		if entry == "" || !filepath.IsAbs(entry) {
			continue
		}
		kept = append(kept, entry)
	}
	if len(kept) == 0 {
		return fallbackBashPath
	}
	return strings.Join(kept, ":")
}

func protectedDigest(project, runDir string, completed []string, profilePath string) (map[string]string, error) {
	digest := map[string]string{}
	add := func(path string) error {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(project, path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			digest[rel] = "symlink:" + target
			return nil
		}
		if info.IsDir() {
			digest[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		digest[rel] = info.Mode().Perm().String() + ":" + hex.EncodeToString(sum[:])
		return nil
	}
	for _, name := range []string{"katabira.yml", "katabira.yaml", ".mcp.json", "profiles.yml", "profiles.yaml"} {
		if err := add(filepath.Join(project, name)); err != nil {
			return nil, err
		}
	}
	if profilePath != "" && filepath.Clean(profilePath) != filepath.Join(project, "profiles.yml") {
		if err := add(profilePath); err != nil {
			return nil, err
		}
	}
	if profilePath != "" {
		resolved, err := filepath.EvalSymlinks(profilePath)
		if err != nil {
			return nil, err
		}
		if resolved != filepath.Clean(profilePath) {
			if err := add(resolved); err != nil {
				return nil, err
			}
		}
	}
	err := filepath.WalkDir(filepath.Join(project, "nodes"), func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return add(path)
	})
	if err != nil {
		return nil, err
	}
	for _, id := range completed {
		if err := add(filepath.Join(runDir, "nodes", id, "result.json")); err != nil {
			return nil, err
		}
	}
	return digest, nil
}

func diffDigest(before, after map[string]string) []string {
	var changed []string
	for path, sum := range before {
		if after[path] != sum {
			changed = append(changed, path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}
