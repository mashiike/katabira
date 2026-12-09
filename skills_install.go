package katabira

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"runtime/debug"

	"github.com/Songmu/skillsmith"
)

//go:embed skills/katabira-project
var bundledProjectSkill embed.FS

func installProjectEditingSkill(project, skillsDir string, output io.Writer) error {
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	if _, err := loadProjectConfig(project); err != nil {
		return err
	}
	if skillsDir == "" {
		skillsDir = ".agents/skills"
	}
	if !filepath.IsLocal(skillsDir) {
		return fmt.Errorf("skills directory must be relative to the project: %q", skillsDir)
	}
	source, err := fs.Sub(bundledProjectSkill, "skills")
	if err != nil {
		return err
	}
	buildVersion := "v0.0.0"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		buildVersion = info.Main.Version
	}
	dest := filepath.Join(project, skillsDir)
	result, err := skillsmith.CopySkills(source, dest, skillsmith.CopyOptions{
		Mode:    skillsmith.ModeInstall,
		Name:    "katabira",
		Version: buildVersion,
	})
	if err != nil {
		return err
	}
	for _, action := range result.Actions {
		if _, err := fmt.Fprintf(output, "%s %s: %s\n", action.Action, action.Dir, filepath.Join(dest, action.Dir)); err != nil {
			return err
		}
		if action.Action == "warned" {
			return fmt.Errorf("%s", action.Message)
		}
	}
	return nil
}
