package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

type projectConfig struct {
	Name         string `yaml:"name"`
	DefaultAgent struct {
		Provider string `yaml:"provider"`
		Model    string `yaml:"model"`
	} `yaml:"default_agent"`
}

type skillMeta struct {
	Name         string `yaml:"name"`
	Description  string `yaml:"description"`
	AllowedTools string `yaml:"allowed-tools"`
	Agent        struct {
		Provider string `yaml:"provider"`
		Model    string `yaml:"model"`
	} `yaml:"agent"`
}

type node struct {
	ID          string
	Path        string
	Kind        string
	Source      string
	Deps        []string
	Schema      string
	Meta        skillMeta
	PrepareConf map[string]string
}

type nodeResult struct {
	Status  string          `json:"status"`
	Output  json.RawMessage `json:"output,omitempty"`
	Remarks string          `json:"remarks,omitempty"`
}

func discover(project string) (map[string]*node, error) {
	root := filepath.Join(project, "nodes")
	nodes := map[string]*node{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			skillPath := filepath.Join(path, "SKILL.md")
			if _, err := os.Stat(skillPath); err == nil {
				if path == root {
					return fmt.Errorf("nodes/ itself cannot be a Skill node")
				}
				if err := addNode(nodes, &node{ID: d.Name(), Path: skillPath, Kind: "skill"}); err != nil {
					return err
				}
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".sh") {
			id := strings.TrimSuffix(d.Name(), ".sh")
			return addNode(nodes, &node{ID: id, Path: path, Kind: "shell"})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no nodes found under %s", root)
	}
	return nodes, nil
}

func addNode(nodes map[string]*node, n *node) error {
	if n.ID == "" {
		return fmt.Errorf("empty node name at %s", n.Path)
	}
	if old := nodes[n.ID]; old != nil {
		return fmt.Errorf("duplicate node %q: %s and %s", n.ID, old.Path, n.Path)
	}
	nodes[n.ID] = n
	return nil
}

func loadNodes(nodes map[string]*node) error {
	for _, n := range nodes {
		data, err := os.ReadFile(n.Path)
		if err != nil {
			return err
		}
		n.Source = string(data)
		if n.Kind == "skill" {
			meta, body, err := splitSkill(n.Source)
			if err != nil {
				return fmt.Errorf("%s: %w", n.Path, err)
			}
			if meta.Name != n.ID || meta.Description == "" {
				return fmt.Errorf("%s: name must match directory and description is required", n.Path)
			}
			n.Meta, n.Source = meta, body
			n.Schema, err = outputSchema(body)
			if err != nil {
				return fmt.Errorf("%s: %w", n.Path, err)
			}
		}
		prepared, err := render(n.Source, func(id string) (string, error) {
			if nodes[id] == nil {
				return "", fmt.Errorf("unknown ref %q", id)
			}
			return "__ref_" + id + "__", nil
		})
		if err != nil {
			return fmt.Errorf("prepare %s: %w", n.ID, err)
		}
		n.PrepareConf = prepared.Config
		for _, id := range prepared.Refs {
			if id == n.ID {
				return fmt.Errorf("node %s references itself", id)
			}
			if !slices.Contains(n.Deps, id) {
				n.Deps = append(n.Deps, id)
			}
		}
		slices.Sort(n.Deps)
		if n.Kind == "shell" {
			n.Schema = prepared.Config["output_schema"]
		}
		if n.Schema != "" {
			if err := validateSchemaDefinition(n.Schema); err != nil {
				return fmt.Errorf("%s output schema: %w", n.ID, err)
			}
		}
	}
	_, err := topoOrder(nodes)
	return err
}

func splitSkill(source string) (skillMeta, string, error) {
	var meta skillMeta
	if !strings.HasPrefix(source, "---\n") {
		return meta, "", fmt.Errorf("missing YAML frontmatter")
	}
	end := strings.Index(source[4:], "\n---\n")
	if end < 0 {
		return meta, "", fmt.Errorf("unterminated YAML frontmatter")
	}
	end += 4
	if err := yaml.Unmarshal([]byte(source[4:end]), &meta); err != nil {
		return meta, "", err
	}
	return meta, source[end+5:], nil
}

func outputSchema(body string) (string, error) {
	var found string
	source := []byte(body)
	doc := goldmark.DefaultParser().Parse(text.NewReader(source))
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		block, ok := n.(*ast.FencedCodeBlock)
		if !ok || block.Info == nil || strings.TrimSpace(string(block.Info.Text(source))) != "json output-schema" {
			return ast.WalkContinue, nil
		}
		if found != "" {
			return ast.WalkStop, fmt.Errorf("multiple output-schema blocks")
		}
		var content bytes.Buffer
		for i := 0; i < block.Lines().Len(); i++ {
			line := block.Lines().At(i)
			content.Write(line.Value(source))
		}
		found = strings.TrimSpace(content.String())
		return ast.WalkContinue, nil
	})
	return found, err
}

