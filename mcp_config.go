package katabira

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// mcpServer is one complete server definition. Origin is the directory that
// supplied it, so a relative command keeps its meaning after inheritance.
type mcpServer struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Origin  string            `json:"-"`
}

type mcpConfigFile struct {
	Servers map[string]mcpServer `json:"mcpServers"`
}

func loadNodeMCPConfigs(project string, nodes map[string]*node) error {
	for _, n := range nodes {
		if n.Kind != "skill" {
			continue
		}
		servers := make(map[string]mcpServer)
		for dir := project; ; {
			path := filepath.Join(dir, ".mcp.json")
			config, err := readMCPConfig(path)
			if err != nil {
				return fmt.Errorf("node %s: %w", n.ID, err)
			}
			for name, server := range config {
				servers[name] = server
			}
			if dir == filepath.Dir(n.Path) {
				break
			}
			rel, err := filepath.Rel(dir, filepath.Dir(n.Path))
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("node %s is outside project %s", n.ID, project)
			}
			dir = filepath.Join(dir, strings.Split(rel, string(filepath.Separator))[0])
		}
		n.MCPServers = servers
		for _, rule := range n.AllowRules {
			if rule.Tool == "MCP" {
				name, _, _ := strings.Cut(rule.Pattern, ":")
				if _, ok := servers[name]; !ok {
					return fmt.Errorf("%s: allowed-tools references undefined MCP server %q", n.Path, name)
				}
			}
		}
	}
	return nil
}

func readMCPConfig(path string) (map[string]mcpServer, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var file mcpConfigFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%s: trailing JSON content", path)
	}
	if file.Servers == nil {
		return nil, fmt.Errorf("%s: mcpServers object is required", path)
	}
	for name, server := range file.Servers {
		if name == "" || strings.ContainsAny(name, " :*()\t\r\n") {
			return nil, fmt.Errorf("%s: invalid MCP server name %q", path, name)
		}
		if err := server.validate(); err != nil {
			return nil, fmt.Errorf("%s: server %q: %w", path, name, err)
		}
		server.Origin = filepath.Dir(path)
		file.Servers[name] = server
	}
	return file.Servers, nil
}

func (s mcpServer) transport() string {
	if s.Type != "" {
		return s.Type
	}
	if s.Command != "" {
		return "stdio"
	}
	if s.URL != "" {
		return "http"
	}
	return ""
}

func (s mcpServer) validate() error {
	switch s.transport() {
	case "stdio":
		if s.Command == "" || s.URL != "" || len(s.Headers) != 0 {
			return fmt.Errorf("stdio requires command and cannot set url or headers")
		}
	case "http":
		if s.URL == "" || s.Command != "" || len(s.Args) != 0 || len(s.Env) != 0 {
			return fmt.Errorf("http requires url and cannot set command, args, or env")
		}
	default:
		return fmt.Errorf("type must be stdio or http")
	}
	return nil
}
