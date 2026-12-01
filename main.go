package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := runMain(context.Background(), os.Args[1:]); err != nil {
		slog.Error("katabira failed", "error", err.Error())
		os.Exit(1)
	}
}

func runMain(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: katabira init [directory] | katabira run [-project directory] [-profiles file] [-profile name]")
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
		profiles := flags.String("profiles", "", "profiles YAML file or directory (default: <project>/profiles.yml)")
		profile := flags.String("profile", "", "profile name (default: katabira.yml default_profile or main)")
		resume := flags.String("resume", "", "resume a run ID, reusing successful node results")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected arguments: %v", flags.Args())
		}
		return runProjectWithOptions(ctx, *project, os.Stdin, os.Stdout, *resume, *profiles, *profile)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
