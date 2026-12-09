package katabira

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

func cleanProject(project string, dryRun bool, output io.Writer) error {
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	if runs := runArtifactsDirectory(project); runs != filepath.Join(project, ".katabira", "runs") {
		return cleanRunArtifacts(runs, dryRun, output)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer func() {
		if err := root.Close(); err != nil {
			slog.Warn("close project directory", "error", err)
		}
	}()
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

// cleanRunArtifacts removes the runs in a run records directory chosen by
// KATABIRA_RUNS_DIR or Lambda. That directory may hold other files, so it
// removes only subdirectories that isRunDirectory recognizes.
func cleanRunArtifacts(dir string, dryRun bool, output io.Writer) (err error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		_, err = fmt.Fprintln(output, "No run artifacts to clean.")
		return err
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to clean %s: expected a directory, not a file or symlink", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); err == nil {
			err = closeErr
		}
	}()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		isRun, err := isRunDirectory(root, entry.Name())
		if err != nil {
			return err
		}
		if !isRun {
			continue
		}
		target := filepath.Join(dir, entry.Name())
		removed++
		if dryRun {
			if _, err := fmt.Fprintf(output, "Would remove %s\n", target); err != nil {
				return err
			}
			continue
		}
		if err := root.RemoveAll(entry.Name()); err != nil {
			return fmt.Errorf("remove %s: %w", target, err)
		}
		if _, err := fmt.Fprintf(output, "Removed %s\n", target); err != nil {
			return err
		}
	}
	if removed == 0 {
		_, err = fmt.Fprintln(output, "No run artifacts to clean.")
	}
	return err
}

// isRunDirectory reports whether name in root is a run directory: one that
// holds the selection.json every run writes or the run.json of a webhook run.
func isRunDirectory(root *os.Root, name string) (bool, error) {
	for _, file := range []string{"selection.json", "run.json"} {
		_, err := root.Lstat(filepath.Join(name, file))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}
