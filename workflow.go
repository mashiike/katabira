package katabira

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
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/santhosh-tekuri/jsonschema"
	"gopkg.in/yaml.v3"
)

const supportedConfigVersion = "v0"

type projectConfig struct {
	ConfigVersion string           `yaml:"config-version"`
	Name          string           `yaml:"name"`
	Profile       string           `yaml:"profile"`
	Nodes         nodeConfigTree   `yaml:"nodes"`
	Endpoints     []endpointConfig `yaml:"endpoints"`
	Serve         struct {
		MaxConcurrentRuns *int           `yaml:"max-concurrent-runs"`
		ReadTimeout       *time.Duration `yaml:"read-timeout"`
	} `yaml:"serve"`
	Permissions struct {
		Deny []string `yaml:"deny"`
	} `yaml:"permissions"`
	Plugins pluginsConfig `yaml:"plugins"`
	Run     struct {
		Timeout time.Duration `yaml:"timeout"`
		// Store is the URI of the object storage that keeps a copy of every
		// run record, such as s3://bucket/prefix or gs://bucket/prefix, after
		// env() is rendered. "" keeps run records only in the local run
		// directory.
		Store string `yaml:"store"`
	} `yaml:"run"`

	denyRules []permissionRule
}

// skillMeta is a SKILL.md frontmatter. Its fields are exactly the top-level
// fields of the Agent Skills specification. katabira's own settings are read
// from metadata, whose values are strings by that specification.
type skillMeta struct {
	Name          string            `yaml:"name"`
	Description   string            `yaml:"description"`
	License       string            `yaml:"license"`
	Compatibility string            `yaml:"compatibility"`
	AllowedTools  string            `yaml:"allowed-tools"`
	Metadata      map[string]string `yaml:"metadata"`
}

type node struct {
	ID           string
	Description  string
	Path         string
	ConfigPath   []string
	Kind         string
	Source       string
	Deps         []string
	Schema       string
	SchemaConfig nodeConfig
	Config       nodeConfig
	Meta         skillMeta
	AllowRules   []permissionRule
	MCPServers   map[string]mcpServer
}

// runFormatVersion is the format of the JSON files a run writes under its run
// directory. --resume reads saved files only when they carry this version.
const runFormatVersion = "v0"

// runSelection is selection.json: the tag and node order a run was started
// with, which --resume must match; the media type of the run's input; and the
// path of the endpoint that started it under serve, or "" for katabira run.
// --resume reuses the media type and the endpoint's input schema so that
// input() decodes the request as before.
type runSelection struct {
	RunFormatVersion string   `json:"run-format-version"`
	Tag              string   `json:"tag"`
	Nodes            []string `json:"nodes"`
	InputMediaType   string   `json:"input-media-type"`
	Endpoint         string   `json:"endpoint"`
}

// runNodeStatus is state.json: the latest status of every selected node,
// keyed by node ID.
type runNodeStatus struct {
	RunFormatVersion string            `json:"run-format-version"`
	NodeStatus       map[string]string `json:"node-status"`
}

type nodeResult struct {
	RunFormatVersion string          `json:"run-format-version"`
	Status           string          `json:"status"`
	Raw              string          `json:"raw"`
	Output           json.RawMessage `json:"output,omitempty"`
	Remarks          string          `json:"remarks,omitempty"`
}

// nodeResponse is the fixed control response emitted by a Skill or shell node.
// Its output value is stored as text in nodeResult.Raw. On success it is also
// stored in nodeResult.Output: as written for a node without an output schema,
// and as the object parsed from Raw for a node with one.
type nodeResponse struct {
	Status  string          `json:"status"`
	Output  json.RawMessage `json:"output,omitempty"`
	Remarks string          `json:"remarks,omitempty"`
}