func topoOrder(nodes map[string]*node) ([]string, error) {
	var order []string
	seen := map[string]int{}
	var visit func(string) error
	visit = func(id string) error {
		if seen[id] == 1 {
			return fmt.Errorf("dependency cycle involving %s", id)
		}
		if seen[id] == 2 {
			return nil
		}
		seen[id] = 1
		for _, dep := range nodes[id].Deps {
			if err := visit(dep); err != nil {
				return err
			}
		}
		seen[id] = 2
		order = append(order, id)
		return nil
	}
	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func validateSchemaDefinition(raw string) error {
	c := jsonschema.NewCompiler()
	if err := c.AddResource("schema.json", strings.NewReader(raw)); err != nil {
		return err
	}
	_, err := c.Compile("schema.json")
	return err
}

func validateOutput(rawSchema string, output json.RawMessage) error {
	if rawSchema == "" {
		return nil
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("schema.json", strings.NewReader(rawSchema)); err != nil {
		return err
	}
	schema, err := c.Compile("schema.json")
	if err != nil {
		return err
	}
	return schema.Validate(bytes.NewReader(output))
}

func runProject(ctx context.Context, project string, input io.Reader, stdout io.Writer) error {
	return runProjectWithResume(ctx, project, input, stdout, "")
}

func runProjectWithResume(ctx context.Context, project string, input io.Reader, stdout io.Writer, resumeID string) error {
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	configData, err := os.ReadFile(filepath.Join(project, "katabira.yml"))
	if err != nil {
		return err
	}
	var cfg projectConfig
	if err := yaml.Unmarshal(configData, &cfg); err != nil {
		return err
	}
	nodes, err := discover(project)
	if err != nil {
		return err
	}
	if err := loadNodes(nodes); err != nil {
		return err
	}
	order, _ := topoOrder(nodes)
	var request []byte
	var runDir string
	if resumeID == "" {
		request, err = io.ReadAll(input)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(request)) == 0 {
			return fmt.Errorf("stdin is empty")
		}
		var nonce [4]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		runID := time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(nonce[:])
		runDir = filepath.Join(project, ".katabira", "runs", runID)
		if err := os.MkdirAll(filepath.Join(runDir, "nodes"), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(runDir, "input.txt"), request, 0600); err != nil {
			return err
		}
	} else {
		if resumeID == "." || resumeID == ".." || filepath.Base(resumeID) != resumeID {
			return fmt.Errorf("invalid run ID %q", resumeID)
		}
		runDir = filepath.Join(project, ".katabira", "runs", resumeID)
		request, err = os.ReadFile(filepath.Join(runDir, "input.txt"))
		if err != nil {
			return err
		}
	}
	results := map[string]nodeResult{}
	state := map[string]string{}
	for _, id := range order {
		state[id] = "pending"
		if resumeID != "" {
			data, err := os.ReadFile(filepath.Join(runDir, "nodes", id, "result.json"))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			var old nodeResult
			if err := json.Unmarshal(data, &old); err != nil {
				return fmt.Errorf("saved result for %s: %w", id, err)
			}
			if old.Status == "success" {
				if err := validateNodeResult(old, nodes[id].Schema); err != nil {
					return fmt.Errorf("saved result for %s: %w", id, err)
				}
				results[id] = old
				state[id] = "success"
			}
		}
	}
	for _, id := range order {
		if state[id] == "success" {
			fmt.Fprintf(stdout, "%s: reused\n", id)
			continue
		}
		n := nodes[id]
		nodeDir := filepath.Join(runDir, "nodes", id)
		if err := os.MkdirAll(nodeDir, 0700); err != nil {
			return err
		}
		state[id] = "running"
		if err := writeJSON(filepath.Join(runDir, "state.json"), state); err != nil {
			return err
		}
		result := nodeResult{}
		blocked := false
		for _, dep := range n.Deps {
			if results[dep].Status != "success" {
				blocked = true
				result = nodeResult{Status: "skipped", Remarks: "dependency " + dep + " did not succeed"}
				break
			}
		}
		if !blocked {
			result = executeNode(ctx, project, runDir, nodeDir, n, nodes, results, cfg, string(request))
		}
		results[id] = result
		state[id] = result.Status
		if err := writeJSON(filepath.Join(nodeDir, "result.json"), result); err != nil {
			return err
		}
		if err := writeJSON(filepath.Join(runDir, "state.json"), state); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: %s\n", id, result.Status)
	}
	fmt.Fprintf(stdout, "run: %s\n", runDir)
	for _, result := range results {
		if result.Status == "failed" {
			return errors.New("workflow failed; see run artifacts")
		}
	}
	return nil
}

func executeNode(ctx context.Context, project, runDir, nodeDir string, n *node, nodes map[string]*node, results map[string]nodeResult, cfg projectConfig, input string) nodeResult {
	known := map[string]bool{}
	for _, dep := range n.Deps {
		known[dep] = true
	}
	rendered, err := render(n.Source, func(id string) (string, error) {
		if !known[id] {
			return "", fmt.Errorf("ref %q was not found during prepare", id)
		}
		if n.Kind == "shell" {
			return filepath.Join(runDir, "nodes", id, "result.json"), nil
		}
		return runIDFromDir(runDir) + "/" + id, nil
	})
	if err != nil {
		return nodeResult{Status: "failed", Remarks: "render: " + err.Error()}
	}
	ext := ".md"
	if n.Kind == "shell" {
		ext = ".sh"
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "rendered"+ext), []byte(rendered.Text), 0600); err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	if rendered.Config["if"] == "false" {
		return nodeResult{Status: "skipped", Remarks: "config('if', 'false')"}
	}
	if n.Kind == "shell" {
		return runShell(ctx, project, nodeDir, rendered.Text, n.Schema)
	}
	return runSkill(ctx, project, runDir, nodeDir, n, rendered.Text, cfg, input)
}

