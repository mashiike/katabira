package main

import (
	"context"
	"flag"
	"fmt"
	"os"
)

func main() {
	if err := runMain(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "katabira:", err)
		os.Exit(1)
	}
}

func runMain(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: katabira init [directory] | katabira run [-project directory]")
	}
	switch args[0] {
	case "init":
		if len(args) > 2 {
			return fmt.Errorf("usage: katabira init [directory]")
		}
		path := "."
		if len(args) == 2 {
			path = args[1]
		}
		return initProject(path, os.Stdin, os.Stdout)
	case "run":
		flags := flag.NewFlagSet("run", flag.ContinueOnError)
		project := flags.String("project", ".", "project directory")
		resume := flags.String("resume", "", "resume a run ID, reusing successful node results")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected arguments: %v", flags.Args())
		}
		return runProjectWithResume(ctx, *project, os.Stdin, os.Stdout, *resume)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