func parseNodeResponse(data []byte, schema string) (nodeResult, error) {
	var response nodeResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return nodeResult{}, err
	}
	result := nodeResult{Status: response.Status, Remarks: response.Remarks}
	if len(response.Output) != 0 {
		result.Raw = string(response.Output)
		if response.Output[0] == '"' {
			if err := json.Unmarshal(response.Output, &result.Raw); err != nil {
				return result, err
			}
		}
	}
	if response.Status == "success" && len(response.Output) != 0 {
		if schema != "" {
			result.Output = json.RawMessage(result.Raw)
		} else {
			result.Output = response.Output
		}
	}
	if err := validateNodeResult(result, schema); err != nil {
		result.Output = nil
		return result, err
	}
	return result, nil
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
				if err := addNode(nodes, &node{ID: d.Name(), Path: skillPath, ConfigPath: nodeConfigPath(root, path), Kind: "skill"}); err != nil {
					return err
				}
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".sh") {
			id := strings.TrimSuffix(d.Name(), ".sh")
			return addNode(nodes, &node{ID: id, Path: path, ConfigPath: nodeConfigPath(root, filepath.Join(filepath.Dir(path), id)), Kind: "shell"})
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

// nodeConfigPath is the path under nodes/ that katabira.yml nodes: keys follow:
// the Skill directory, or the shell script without .sh.
func nodeConfigPath(root, path string) []string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil
	}
	return strings.Split(filepath.ToSlash(rel), "/")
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

// loadNodes reads every node and renders its template once with execute set
// to false. The refs called during that render become the node's Deps.
func loadNodes(nodes map[string]*node, runDir string) error {
	if err := loadNodeSources(nodes); err != nil {
		return err
	}
	return prepareNodes(nodes, runDir)
}

func loadNodeSources(nodes map[string]*node) error {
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
			fields, body, found, err := splitSkillOutputSchema(body)
			if err != nil {
				return fmt.Errorf("%s: %w", n.Path, err)
			}
			if found {
				if n.Schema, err = outputJSONSchema(fields); err != nil {
					return fmt.Errorf("%s: output-schema: %w", n.Path, err)
				}
			}
			n.Meta, n.Source = meta, body
			n.Description = meta.Description
			tokens, err := splitRuleList(meta.AllowedTools)
			if err != nil {
				return fmt.Errorf("%s allowed-tools: %w", n.Path, err)
			}
			if n.AllowRules, err = parseRules(tokens, false); err != nil {
				return fmt.Errorf("%s allowed-tools: %w", n.Path, err)
			}
		}
	}
	return nil
}

// prepareNodes collects the dependencies of every node for katabira graph,
// which chooses no endpoint and so knows no input schema.
func prepareNodes(nodes map[string]*node, runDir string) error {
	return prepareNodesForSelection(nodes, nodes, runDir, "")
}

