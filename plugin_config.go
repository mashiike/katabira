package katabira

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const defaultPluginInstallPath = ".katabira/plugins"

// pluginsConfig is the plugins section of katabira.yml: where deps installs
// plugins and which plugins the project declares.
type pluginsConfig struct {
	InstallPath string              `yaml:"install-path"`
	Packages    []pluginDeclaration `yaml:"packages"`
}

// installPath returns install-path, or its default when katabira.yml does
// not set it.
func (c pluginsConfig) installPath() string {
	if c.InstallPath == "" {
		return defaultPluginInstallPath
	}
	return c.InstallPath
}

// pluginDeclaration declares one plugin: a release of a GitHub repository that
// deps downloads, or an executable in a project directory built by the
// developer (local).
type pluginDeclaration struct {
	Name    string `yaml:"name"`
	Source  string `yaml:"source"`
	Version string `yaml:"version"`
	Local   string `yaml:"local"`
}

var (
	pluginNamePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	pluginSourcePattern  = regexp.MustCompile(`^github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)$`)
	pluginVersionPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
)

func (p pluginDeclaration) isLocal() bool {
	return p.Local != ""
}

// executableName is the file name a plugin's executable must have, both in a
// release archive and in a local plugin directory.
func (p pluginDeclaration) executableName() string {
	return "katabira-plugin-" + p.Name
}

func (c pluginsConfig) validate() error {
	if err := validateProjectSubdirectory(c.installPath()); err != nil {
		return fmt.Errorf("plugins.install-path: %w", err)
	}
	seen := map[string]bool{}
	for i, p := range c.Packages {
		if err := p.validate(); err != nil {
			return fmt.Errorf("plugins.packages[%d]: %w", i, err)
		}
		if seen[p.Name] {
			return fmt.Errorf("plugins.packages[%d]: duplicate plugin name %q", i, p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

func (p pluginDeclaration) validate() error {
	if !pluginNamePattern.MatchString(p.Name) {
		return fmt.Errorf("name %q must start with a lowercase letter and contain only lowercase letters, digits, and hyphens", p.Name)
	}
	if _, ok := lookupRegistration(p.Name); ok {
		return fmt.Errorf("name %q is a built-in provider", p.Name)
	}
	if p.isLocal() {
		if p.Source != "" || p.Version != "" {
			return fmt.Errorf("plugin %q sets local together with source or version", p.Name)
		}
		if err := validateProjectSubdirectory(p.Local); err != nil {
			return fmt.Errorf("plugin %q local: %w", p.Name, err)
		}
		return nil
	}
	if !pluginSourcePattern.MatchString(p.Source) {
		return fmt.Errorf("plugin %q source %q must be github.com/<owner>/<repository>", p.Name, p.Source)
	}
	if !pluginVersionPattern.MatchString(p.Version) || p.Version == "." || p.Version == ".." {
		return fmt.Errorf("plugin %q version %q must be a release tag", p.Name, p.Version)
	}
	return nil
}

// validateProjectSubdirectory accepts a relative path to a directory strictly
// inside the project, so that a deny rule built for it never covers the whole
// project or anything outside it.
func validateProjectSubdirectory(p string) error {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return fmt.Errorf("%q must be relative to the project", p)
	}
	cleaned := path.Clean(filepath.ToSlash(p))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("%q must be a directory inside the project", p)
	}
	return nil
}

// executableDenyRules keeps Skill nodes from replacing the executables
// katabira starts as plugins: install-path is denied for Read, which also
// denies Edit, and every local plugin directory for Edit.
func (c pluginsConfig) executableDenyRules(project string) ([]permissionRule, error) {
	install, err := directoryDenyRule("Read", filepath.Join(project, filepath.FromSlash(c.installPath())))
	if err != nil {
		return nil, err
	}
	rules := []permissionRule{install}
	for _, p := range c.Packages {
		if !p.isLocal() {
			continue
		}
		rule, err := directoryDenyRule("Edit", filepath.Join(project, filepath.FromSlash(p.Local)))
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func (c pluginsConfig) lookup(name string) (pluginDeclaration, bool) {
	name = strings.ToLower(name)
	for _, p := range c.Packages {
		if p.Name == name {
			return p, true
		}
	}
	return pluginDeclaration{}, false
}

// declarationHash identifies the declared plugins. It covers what decides
// which executable runs (name, source, version, local) and not install-path,
// so moving the install directory does not invalidate the lock.
func (c pluginsConfig) declarationHash() (string, error) {
	declarations := slices.Clone(c.Packages)
	slices.SortFunc(declarations, func(a, b pluginDeclaration) int { return strings.Compare(a.Name, b.Name) })
	type entry struct {
		Name    string `json:"name"`
		Source  string `json:"source,omitempty"`
		Version string `json:"version,omitempty"`
		Local   string `json:"local,omitempty"`
	}
	entries := make([]entry, 0, len(declarations))
	for _, p := range declarations {
		local := ""
		if p.isLocal() {
			local = path.Clean(filepath.ToSlash(p.Local))
		}
		entries = append(entries, entry{Name: p.Name, Source: p.Source, Version: p.Version, Local: local})
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