func runIDFromDir(dir string) string { return filepath.Base(dir) }

func runShell(ctx context.Context, project, nodeDir, script, schema string) nodeResult {
	resultPath := filepath.Join(nodeDir, "shell-result.json")
	cmd := exec.CommandContext(ctx, "/bin/sh", filepath.Join(nodeDir, "rendered.sh"))
	cmd.Dir = project
	cmd.Env = append(os.Environ(), "KATABIRA_RESULT_FILE="+resultPath)
	trace, err := os.Create(filepath.Join(nodeDir, "trace.log"))
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	defer trace.Close()
	cmd.Stdout, cmd.Stderr = trace, trace
	if err := cmd.Run(); err != nil {
		return nodeResult{Status: "failed", Remarks: "shell: " + err.Error()}
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: "shell did not write result: " + err.Error()}
	}
	var result nodeResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nodeResult{Status: "failed", Remarks: "invalid shell result: " + err.Error()}
	}
	if err := validateNodeResult(result, schema); err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	return result
}

func validateNodeResult(result nodeResult, schema string) error {
	switch result.Status {
	case "success":
		if len(result.Output) == 0 {
			return fmt.Errorf("success result has no output")
		}
		if err := validateOutput(schema, result.Output); err != nil {
			return fmt.Errorf("output schema: %w", err)
		}
	case "failed", "skip_downstream":
	default:
		return fmt.Errorf("invalid result status %q", result.Status)
	}
	return nil
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0600)
}