// prepareNodesForSelection collects the dependencies of every node by
// rendering its template with placeholders: output(id) and input() give the
// zero values of their schemas (outputPlaceholder). inputSchema is the
// endpoint input schema, or "" when the input has none.
func prepareNodesForSelection(nodes, known map[string]*node, runDir, inputSchema string) error {
	for _, n := range nodes {
		n.Deps = nil
		declare := func(function, id string) error {
			if nodes[id] == nil {
				return fmt.Errorf("unknown %s %q", function, id)
			}
			if id == n.ID {
				return fmt.Errorf("node %s references itself", id)
			}
			if !slices.Contains(n.Deps, id) {
				n.Deps = append(n.Deps, id)
			}
			return nil
		}
		_, err := renderNodeTemplate(n.Source, nodeTemplateVars{
			Kind:         n.Kind,
			Placeholders: true,
			RunID:        runIDFromDir(runDir),
			Selected: func(id string) (bool, error) {
				if known[id] == nil {
					return false, fmt.Errorf("unknown selected node %q", id)
				}
				return nodes[id] != nil, nil
			},
			Ref: func(id string) (string, error) {
				if err := declare("ref", id); err != nil {
					return "", err
				}
				return refValue(runDir, n, id), nil
			},
			Output: func(id string) (any, error) {
				if err := declare("output", id); err != nil {
					return nil, err
				}
				return outputPlaceholder(nodes[id].Schema)
			},
			Input: func() (any, error) { return outputPlaceholder(inputSchema) },
		})
		if err != nil {
			return fmt.Errorf("prepare %s: %w", n.ID, err)
		}
		slices.Sort(n.Deps)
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
	decoder := yaml.NewDecoder(strings.NewReader(source[4:end]))
	decoder.KnownFields(true)
	if err := decoder.Decode(&meta); err != nil && !errors.Is(err, io.EOF) {
		return meta, "", fmt.Errorf("frontmatter: %w (top-level keys are those of the Agent Skills specification; katabira settings go under metadata as strings)", err)
	}
	return meta, source[end+5:], nil
}

// printRunProgress writes one line of run progress, such as a node's status,
// to stdout. A failed write does not stop the run; it is logged instead.
func printRunProgress(stdout io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(stdout, format, args...); err != nil {
		slog.Warn("write run progress", "error", err)
	}
}

// skillOutputSchemaFence opens the code fence in a SKILL.md body that holds
// the node's output fields, the same list a schema file gives under output:.
const skillOutputSchemaFence = "```json output-schema"

// splitSkillOutputSchema removes the output-schema fence from a SKILL.md body
// and returns its fields and the rest of the body. found is false, and the
// body is returned unchanged, when the body has no such fence. It returns an
// error when the body has more than one fence, the fence is not closed, or
// the fence does not hold one non-empty JSON list of output fields.
func splitSkillOutputSchema(body string) (fields []outputField, rest string, found bool, err error) {
	lines := strings.SplitAfter(body, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) != skillOutputSchemaFence {
			continue
		}
		if start >= 0 {
			return nil, "", false, fmt.Errorf("more than one %s fence", skillOutputSchemaFence)
		}
		start = i
	}
	if start < 0 {
		return nil, body, false, nil
	}
	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "```" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, "", false, fmt.Errorf("unterminated %s fence", skillOutputSchemaFence)
	}
	decoder := json.NewDecoder(strings.NewReader(strings.Join(lines[start+1:end], "")))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fields); err != nil {
		return nil, "", false, fmt.Errorf("output-schema: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, "", false, fmt.Errorf("output-schema: unexpected data after the field list")
	}
	if len(fields) == 0 {
		return nil, "", false, fmt.Errorf("output-schema: the field list is empty")
	}
	rest = strings.Join(lines[:start], "") + strings.Join(lines[end+1:], "")
	return fields, rest, true, nil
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

func parseProjectConfig(data []byte) (projectConfig, error) {
	var cfg projectConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return projectConfig{}, err
	}
	if cfg.ConfigVersion != supportedConfigVersion {
		return projectConfig{}, fmt.Errorf("config-version must be %q, got %q", supportedConfigVersion, cfg.ConfigVersion)
	}
	rules, err := parseRules(cfg.Permissions.Deny, true)
	if err != nil {
		return projectConfig{}, fmt.Errorf("permissions.deny: %w", err)
	}
	cfg.denyRules = rules
	if cfg.Run.Timeout < 0 {
		return projectConfig{}, fmt.Errorf("run.timeout must be positive, got %s", cfg.Run.Timeout)
	}
	store, err := renderProfileValue(cfg.Run.Store)
	if err != nil {
		return projectConfig{}, fmt.Errorf("run.store: %w", err)
	}
	cfg.Run.Store = strings.TrimSpace(store)
	if cfg.Run.Store != "" {
		if _, err := parseRunStoreURI(cfg.Run.Store); err != nil {
			return projectConfig{}, err
		}
	}
	if err := cfg.Plugins.validate(); err != nil {
		return projectConfig{}, err
	}
	return cfg, nil
}

// loadProjectConfig reads and validates katabira.yml (or katabira.yaml) of
// project.
func loadProjectConfig(project string) (projectConfig, error) {
	configPath, err := resolveYAMLPath(project, "katabira")
	if err != nil {
		return projectConfig{}, err
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return projectConfig{}, err
	}
	cfg, err := parseProjectConfig(data)
	if err != nil {
		return projectConfig{}, fmt.Errorf("%s: %w", filepath.Base(configPath), err)
	}
	return cfg, nil
}

// preparedProject is a project ready to run the nodes selected by tag. For a
// run that comes from an endpoint, endpoint is its path and inputSchema the
// JSON Schema of its input; both are "" for katabira run.
type preparedProject struct {
	project     string
	cfg         projectConfig
	profile     *selectedProfile
	nodes       map[string]*node
	known       map[string]*node
	order       []string
	tag         string
	endpoint    string
	inputSchema string
	// store keeps a copy of the run records, or is nil when run.store is
	// empty.
	store runStore
}

func newRunID() (string, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(nonce[:]), nil
}

