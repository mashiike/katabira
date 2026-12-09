// Package katabira runs a workflow written as a DAG of Skill and shell nodes.
// The katabira command in cmd/katabira calls Run.
package katabira

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/alecthomas/kong"
	"github.com/hashicorp/go-plugin"
)

type cli struct {
	Version  kong.VersionFlag `help:"Print the version and quit."`
	Init     initCmd          `cmd:"" help:"Create a project with a sample workflow."`
	Run      runCmd           `cmd:"" help:"Run the workflow with a request from standard input."`
	Serve    serveCmd         `cmd:"" help:"Serve the webhook endpoints in katabira.yml."`
	Graph    graphCmd         `cmd:"" help:"Draw the workflow dependency graph."`
	Validate validateCmd      `cmd:"" help:"Check the project as run and serve do before they start, without running nodes."`
	Clean    cleanCmd         `cmd:"" help:"Remove generated run artifacts."`
	Deps     depsCmd          `cmd:"" help:"Download the plugins declared in katabira.yml and update katabira.lock."`
	Skills   skillsCmd        `cmd:"" help:"Install skills for editing a katabira project with a coding agent."`
}

const cliDescription = `Run a project workflow of agent skills and shell nodes.

Examples:
  katabira init my-project
  katabira skills install --project my-project
  katabira graph --project my-project
  katabira graph synthesis --project my-project --depth 2
  katabira validate --project my-project
  katabira clean --project my-project --dry-run
  echo 'Compare these LLMs' | katabira run --project my-project
  echo 'Compare Gemini and Claude' | katabira run --project my-project --tag gemini-claude
  katabira serve --project my-project
  katabira run --project my-project --profile main < request.txt`

type initCmd struct {
	Directory string `arg:"" optional:"" default:"." help:"Directory to create the project in."`
}

type runCmd struct {
	Project  string `default:"." help:"Project directory."`
	Profiles string `help:"Profiles YAML file or directory (default: <project>/profiles.yml)."`
	Profile  string `help:"Profile name (default: katabira.yml profile or main)."`
	Resume   string `help:"Resume a run ID, reusing successful node results."`
	Tag      string `help:"Run only nodes carrying this tag."`
	Input    string `help:"Format of the request: text (default) or json, which makes input() return the JSON value." placeholder:"text|json"`
}

type serveCmd struct {
	Project  string `default:"." help:"Project directory."`
	Profiles string `help:"Profiles YAML file or directory."`
	Profile  string `help:"Profile name."`
	Listen   string `default:"127.0.0.1:8080" help:"Local HTTP listen address."`
}

type graphCmd struct {
	Node    string `arg:"" optional:"" help:"Node ID to center the graph on; omit to show all nodes."`
	Project string `default:"." help:"Project directory."`
	Depth   int    `default:"2" help:"Maximum dependency edges from the selected node."`
}

type cleanCmd struct {
	Project string `default:"." help:"Project directory."`
	DryRun  bool   `help:"Show what would be removed without deleting it."`
}

type depsCmd struct {
	Project  string   `default:"." help:"Project directory."`
	Platform []string `help:"Platform to install, such as linux/arm64 (repeatable; default: this machine)."`
	Update   []string `help:"Plugin to resolve again even if katabira.lock has it (repeatable)."`
}

type skillsCmd struct {
	Install skillInstallCmd `cmd:"" help:"Install the bundled katabira project editing skill."`
}

type skillInstallCmd struct {
	Project   string `default:"." help:"Katabira project directory."`
	SkillsDir string `help:"Project-relative skills directory (default: .agents/skills; for Claude Code: .claude/skills)."`
}

func (c *skillInstallCmd) Run(runtime *cliRuntime) error {
	return installProjectEditingSkill(c.Project, c.SkillsDir, runtime.stdout)
}

func (c *depsCmd) Help() string {
	return "Resolve the plugins in katabira.yml into katabira.lock and install their executables under plugins.install-path. Plugins already in katabira.lock are downloaded exactly as locked; use --update to accept a new release of the same version. Use --platform to install executables for another platform, such as linux/arm64 for AWS Lambda. A private repository needs GH_TOKEN, GITHUB_TOKEN, or gh auth login."
}

func (c *depsCmd) Run(runtime *cliRuntime) error {
	return resolveAndInstallPlugins(runtime.ctx, c.Project, newDepsOptions(c.Platform, c.Update), runtime.stdout)
}

func (c *initCmd) Help() string {
	return "Create a sample project with katabira.yml, profiles.yml, and nodes/sample/. Run without a directory to use the current directory."
}

func (c *runCmd) Help() string {
	return "Read a request from standard input, execute the selected nodes, and save run artifacts under .katabira/runs/. Omit --tag to run all nodes. In a terminal, type one line and press Enter. Pipe or redirect a file for multiline requests. Use --input json to pass a JSON request that input() returns as a JSON value. Use --resume to continue a previous run."
}

func (c *serveCmd) Help() string {
	return "Serve the webhook endpoints in katabira.yml. Endpoint DAGs are validated at startup. A valid request to an async endpoint (the default) gets 202 Accepted and runs in the background; a sync endpoint answers when its run ends."
}

func (c *graphCmd) Help() string {
	return "Draw dependencies from upstream nodes to downstream nodes. With a node ID, include its upstream and downstream neighbors within --depth edges. Depth 0 shows only the selected node."
}

