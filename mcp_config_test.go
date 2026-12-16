package katabira

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

func TestMCPConfigHierarchy(t *testing.T) {
	project := writeProject(t, map[string]string{
		".mcp.json":                   `{"mcpServers":{"shared":{"command":"root"},"root":{"command":"root"}}}`,
		"nodes/.mcp.json":             `{"mcpServers":{"shared":{"command":"nodes"}}}`,
		"nodes/team/.mcp.json":        `{"mcpServers":{"shared":{"command":"team"},"team":{"command":"./server"}}}`,
		"nodes/team/agent/.mcp.json":  `{"mcpServers":{"shared":{"command":"skill"}}}`,
		"nodes/team/agent/SKILL.md":   "---\nname: agent\ndescription: d\nallowed-tools: MCP(shared:send) MCP(team:*)\n---\nbody\n",
		"nodes/other/agent2/SKILL.md": "---\nname: agent2\ndescription: d\n---\nbody\n",
	})
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadNodeSources(nodes); err != nil {
		t.Fatal(err)
	}
	if err := loadNodeMCPConfigs(project, nodes); err != nil {
		t.Fatal(err)
	}
	if got := nodes["agent"].MCPServers["shared"].Command; got != "skill" {
		t.Fatalf("shared command = %q", got)
	}
	if got := nodes["agent"].MCPServers["team"].Origin; got != filepath.Join(project, "nodes", "team") {
		t.Fatalf("team origin = %q", got)
	}
	if got := nodes["agent2"].MCPServers["shared"].Command; got != "nodes" {
		t.Fatalf("other shared command = %q", got)
	}
	if _, ok := nodes["agent2"].MCPServers["team"]; ok {
		t.Fatal("sibling directory MCP server leaked into another skill")
	}
}

func TestMCPConfigRejectsUnknownAndMissingServer(t *testing.T) {
	project := writeProject(t, map[string]string{
		"nodes/agent/SKILL.md": "---\nname: agent\ndescription: d\nallowed-tools: MCP(missing:send)\n---\nbody\n",
	})
	nodes, err := discover(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadNodeSources(nodes); err != nil {
		t.Fatal(err)
	}
	if err := loadNodeMCPConfigs(project, nodes); err == nil || !strings.Contains(err.Error(), `undefined MCP server "missing"`) {
		t.Fatalf("missing server error = %v", err)
	}
	path := filepath.Join(project, ".mcp.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"x":{"command":"x"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readMCPConfig(path); err != nil {
		t.Fatalf("known fields only: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"x":{"command":"x","unknown":true}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readMCPConfig(path); err == nil || !strings.Contains(err.Error(), path+":") {
		t.Fatalf("unknown field error = %v", err)
	}
}

type fakeSSMGetter struct {
	calls int
}

func (f *fakeSSMGetter) GetParameter(_ context.Context, input *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	if input.Name == nil || *input.Name != "/token" || input.WithDecryption == nil || !*input.WithDecryption {
		return nil, fmt.Errorf("unexpected GetParameter request")
	}
	f.calls++
	value := `quoted "token"`
	return &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: &value}}, nil
}

func TestMCPStringResolutionDoesNotMutateDefinition(t *testing.T) {
	getter := &fakeSSMGetter{}
	resolver := &mcpStringResolver{ctx: t.Context(), getter: getter}
	source := mcpServer{Command: "./server", Args: []string{`{{ aws_ssm('/token') }}`}, Env: map[string]string{"TOKEN": `{{ aws_ssm('/token') }}`}, Origin: "/project/nodes/team"}
	got, err := resolver.server(source)
	if err != nil {
		t.Fatal(err)
	}
	if got.Command != "/project/nodes/team/server" || got.Args[0] != `quoted "token"` || got.Env["TOKEN"] != `quoted "token"` || getter.calls != 1 {
		t.Fatalf("resolved = %+v, calls = %d", got, getter.calls)
	}
	if source.Args[0] != `{{ aws_ssm('/token') }}` || source.Env["TOKEN"] != `{{ aws_ssm('/token') }}` {
		t.Fatalf("source was mutated: %+v", source)
	}
}

func TestMCPStringResolutionUsesGCPSecretAndRedactsIt(t *testing.T) {
	getter := &fakeGCPSecretGetter{}
	resolver := &mcpStringResolver{ctx: t.Context(), gcp: &gcpSecretResolver{getter: getter}}
	name := "projects/p/secrets/token/versions/latest"
	source := mcpServer{Command: "server", Env: map[string]string{"TOKEN": "{{ gcp_secret('" + name + "') }}"}, Headers: map[string]string{"Authorization": "Bearer {{ gcp_secret('" + name + "') }}"}}
	got, err := resolver.server(source)
	if err != nil {
		t.Fatal(err)
	}
	want := "value for " + name
	if got.Env["TOKEN"] != want || got.Headers["Authorization"] != "Bearer "+want || getter.calls != 1 {
		t.Fatalf("resolved = %+v, calls = %d", got, getter.calls)
	}
	if strings.Contains(resolver.redact("failed: "+want), want) {
		t.Fatal("resolved secret was not redacted")
	}
	if source.Env["TOKEN"] == want {
		t.Fatal("MCP definition was mutated")
	}
}

func TestMCPPermissionSyntax(t *testing.T) {
	for _, token := range []string{"MCP(slack:send)", "MCP(slack:*)"} {
		if _, err := parseRule(token, false); err != nil {
			t.Fatalf("%s: %v", token, err)
		}
	}
	for _, token := range []string{"MCP", "MCP(slack)", "MCP(:send)", "MCP(slack:)"} {
		if _, err := parseRule(token, false); err == nil {
			t.Fatalf("%s should fail", token)
		}
	}
}