// runProjectWithTag runs the nodes selected by tag once. inputFormat is run
// --input: "text" or "" reads input as text, and "json" as JSON, which must
// then be valid. A resumed run reuses the format it was started with.
func runProjectWithTag(ctx context.Context, project string, input io.Reader, stdout io.Writer, resumeID, profilesPath, profileName, tag, inputFormat string) error {
	mediaType := ""
	switch inputFormat {
	case "", "text":
	case "json":
		mediaType = "application/json"
	default:
		return fmt.Errorf("--input must be text or json, got %q", inputFormat)
	}
	if inputFormat != "" && resumeID != "" {
		return fmt.Errorf("--input cannot be used with --resume; a resumed run keeps the input format it was started with")
	}
	runID := resumeID
	endpoint, inputSchema := "", ""
	if runID == "" {
		var err error
		runID, err = newRunID()
		if err != nil {
			return err
		}
	} else if runID == "." || runID == ".." || filepath.Base(runID) != runID {
		return fmt.Errorf("invalid run ID %q", runID)
	} else {
		if err := fetchResumedRun(ctx, project, runID); err != nil {
			return err
		}
		var err error
		if endpoint, inputSchema, err = resumedEndpoint(project, runID); err != nil {
			return err
		}
	}
	plan, err := prepareProject(ctx, project, profilesPath, profileName, tag, inputSchema, runID, false)
	if err != nil {
		return err
	}
	plan.endpoint = endpoint
	defer plan.profile.closeProviders()
	return runPreparedProject(ctx, plan, input, mediaType, stdout, resumeID, runID)
}

// fetchResumedRun copies the records of run runID from run.store into its
// local run directory, so that --resume continues the run wherever it ran.
// Without run.store, or when the store has no such run, the local run
// directory is used as it is.
func fetchResumedRun(ctx context.Context, project, runID string) error {
	cfg, err := loadProjectConfig(project)
	if err != nil {
		return err
	}
	store, err := openRunStore(ctx, cfg.Run.Store)
	if err != nil {
		return err
	}
	_, err = fetchRunRecords(ctx, store, runDirectory(project, runID))
	return err
}

