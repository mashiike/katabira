package katabira

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
)

type mcpToolsetEntry struct {
	name    string
	allowed map[string]bool
	set     tool.Toolset
	closer  io.Closer
}

type mcpGroupToolset struct {
	entries  []mcpToolsetEntry
	reserved map[string]bool
	resolver *mcpStringResolver
}

func newMCPGroup(ctx context.Context, n *node, existing []tool.Tool) (*mcpGroupToolset, error) {
	allowed := make(map[string]map[string]bool)
	for _, rule := range n.AllowRules {
		if rule.Tool != "MCP" {
			continue
		}
		server, name, _ := strings.Cut(rule.Pattern, ":")
		if allowed[server] == nil {
			allowed[server] = make(map[string]bool)
		}
		allowed[server][name] = true
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	group := &mcpGroupToolset{reserved: make(map[string]bool)}
	for _, t := range existing {
		group.reserved[t.Name()] = true
	}
	resolver := &mcpStringResolver{ctx: ctx}
	group.resolver = resolver
	for _, name := range slices.Sorted(maps.Keys(allowed)) {
		definition, ok := n.MCPServers[name]
		if !ok {
			group.closeOnError()
			return nil, fmt.Errorf("undefined MCP server %q", name)
		}
		resolved, err := resolver.server(definition)
		if err != nil {
			group.closeOnError()
			return nil, fmt.Errorf("MCP server %q: %s", name, resolver.redact(err.Error()))
		}
		set, err := makeMCPToolset(ctx, resolved)
		if err != nil {
			group.closeOnError()
			return nil, fmt.Errorf("MCP server %q: %s", name, resolver.redact(err.Error()))
		}
		closer, ok := set.(io.Closer)
		if !ok {
			group.closeOnError()
			return nil, fmt.Errorf("MCP server %q: toolset cannot be closed", name)
		}
		group.entries = append(group.entries, mcpToolsetEntry{name: name, allowed: allowed[name], set: set, closer: closer})
	}
	return group, nil
}

func makeMCPToolset(ctx context.Context, server mcpServer) (tool.Toolset, error) {
	switch server.transport() {
	case "stdio":
		cmd := exec.CommandContext(ctx, server.Command, server.Args...)
		cmd.Dir = server.Origin
		env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir()}
		for _, key := range slices.Sorted(maps.Keys(server.Env)) {
			env = append(env, key+"="+server.Env[key])
		}
		cmd.Env = env
		return mcptoolset.New(mcptoolset.Config{Transport: &mcp.CommandTransport{Command: cmd}})
	case "http":
		client := &http.Client{Transport: mcpHeaderTransport{base: http.DefaultTransport, headers: server.Headers}}
		return mcptoolset.New(mcptoolset.Config{Transport: &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: client}})
	default:
		return nil, fmt.Errorf("unsupported MCP transport %q", server.transport())
	}
}

type mcpHeaderTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t mcpHeaderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	copy := request.Clone(request.Context())
	for name, value := range t.headers {
		copy.Header.Set(name, value)
	}
	return t.base.RoundTrip(copy)
}

func (*mcpGroupToolset) Name() string { return "katabira_mcp" }

func (g *mcpGroupToolset) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	seen := make(map[string]bool, len(g.reserved))
	for name := range g.reserved {
		seen[name] = true
	}
	var result []tool.Tool
	for _, entry := range g.entries {
		available, err := entry.set.Tools(ctx)
		if err != nil {
			return nil, fmt.Errorf("MCP server %q: %s", entry.name, g.resolver.redact(err.Error()))
		}
		found := make(map[string]bool)
		for _, t := range available {
			name := t.Name()
			if !entry.allowed["*"] && !entry.allowed[name] {
				continue
			}
			if seen[name] {
				return nil, fmt.Errorf("MCP tool %q conflicts with another tool", name)
			}
			seen[name] = true
			found[name] = true
			result = append(result, t)
		}
		for name := range entry.allowed {
			if name != "*" && !found[name] {
				return nil, fmt.Errorf("MCP server %q has no tool %q", entry.name, name)
			}
		}
	}
	return result, nil
}

func (g *mcpGroupToolset) redact(text string) string {
	return g.resolver.redact(text)
}

type mcpTraceWriter struct {
	writer io.Writer
	group  *mcpGroupToolset
}

func (w mcpTraceWriter) Write(data []byte) (int, error) {
	_, err := io.WriteString(w.writer, w.group.redact(string(data)))
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

func (g *mcpGroupToolset) Close() error {
	var first error
	for _, entry := range g.entries {
		if err := entry.closer.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (g *mcpGroupToolset) closeOnError() {
	if err := g.Close(); err != nil {
		slog.Warn("cannot close MCP toolset", "error", g.redact(err.Error()))
	}
}
