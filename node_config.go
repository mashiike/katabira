package main

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// nodeConfig is a node's provider, model, Bash environment variable names,
// tags, and timeout, the longest the node may run (zero for no limit). It is
// written in katabira.yml nodes:, schema files' config:, a profile's default,
// and SKILL.md frontmatter.
type nodeConfig struct {
	Provider string        `yaml:"provider"`
	Model    string        `yaml:"model"`
	BashEnvs []string      `yaml:"bash-envs"`
	Tags     []string      `yaml:"tags"`
	Timeout  time.Duration `yaml:"timeout"`
}

// nodeConfigTree is the nodes: section of katabira.yml. Keys starting with +
// set config at this level; other keys are the next directory or node name
// under nodes/.
type nodeConfigTree struct {
	config   nodeConfig
	children map[string]*nodeConfigTree
	matched  bool
}

var nodeConfigKeys = map[string]string{"+provider": "provider", "+model": "model", "+bash-envs": "bash-envs", "+tags": "tags", "+timeout": "timeout"}

func (t *nodeConfigTree) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: nodes must be a mapping", value.Line)
	}
	t.children = map[string]*nodeConfigTree{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, item := value.Content[i], value.Content[i+1]
		if !strings.HasPrefix(key.Value, "+") {
			child := &nodeConfigTree{}
			if err := item.Decode(child); err != nil {
				return fmt.Errorf("%s: %w", key.Value, err)
			}
			t.children[key.Value] = child
			continue
		}
		field, ok := nodeConfigKeys[key.Value]
		if !ok {
			return fmt.Errorf("line %d: unknown node config %q", key.Line, key.Value)
		}
		var err error
		switch field {
		case "provider":
			err = item.Decode(&t.config.Provider)
		case "model":
			err = item.Decode(&t.config.Model)
		case "bash-envs":
			err = item.Decode(&t.config.BashEnvs)
		case "tags":
			err = item.Decode(&t.config.Tags)
		case "timeout":
			err = item.Decode(&t.config.Timeout)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", key.Value, err)
		}
	}
	return nil
}

// configPath walks the tree along path and returns the config at each level,
// root first. Every level it reaches is marked as matched.
func (t *nodeConfigTree) configPath(path []string) []nodeConfig {
	configs := []nodeConfig{t.config}
	t.matched = true
	current := t
	for _, name := range path {
		next := current.children[name]
		if next == nil {
			break
		}
		next.matched = true
		configs = append(configs, next.config)
		current = next
	}
	return configs
}

// unmatchedPaths lists the configured paths that matched no node.
func (t *nodeConfigTree) unmatchedPaths(prefix string) []string {
	var paths []string
	for _, name := range slices.Sorted(maps.Keys(t.children)) {
		child := t.children[name]
		path := prefix + name
		if !child.matched {
			paths = append(paths, path)
			continue
		}
		paths = append(paths, child.unmatchedPaths(path+".")...)
	}
	return paths
}

// mergeNodeConfigs applies configs from weakest to strongest. Provider, model,
// and timeout take the strongest value that is set; bash-envs and tags are
// combined.
func mergeNodeConfigs(configs ...nodeConfig) nodeConfig {
	var merged nodeConfig
	for _, config := range configs {
		if config.Provider != "" {
			merged.Provider = config.Provider
		}
		if config.Model != "" {
			merged.Model = config.Model
		}
		if config.Timeout != 0 {
			merged.Timeout = config.Timeout
		}
		for _, name := range config.BashEnvs {
			if !slices.Contains(merged.BashEnvs, name) {
				merged.BashEnvs = append(merged.BashEnvs, name)
			}
		}
		for _, tag := range config.Tags {
			if tag != "" && !slices.Contains(merged.Tags, tag) {
				merged.Tags = append(merged.Tags, tag)
			}
		}
	}
	return merged
}

// resolveNodeConfigs sets Config on every node. The order from weakest to
// strongest is the profile default, katabira.yml nodes: from the root down to
// the node, the schema file's config:, and SKILL.md frontmatter. A Skill node
// must end with both a provider and a model, and when a profile is selected
// the provider must be configured in it.
func resolveNodeConfigs(nodes map[string]*node, tree *nodeConfigTree, profile *selectedProfile) error {
	return resolveNodeConfigsFor(nodes, tree, profile, func(*node) bool { return true })
}

func resolveNodeConfigsFor(nodes map[string]*node, tree *nodeConfigTree, profile *selectedProfile, validate func(*node) bool) error {
	if tree == nil {
		tree = &nodeConfigTree{}
	}
	var profileDefault nodeConfig
	if profile != nil {
		profileDefault = nodeConfig{Provider: profile.Config.Default.Provider, Model: profile.Config.Default.Model}
	}
	for _, id := range slices.Sorted(maps.Keys(nodes)) {
		n := nodes[id]
		var metadataTimeout time.Duration
		if value := n.Meta.Metadata["timeout"]; value != "" {
			var err error
			if metadataTimeout, err = time.ParseDuration(value); err != nil {
				return fmt.Errorf("node %s: metadata timeout: %w", id, err)
			}
		}
		configs := []nodeConfig{profileDefault}
		configs = append(configs, tree.configPath(n.ConfigPath)...)
		configs = append(configs, n.SchemaConfig, nodeConfig{
			Provider: n.Meta.Metadata["provider"],
			Model:    n.Meta.Metadata["model"],
			BashEnvs: strings.Fields(n.Meta.Metadata["bash-envs"]),
			Tags:     strings.Fields(n.Meta.Metadata["tags"]),
			Timeout:  metadataTimeout,
		})
		for _, config := range configs {
			if config.Timeout < 0 {
				return fmt.Errorf("node %s: timeout must be positive, got %s", id, config.Timeout)
			}
		}
		n.Config = mergeNodeConfigs(configs...)
		if n.Kind != "skill" || !validate(n) {
			continue
		}
		if n.Config.Provider == "" || n.Config.Model == "" {
			return fmt.Errorf("node %s: provider and model are required (set them in katabira.yml nodes:, a schema file's config:, SKILL.md metadata, or the profile default)", id)
		}
		if profile != nil {
			if _, _, err := profile.configuredProvider(n.Config.Provider); err != nil {
				return fmt.Errorf("node %s: %w", id, err)
			}
		}
	}
	for _, path := range tree.unmatchedPaths("") {
		slog.Warn("katabira.yml nodes: config path matches no node", "path", path)
	}
	return nil
}