// resumedEndpoint returns the endpoint path that started run runID under
// serve and the JSON Schema of that endpoint's input, so that --resume
// decodes input() as the run did. Both are "" for a run of katabira run, and
// when selection.json is missing, which executePreparedProject reports.
func resumedEndpoint(project, runID string) (string, string, error) {
	data, err := os.ReadFile(filepath.Join(runDirectory(project, runID), "selection.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var selection runSelection
	if err := json.Unmarshal(data, &selection); err != nil {
		return "", "", fmt.Errorf("saved selection: %w", err)
	}
	if selection.Endpoint == "" || selection.RunFormatVersion != runFormatVersion {
		return "", "", nil
	}
	cfg, err := loadProjectConfig(project)
	if err != nil {
		return "", "", err
	}
	for _, ep := range cfg.Endpoints {
		if ep.Path != selection.Endpoint {
			continue
		}
		if ep.Input == nil {
			return ep.Path, "", nil
		}
		schema, err := fieldJSONSchema(*ep.Input, "input")
		if err != nil {
			return "", "", fmt.Errorf("endpoint %s input: %w", ep.Path, err)
		}
		return ep.Path, schema, nil
	}
	return "", "", fmt.Errorf("run %s came from endpoint %s, which katabira.yml no longer has", runID, selection.Endpoint)
}

// prepareProject loads the project and builds the providers of the selected
// nodes, starting their plugins. inputSchema is the JSON Schema of an
// endpoint's input, or "" when the input has none. serving is true for serve,
// which refuses local plugins. The caller stops started plugins with
// plan.profile.closeProviders.
func prepareProject(ctx context.Context, project, profilesPath, profileName, tag, inputSchema, runID string, serving bool) (*preparedProject, error) {
	project, err := filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	cfg, err := loadProjectConfig(project)
	if err != nil {
		return nil, err
	}
	profile, err := loadSelectedProfile(project, profilesPath, profileName, cfg.Profile)
	if err != nil {
		return nil, err
	}
	profile.pluginLaunch = pluginLaunch{project: project, plugins: cfg.Plugins, serving: serving}
	runDir := runDirectory(project, runID)
	nodes, err := discover(project)
	if err != nil {
		return nil, err
	}
	if err := loadNodeSources(nodes); err != nil {
		return nil, err
	}
	if err := loadNodeSchemas(project, nodes); err != nil {
		return nil, err
	}
	if err := resolveNodeConfigsFor(nodes, &cfg.Nodes, profile, func(n *node) bool {
		return tag == "" || slices.Contains(n.Config.Tags, tag)
	}); err != nil {
		return nil, err
	}
	known := maps.Clone(nodes)
	if tag != "" {
		for id, n := range nodes {
			if !slices.Contains(n.Config.Tags, tag) {
				delete(nodes, id)
			}
		}
		if len(nodes) == 0 {
			return nil, fmt.Errorf("tag %q matches no nodes", tag)
		}
	}
	if err := loadNodeMCPConfigs(project, nodes); err != nil {
		return nil, err
	}
	if err := prepareNodesForSelection(nodes, known, runDir, inputSchema); err != nil {
		return nil, err
	}
	var providers []string
	for _, n := range nodes {
		if n.Kind == "skill" {
			providers = append(providers, n.Config.Provider)
		}
	}
	slices.Sort(providers)
	store, err := openRunStore(ctx, cfg.Run.Store)
	if err != nil {
		return nil, err
	}
	if err := profile.buildProviders(ctx, providers); err != nil {
		profile.closeProviders()
		return nil, err
	}
	order, _ := topoOrder(nodes)
	return &preparedProject{project: project, cfg: cfg, profile: profile, nodes: nodes, known: known, order: order, tag: tag, inputSchema: inputSchema, store: store}, nil
}

func runPreparedProject(ctx context.Context, plan *preparedProject, input io.Reader, mediaType string, stdout io.Writer, resumeID, runID string) error {
	var body []byte
	if resumeID == "" {
		var err error
		body, err = io.ReadAll(input)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(body)) == 0 {
			return fmt.Errorf("stdin is empty")
		}
		if isJSONMediaType(mediaType) && !json.Valid(body) {
			return fmt.Errorf("input is labeled %s but is not valid JSON", mediaType)
		}
		runDir := runDirectory(plan.project, runID)
		if err := os.MkdirAll(filepath.Join(runDir, "nodes"), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(runDir, "input.txt"), body, 0600); err != nil {
			return err
		}
		if err := syncRunRecords(ctx, plan.store, runDir, "input.txt"); err != nil {
			return err
		}
	}
	_, err := executePreparedProject(ctx, plan, body, mediaType, stdout, resumeID, runID, plan.tag != "")
	return err
}

// executePreparedProject runs plan once. For a new run the caller supplies
// validated input and has already saved input.txt. A resumed run reads its
// input and media type from the saved run instead.
func executePreparedProject(ctx context.Context, plan *preparedProject, body []byte, mediaType string, stdout io.Writer, resumeID, runID string, strictRefs bool) (map[string]nodeResult, error) {
	project, cfg, profile, nodes, order := plan.project, plan.cfg, plan.profile, plan.nodes, plan.order
	ctx = withSelectedProfile(ctx, profile)
	selectedProfilePath := profile.Path
	runDir := runDirectory(project, runID)
	if resumeID == "" {
		if err := writeJSON(filepath.Join(runDir, "selection.json"), runSelection{RunFormatVersion: runFormatVersion, Tag: plan.tag, Nodes: order, InputMediaType: mediaType, Endpoint: plan.endpoint}); err != nil {
			return nil, err
		}
		if err := syncRunRecords(ctx, plan.store, runDir, "selection.json"); err != nil {
			return nil, err
		}
	} else {
		var selection runSelection
		data, err := os.ReadFile(filepath.Join(runDir, "selection.json"))
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("resume selection is missing")
		}
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &selection); err != nil {
			return nil, fmt.Errorf("saved selection: %w", err)
		}
		if err := checkRunFormatVersion("selection.json", selection.RunFormatVersion); err != nil {
			return nil, err
		}
		if selection.Tag != plan.tag || selection.Endpoint != plan.endpoint || !slices.Equal(selection.Nodes, order) {
			return nil, fmt.Errorf("resume selection differs from saved run")
		}
		body, err = os.ReadFile(filepath.Join(runDir, "input.txt"))
		if err != nil {
			return nil, err
		}
		mediaType = selection.InputMediaType
		if plan.inputSchema != "" {
			if err := validateOutput(plan.inputSchema, body); err != nil {
				return nil, fmt.Errorf("the saved request no longer matches the input of endpoint %s: %w", plan.endpoint, err)
			}
		}
	}
	request := newRunRequest(plan.inputSchema, mediaType, body)
	results := map[string]nodeResult{}
	state := runNodeStatus{RunFormatVersion: runFormatVersion, NodeStatus: map[string]string{}}
	for _, id := range order {
		state.NodeStatus[id] = "pending"
		if resumeID != "" {
			data, err := os.ReadFile(filepath.Join(runDir, "nodes", id, "result.json"))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			var old nodeResult
			if err := json.Unmarshal(data, &old); err != nil {
				return nil, fmt.Errorf("saved result for %s: %w", id, err)
			}
			if err := checkRunFormatVersion(filepath.Join("nodes", id, "result.json"), old.RunFormatVersion); err != nil {
				return nil, err
			}
			if old.Status == "success" {
				if err := validateNodeResult(old, enforcedSchema(nodes[id])); err != nil {
					return nil, fmt.Errorf("saved result for %s: %w", id, err)
				}
				results[id] = old
				state.NodeStatus[id] = "success"
			}
		}
	}
	slog.Info("run started", "run_id", runID, "run_dir", runDir, "resume", resumeID != "", "nodes", order)
	if cfg.Run.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, cfg.Run.Timeout, fmt.Errorf("%w after %s", errRunTimedOut, cfg.Run.Timeout))
		defer cancel()
	}
	for _, id := range order {
		if err := ctx.Err(); err != nil {
			printRunProgress(stdout, "run: %s\n", runDir)
			if cause := context.Cause(ctx); errors.Is(cause, errRunTimedOut) {
				slog.Error("run timed out", "run_id", runID, "error", cause)
				return nil, cause
			}
			slog.Warn("run canceled", "run_id", runID, "error", err)
			return nil, fmt.Errorf("%w: %w", errRunCanceled, err)
		}
		if state.NodeStatus[id] == "success" {
			slog.Info("node reused", "run_id", runID, "node", id)
			printRunProgress(stdout, "%s: reused\n", id)
			continue
		}
		n := nodes[id]
		nodeDir := filepath.Join(runDir, "nodes", id)
		if err := os.MkdirAll(nodeDir, 0700); err != nil {
			return nil, err
		}
		state.NodeStatus[id] = "running"
		if err := writeJSON(filepath.Join(runDir, "state.json"), state); err != nil {
			return nil, err
		}
		if err := syncRunRecords(ctx, plan.store, runDir, "state.json"); err != nil {
			return nil, err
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
		started := time.Now()
		nodeCtx, cancelNode := ctx, context.CancelFunc(func() {})
		if !blocked {
			slog.Info("node started", "run_id", runID, "node", id, "kind", n.Kind)
			if n.Config.Timeout > 0 {
				nodeCtx, cancelNode = context.WithTimeoutCause(ctx, n.Config.Timeout, fmt.Errorf("%w after %s", errNodeTimedOut, n.Config.Timeout))
				defer cancelNode()
			}
		}
		var changedProtected []string
		if !blocked && n.Kind == "skill" {
			written := slices.Sorted(maps.Keys(results))
			before, err := protectedDigest(project, runDir, written, selectedProfilePath)
			if err != nil {
				return nil, err
			}
			result = executeNode(nodeCtx, project, runDir, nodeDir, n, nodes, plan.known, results, cfg, request, strictRefs)
			after, err := protectedDigest(project, runDir, written, selectedProfilePath)
			if err != nil {
				return nil, err
			}
			if changedProtected = diffDigest(before, after); len(changedProtected) > 0 {
				result = nodeResult{Status: "failed", Remarks: "node changed protected files: " + strings.Join(changedProtected, ", ")}
			}
		} else if !blocked {
			result = executeNode(nodeCtx, project, runDir, nodeDir, n, nodes, plan.known, results, cfg, request, strictRefs)
		}
		if result.Status == "failed" && !blocked {
			result = stoppedNodeResult(ctx, nodeCtx, result)
		}
		cancelNode()
		result.RunFormatVersion = runFormatVersion
		results[id] = result
		state.NodeStatus[id] = result.Status
		if err := writeJSON(filepath.Join(nodeDir, "result.json"), result); err != nil {
			return nil, err
		}
		if err := syncNodeRecords(ctx, plan.store, runDir, id); err != nil {
			return nil, err
		}
		if err := writeJSON(filepath.Join(runDir, "state.json"), state); err != nil {
			return nil, err
		}
		if err := syncRunRecords(ctx, plan.store, runDir, "state.json"); err != nil {
			return nil, err
		}
		logNodeResult(runID, id, n.Kind, result, time.Since(started), blocked)
		printRunProgress(stdout, "%s: %s\n", id, result.Status)
		if len(changedProtected) > 0 {
			printRunProgress(stdout, "run: %s\n", runDir)
			return nil, fmt.Errorf("node %s changed protected files (%s); workflow stopped", id, strings.Join(changedProtected, ", "))
		}
	}
	printRunProgress(stdout, "run: %s\n", runDir)
	if cause := context.Cause(ctx); errors.Is(cause, errRunTimedOut) {
		slog.Error("run timed out", "run_id", runID, "error", cause)
		return nil, cause
	}
	for _, id := range order {
		if results[id].Status == "canceled" {
			slog.Warn("run canceled", "run_id", runID, "node", id)
			return nil, fmt.Errorf("%w: node %s was canceled", errRunCanceled, id)
		}
	}
	var failed []string
	for _, id := range order {
		if results[id].Status == "failed" {
			failed = append(failed, id)
		}
	}
	if len(failed) > 0 {
		slog.Error("run finished", "run_id", runID, "status", "failed", "failed_nodes", failed)
		return nil, errors.New("workflow failed; see run artifacts")
	}
	slog.Info("run finished", "run_id", runID, "status", "success")
	return results, nil
}

