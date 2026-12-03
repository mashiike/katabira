package main

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func parseNodeConfigTree(t *testing.T, source string) *nodeConfigTree {
	t.Helper()
	var tree nodeConfigTree
	if err := yaml.Unmarshal([]byte(source), &tree); err != nil {
		t.Fatal(err)
	}
	return &tree
}

func TestNodeConfigTreeRejects(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{"未知の + キー", "+providr: gemini\n"},
		{"階層の下の未知の + キー", "sample:\n  +temperature: 1\n"},
		{"ディレクトリがマッピングでない", "sample: gemini\n"},
		{"bash-envs が一覧でない", "+bash-envs: GH_TOKEN\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tree nodeConfigTree
			if err := yaml.Unmarshal([]byte(tt.source), &tree); err == nil {
				t.Fatalf("%q was accepted", tt.source)
			}
		})
	}
}

func TestResolveNodeConfigsPrecedence(t *testing.T) {
	tree := parseNodeConfigTree(t, `
+provider: bedrock
+model: root-model
+bash-envs: [ROOT_ENV]
sample:
  +model: sample-model
  +bash-envs: [SAMPLE_ENV]
  gpt:
    +model: gpt-model
  prepare-report:
    +bash-envs: [SHELL_ENV]
`)
	profile := &selectedProfile{Name: "main", Config: executionProfile{
		Default:   profileDefault{Provider: "gemini", Model: "profile-model"},
		Providers: map[string]providerProfile{"gemini": {}, "bedrock": {}, "anthropic": {}},
	}}
	nodes := map[string]*node{
		"criteria": {ID: "criteria", Kind: "skill", ConfigPath: []string{"sample", "criteria"}},
		"gpt":      {ID: "gpt", Kind: "skill", ConfigPath: []string{"sample", "gpt"}},
		"schema":   {ID: "schema", Kind: "skill", ConfigPath: []string{"sample", "schema"}, SchemaConfig: nodeConfig{Model: "schema-model", BashEnvs: []string{"SCHEMA_ENV"}}},
		"front": {ID: "front", Kind: "skill", ConfigPath: []string{"sample", "gpt", "front"}, SchemaConfig: nodeConfig{Model: "schema-model"},
			Meta: skillMeta{Agent: struct {
				Provider string `yaml:"provider"`
				Model    string `yaml:"model"`
			}{Provider: "claude", Model: "front-model"}}},
		"top":            {ID: "top", Kind: "skill", ConfigPath: []string{"top"}},
		"prepare-report": {ID: "prepare-report", Kind: "shell", ConfigPath: []string{"sample", "prepare-report"}},
	}
	nodes["front"].Meta.Metadata.BashEnvs = []string{"FRONT_ENV"}
	if err := resolveNodeConfigs(nodes, tree, profile); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		id   string
		want nodeConfig
	}{
		{"top", nodeConfig{Provider: "bedrock", Model: "root-model", BashEnvs: []string{"ROOT_ENV"}}},
		{"criteria", nodeConfig{Provider: "bedrock", Model: "sample-model", BashEnvs: []string{"ROOT_ENV", "SAMPLE_ENV"}}},
		{"gpt", nodeConfig{Provider: "bedrock", Model: "gpt-model", BashEnvs: []string{"ROOT_ENV", "SAMPLE_ENV"}}},
		{"schema", nodeConfig{Provider: "bedrock", Model: "schema-model", BashEnvs: []string{"ROOT_ENV", "SAMPLE_ENV", "SCHEMA_ENV"}}},
		{"front", nodeConfig{Provider: "claude", Model: "front-model", BashEnvs: []string{"ROOT_ENV", "SAMPLE_ENV", "FRONT_ENV"}}},
		{"prepare-report", nodeConfig{Provider: "bedrock", Model: "sample-model", BashEnvs: []string{"ROOT_ENV", "SAMPLE_ENV", "SHELL_ENV"}}},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			got := nodes[tt.id].Config
			if got.Provider != tt.want.Provider || got.Model != tt.want.Model || !slices.Equal(got.BashEnvs, tt.want.BashEnvs) {
				t.Fatalf("config = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNodeTagsCombineAcrossConfigLayers(t *testing.T) {
	tree := parseNodeConfigTree(t, "+tags: [shared]\nsample:\n  +tags: [sample, shared]\n")
	n := &node{ID: "a", Kind: "shell", ConfigPath: []string{"sample", "a"}, SchemaConfig: nodeConfig{Tags: []string{"schema"}}}
	n.Meta.Metadata.Tags = "skill shared"
	if err := resolveNodeConfigs(map[string]*node{"a": n}, tree, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"shared", "sample", "schema", "skill"}; !slices.Equal(n.Config.Tags, want) {
		t.Fatalf("tags = %v, want %v", n.Config.Tags, want)
	}
}

func TestResolveNodeConfigsProfileDefaultIsWeakest(t *testing.T) {
	profile := &selectedProfile{Name: "local", Config: executionProfile{
		Default:   profileDefault{Provider: "ollama", Model: "qwen3"},
		Providers: map[string]providerProfile{"ollama": {}},
	}}
	tests := []struct {
		name string
		tree string
		want nodeConfig
	}{
		{"指定がなければ profile の既定", "{}", nodeConfig{Provider: "ollama", Model: "qwen3"}},
		{"katabira.yml の model だけが勝つ", "+model: llama3\n", nodeConfig{Provider: "ollama", Model: "llama3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodes := map[string]*node{"a": {ID: "a", Kind: "skill", ConfigPath: []string{"a"}}}
			if err := resolveNodeConfigs(nodes, parseNodeConfigTree(t, tt.tree), profile); err != nil {
				t.Fatal(err)
			}
			if got := nodes["a"].Config; got.Provider != tt.want.Provider || got.Model != tt.want.Model {
				t.Fatalf("config = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResolveNodeConfigsErrors(t *testing.T) {
	withProviders := &selectedProfile{Name: "main", Config: executionProfile{Providers: map[string]providerProfile{"gemini": {}}}}
	tests := []struct {
		name    string
		tree    string
		profile *selectedProfile
		kind    string
		wantErr string
	}{
		{"model がない", "+provider: gemini\n", nil, "skill", "provider and model are required"},
		{"provider がない", "+model: m\n", nil, "skill", "provider and model are required"},
		{"profile にない provider", "+provider: bedrock\n+model: m\n", withProviders, "skill", `provider "bedrock" is not configured`},
		{"shell ノードは provider がなくてよい", "{}", withProviders, "shell", ""},
		{"profile なしなら provider の検査をしない", "+provider: bedrock\n+model: m\n", nil, "skill", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodes := map[string]*node{"a": {ID: "a", Kind: tt.kind, ConfigPath: []string{"a"}}}
			err := resolveNodeConfigs(nodes, parseNodeConfigTree(t, tt.tree), tt.profile)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestResolveNodeConfigsWarnsUnmatchedPaths(t *testing.T) {
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	tree := parseNodeConfigTree(t, "+provider: gemini\n+model: m\nsample:\n  gpt:\n    +model: x\n  typo:\n    +model: y\nother:\n  +model: z\n")
	nodes := map[string]*node{"gpt": {ID: "gpt", Kind: "skill", ConfigPath: []string{"sample", "gpt"}}}
	if err := resolveNodeConfigs(nodes, tree, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"path=sample.typo", "path=other"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs do not contain %q:\n%s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "path=sample.gpt") || strings.Contains(logs.String(), "path=sample ") {
		t.Errorf("matched paths were reported:\n%s", logs.String())
	}
}

func TestDiscoverSetsConfigPath(t *testing.T) {
	project := writeProject(t, map[string]string{
		"nodes/sample/criteria/SKILL.md": "---\nname: criteria\ndescription: d\n---\nbody\n",
		"nodes/sample/prepare.sh":        "echo\n",
		"nodes/top.sh":                   "echo\n",
	})
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{"criteria": {"sample", "criteria"}, "prepare": {"sample", "prepare"}, "top": {"top"}} {
		if !slices.Equal(nodes[id].ConfigPath, want) {
			t.Errorf("%s config path = %v, want %v", id, nodes[id].ConfigPath, want)
		}
	}
}

func TestLoadNodeSchemasReadsConfig(t *testing.T) {
	project := writeProject(t, map[string]string{
		"nodes/a/SKILL.md": "---\nname: a\ndescription: d\n---\nbody\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config:\n      model: m\n      bash-envs: [X]\n",
	})
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadNodeSchemas(project, nodes); err != nil {
		t.Fatal(err)
	}
	if got := nodes["a"].SchemaConfig; got.Model != "m" || !slices.Equal(got.BashEnvs, []string{"X"}) || nodes["a"].Schema != "" {
		t.Fatalf("schema config = %+v, schema = %q", got, nodes["a"].Schema)
	}
	project = writeProject(t, map[string]string{
		"nodes/a/SKILL.md": "---\nname: a\ndescription: d\n---\nbody\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config:\n      +model: m\n",
	})
	if nodes, err = discover(project); err != nil {
		t.Fatal(err)
	}
	if err := loadNodeSchemas(project, nodes); err == nil {
		t.Fatal("schema config accepted a + key")
	}
}
