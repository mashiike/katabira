package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/alecthomas/kong"
)

type cli struct {
	Init  initCmd  `cmd:"" help:"Create a project with a sample workflow."`
	Run   runCmd   `cmd:"" help:"Run the workflow with a request from standard input."`
	Graph graphCmd `cmd:"" help:"Draw the workflow dependency graph."`
	Clean cleanCmd `cmd:"" help:"Remove generated run artifacts."`
}

const cliDescription = `Run a project workflow of agent skills and shell nodes.

Examples:
  katabira init my-project
  katabira graph --project my-project
  katabira graph synthesis --project my-project --depth 2
  katabira clean --project my-project --dry-run
  echo 'Compare these LLMs' | katabira run --project my-project
  katabira run --project my-project --profile main < request.txt`

type initCmd struct {
	Directory string `arg:"" optional:"" default:"." help:"Directory to create the project in."`
}

type runCmd struct {
	Project  string `default:"." help:"Project directory."`
	Profiles string `help:"Profiles YAML file or directory (default: <project>/profiles.yml)."`
	Profile  string `help:"Profile name (default: katabira.yml default_profile or main)."`
	Resume   string `help:"Resume a run ID, reusing successful node results."`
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

func (c *initCmd) Help() string {
	return "Create a sample project with katabira.yml, profiles.yml, and nodes/sample/. Run without a directory to use the current directory."
}

func (c *runCmd) Help() string {
	return "Read a request from standard input, execute the project workflow, and save run artifacts under .katabira/runs/. In a terminal, type one line and press Enter. Pipe or redirect a file for multiline requests. Use --resume to continue a previous run."
}

func (c *graphCmd) Help() string {
	return "Draw dependencies from upstream nodes to downstream nodes. With a node ID, include its upstream and downstream neighbors within --depth edges. Depth 0 shows only the selected node."
}

func (c *cleanCmd) Help() string {
	return "Remove generated run artifacts under .katabira/runs/. Project configuration, nodes, reports, and other files are retained. Use --dry-run to inspect the target first."
}

type cliRuntime struct {
	ctx    context.Context
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (c *initCmd) Run(runtime *cliRuntime) error {
	return initProject(c.Directory, runtime.stdin, runtime.stdout)
}

func (c *runCmd) Run(runtime *cliRuntime) error {
	input := runtime.stdin
	if c.Resume == "" {
		var err error
		input, err = terminalRunInput(input, runtime.stderr)
		if err != nil {
			return err
		}
	}
	return runProjectWithOptions(runtime.ctx, c.Project, input, runtime.stdout, c.Resume, c.Profiles, c.Profile)
}

func (c *graphCmd) Run(runtime *cliRuntime) error {
	return drawProjectGraph(c.Project, c.Node, c.Depth, runtime.stdout)
}

func (c *cleanCmd) Run(runtime *cliRuntime) error {
	return cleanProject(c.Project, c.DryRun, runtime.stdout)
}

func terminalRunInput(input io.Reader, prompt io.Writer) (io.Reader, error) {
	file, ok := input.(*os.File)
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

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := runMain(context.Background(), os.Args[1:]); err != nil {
		slog.Error("katabira failed", "error", err.Error())
		os.Exit(1)
	}
}

func runMain(ctx context.Context, args []string) error {
	return runCLI(ctx, args, os.Stdin, os.Stdout)
}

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
		for _, name := range []string{"project", "profiles", "profile", "resume"} {
			if normalized[i] == "-"+name || strings.HasPrefix(normalized[i], "-"+name+"=") {
				normalized[i] = "-" + normalized[i]
				break
			}
		}
	}
	return normalized
}