// errRunCanceled marks a run that stopped because its context was canceled,
// such as by SIGINT or SIGTERM, rather than because a node failed.
var errRunCanceled = errors.New("run canceled")

// errRunTimedOut marks a run that stopped because it ran longer than
// run.timeout. Such a run fails; it is not canceled.
var errRunTimedOut = errors.New("run timed out")

// errNodeTimedOut marks a node that was stopped because it ran longer than its
// timeout config.
var errNodeTimedOut = errors.New("node timed out")

// stoppedNodeResult explains a failed node whose context ended: a node that
// was stopped by a signal becomes canceled, and one that was stopped by
// run.timeout or its own timeout stays failed with the reason in its remarks.
// runCtx is the run's context and nodeCtx the node's, derived from it.
func stoppedNodeResult(runCtx, nodeCtx context.Context, result nodeResult) nodeResult {
	cause := context.Cause(runCtx)
	if cause == nil {
		cause = context.Cause(nodeCtx)
	}
	if cause == nil {
		return result
	}
	remarks := cause.Error()
	if !errors.Is(cause, errRunTimedOut) && !errors.Is(cause, errNodeTimedOut) {
		remarks = "run canceled: " + runCtx.Err().Error()
	}
	if result.Remarks != "" {
		remarks += "; " + result.Remarks
	}
	if errors.Is(cause, errRunTimedOut) || errors.Is(cause, errNodeTimedOut) {
		return nodeResult{Status: "failed", Raw: result.Raw, Remarks: remarks}
	}
	return nodeResult{Status: "canceled", Raw: result.Raw, Remarks: remarks}
}

