package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func cleanProject(project string, dryRun bool, output io.Writer) error {
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{".katabira", filepath.Join(".katabira", "runs")} {
		info, err := root.Lstat(name)
		if os.IsNotExist(err) {
			_, err = fmt.Fprintln(output, "No run artifacts to clean.")
			return err
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to clean %s: expected a directory, not a file or symlink", filepath.Join(project, name))
		}
	}
	target := filepath.Join(project, ".katabira", "runs")
	if dryRun {
		_, err = fmt.Fprintf(output, "Would remove %s\n", target)
		return err
	}
	if err := root.RemoveAll(filepath.Join(".katabira", "runs")); err != nil {
		return fmt.Errorf("remove %s: %w", target, err)
	}
	_, err = fmt.Fprintf(output, "Removed %s\n", target)
	return err
}