func (c *cleanCmd) Help() string {
	return "Remove generated run artifacts under .katabira/runs/, or the run directories under KATABIRA_RUNS_DIR when it is set. Project configuration, nodes, reports, and other files are retained. Use --dry-run to inspect the target first."
}

type cliRuntime struct {
	ctx    context.Context
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (c *initCmd) Run(runtime *cliRuntime) error {
	return initProject(c.Directory, contextReader{ctx: runtime.ctx, r: runtime.stdin}, runtime.stdout)
}

func (c *runCmd) Run(runtime *cliRuntime) error {
	var input io.Reader = contextReader{ctx: runtime.ctx, r: runtime.stdin}
	if c.Resume == "" {
		var err error
		input, err = terminalRunInput(runtime.stdin, input, runtime.stderr)
		if err != nil {
			return err
		}
	}
	return runProjectWithTag(runtime.ctx, c.Project, input, runtime.stdout, c.Resume, c.Profiles, c.Profile, c.Tag, c.Input)
}

func (c *serveCmd) Run(runtime *cliRuntime) error {
	return serveProject(runtime.ctx, c.Project, c.Profiles, c.Profile, c.Listen)
}

func (c *graphCmd) Run(runtime *cliRuntime) error {
	return drawProjectGraph(c.Project, c.Node, c.Depth, runtime.stdout)
}

func (c *cleanCmd) Run(runtime *cliRuntime) error {
	return cleanProject(c.Project, c.DryRun, runtime.stdout)
}

type validateCmd struct {
	Project  string `default:"." help:"Project directory."`
	Profiles string `help:"Profiles YAML file or directory (default: <project>/profiles.yml)."`
	Profile  string `help:"Profile name (default: katabira.yml profile or main)."`
}

func (c *validateCmd) Help() string {
	return "Prepare every node and every endpoint as run and serve do before they start: templates, dependencies, schemas, node config, permissions, providers, plugins, endpoint auth, and response bodies. No node runs. Providers and endpoint auth are built, so it needs the same credentials and environment variables as run and serve."
}

func (c *validateCmd) Run(runtime *cliRuntime) error {
	return validateProject(runtime.ctx, c.Project, c.Profiles, c.Profile, runtime.stdout)
}

// contextReader reads from r until ctx is done. A Read that is waiting when
// ctx is done returns ctx.Err() at once; the underlying read keeps running in
// the background and its data is dropped, so use it only for input that is
// abandoned on cancellation, such as a request typed at the terminal.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	type readResult struct {
		n   int
		err error
	}
	buf := make([]byte, len(p))
	done := make(chan readResult, 1)
	go func() {
		n, err := c.r.Read(buf)
		done <- readResult{n, err}
	}()
	select {
	case res := <-done:
		return copy(p, buf[:res.n]), res.err
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	}
}

// terminalRunInput prompts for one line on input when terminal is a terminal,
// and returns input unchanged otherwise.
func terminalRunInput(terminal, input io.Reader, prompt io.Writer) (io.Reader, error) {
	file, ok := terminal.(*os.File)
	if !ok {
		return input, nil
	}
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return input, nil
	}
	if _, err := fmt.Fprint(prompt, "Request> "); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	return strings.NewReader(line), nil
}

// Run runs the katabira command line. args are the command-line arguments
// without the program name. Run reads requests from standard input, writes
// results to standard output, and logs JSON to standard error. Canceling ctx
// cancels the command the way SIGINT does. Run stops the plugin processes it
// started before returning, and returns the process exit code: 0 on success
// and 1 on failure. --version and --help end the process after printing.
func Run(ctx context.Context, args []string) int {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	err := runCLI(ctx, args, os.Stdin, os.Stdout)
	plugin.CleanupClients()
	if err != nil {
		slog.Error("katabira failed", "error", err.Error())
		return 1
	}
	return 0
}

// exitCLI ends the process after --version or --help has printed.
var exitCLI = os.Exit

func runCLI(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	var commands cli
	parser, err := kong.New(&commands,
		kong.Name("katabira"),
		kong.Description(cliDescription),
		kong.ConfigureHelp(kong.HelpOptions{NoAppDescFormat: true}),
		kong.Writers(stdout, os.Stderr),
		kong.Vars{"version": "katabira " + version},
		kong.Exit(exitCLI),
	)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		help, err := kong.Trace(parser, nil)
		if err != nil {
			return err
		}
		return help.PrintUsage(false)
	}
	parsed, err := parser.Parse(normalizeLegacyRunFlags(args))
	if err != nil {
		return err
	}
	return parsed.Run(&cliRuntime{ctx: ctx, stdin: stdin, stdout: stdout, stderr: os.Stderr})
}

func normalizeLegacyRunFlags(args []string) []string {
	if len(args) == 0 || args[0] != "run" {
		return args
	}
	normalized := append([]string(nil), args...)
	for i := 1; i < len(normalized); i++ {
		for _, name := range []string{"project", "profiles", "profile", "resume", "tag"} {
			if normalized[i] == "-"+name || strings.HasPrefix(normalized[i], "-"+name+"=") {
				normalized[i] = "-" + normalized[i]
				break
			}
		}
	}
	return normalized
}