func logNodeResult(runID, id, kind string, result nodeResult, elapsed time.Duration, skipped bool) {
	attrs := []any{"run_id", runID, "node", id, "kind", kind, "status", result.Status}
	if !skipped {
		attrs = append(attrs, "elapsed", elapsed.Round(time.Millisecond).String())
	}
	if result.Remarks != "" {
		attrs = append(attrs, "remarks", result.Remarks)
	}
	switch result.Status {
	case "failed":
		slog.Error("node finished", attrs...)
	case "skipped", "skip_downstream", "canceled":
		slog.Warn("node finished", attrs...)
	default:
		slog.Info("node finished", attrs...)
	}
}

func executeNode(ctx context.Context, project, runDir, nodeDir string, n *node, nodes, known map[string]*node, results map[string]nodeResult, cfg projectConfig, request runRequest, strictRefs bool) nodeResult {
	checkUpstream := func(function, id string) error {
		if strictRefs && !slices.Contains(n.Deps, id) {
			return fmt.Errorf("%s %q was not declared during preparation", function, id)
		}
		if results[id].Status != "success" {
			return fmt.Errorf("%s %q has no successful result in this run", function, id)
		}
		return nil
	}
	secrets := &gcpSecretResolver{}
	rendered, err := renderNodeTemplate(n.Source, nodeTemplateVars{
		Kind:    n.Kind,
		Execute: true,
		RunID:   runIDFromDir(runDir),
		Selected: func(id string) (bool, error) {
			if known[id] == nil {
				return false, fmt.Errorf("unknown selected node %q", id)
			}
			return nodes[id] != nil, nil
		},
		Ref: func(id string) (string, error) {
			if err := checkUpstream("ref", id); err != nil {
				return "", err
			}
			return refValue(runDir, n, id), nil
		},
		Output: func(id string) (any, error) {
			if err := checkUpstream("output", id); err != nil {
				return nil, err
			}
			return decodeOutputValue(nodes[id].Schema, results[id].Output)
		},
		Input:     request.value,
		GCPSecret: func(name string) (string, error) { return secrets.get(ctx, name) },
	})
	if err != nil {
		return nodeResult{Status: "failed", Remarks: "render: " + err.Error()}
	}
	ext := ".md"
	if n.Kind == "shell" {
		ext = ".sh"
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "rendered"+ext), []byte(rendered), 0600); err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	if n.Kind == "shell" {
		return runShell(ctx, project, nodeDir, rendered, n.Schema)
	}
	return runSkill(ctx, project, runDir, nodeDir, n, rendered, cfg, request.text)
}

func runIDFromDir(dir string) string { return filepath.Base(dir) }

// refValue is what ref(id) renders to: the upstream result.json path for a
// shell node and "<run_id>/<id>" for a Skill node, which reads it with ReadNodeResult.
func refValue(runDir string, caller *node, id string) string {
	if caller.Kind == "shell" {
		return filepath.Join(runDir, "nodes", id, "result.json")
	}
	return runIDFromDir(runDir) + "/" + id
}

// enforcedSchema returns the output schema checked against a node's result.
func enforcedSchema(n *node) string {
	return n.Schema
}

func runShell(ctx context.Context, project, nodeDir, script, schema string) nodeResult {
	resultPath := filepath.Join(nodeDir, "shell-result.json")
	if err := os.Remove(resultPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nodeResult{Status: "failed", Remarks: "remove previous shell result: " + err.Error()}
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", filepath.Join(nodeDir, "rendered.sh"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Dir = project
	cmd.Env = append(os.Environ(), "KATABIRA_RESULT_FILE="+resultPath)
	trace, err := os.Create(filepath.Join(nodeDir, "trace.log"))
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	defer func() {
		if err := trace.Close(); err != nil {
			slog.Warn("close shell trace", "node_dir", nodeDir, "error", err)
		}
	}()
	cmd.Stdout, cmd.Stderr = trace, trace
	if err := cmd.Run(); err != nil {
		return nodeResult{Status: "failed", Remarks: "shell: " + err.Error()}
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: "shell did not write result: " + err.Error()}
	}
	result, err := parseNodeResponse(data, schema)
	if err != nil {
		return nodeResult{Status: "failed", Raw: result.Raw, Remarks: "invalid shell result: " + err.Error()}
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
		if bytes.Equal(bytes.TrimSpace(result.Output), []byte("null")) {
			return fmt.Errorf("success result has no output")
		}
		if !json.Valid(result.Output) {
			return fmt.Errorf("output is not JSON")
		}
	case "failed", "skip_downstream":
	default:
		return fmt.Errorf("invalid result status %q", result.Status)
	}
	return nil
}

func checkRunFormatVersion(file, version string) error {
	if version != runFormatVersion {
		return fmt.Errorf("saved %s has run-format-version %q; this katabira resumes only %q", file, version, runFormatVersion)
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
