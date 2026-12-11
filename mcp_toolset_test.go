package katabira

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestRunSkillMCPHTTPToolPermission(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	type echoArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, echoArgs, error) {
		return nil, args, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "hidden"}, func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, echoArgs, error) {
		return nil, args, nil
	})
	var unauthorized atomic.Bool
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Token") != "test-token" {
			unauthorized.Store(true)
			http.Error(w, "missing token", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()
	rules, err := parseRules([]string{"MCP(test:echo)"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withScriptedModel(t,
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if got := declaredTools(req); !slices.Equal(got, []string{"echo"}) {
				t.Errorf("declared tools = %v", got)
			}
			return callTool("echo", map[string]any{"text": "pong"})(t, req)
		},
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if got := fmt.Sprint(lastToolResponse(t, req)["output"]); !strings.Contains(got, "pong") {
				t.Errorf("MCP response = %s", got)
			}
			return finalJSON(`{"status":"success","output":"done"}`)(t, req)
		},
	)
	project := t.TempDir()
	runDir := filepath.Join(project, ".katabira", "runs", "r")
	nodeDir := filepath.Join(runDir, "nodes", "agent")
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	n := &node{ID: "agent", Kind: "skill", Meta: skillMeta{Name: "agent", Description: "d"}, Config: nodeConfig{Provider: "gemini", Model: "m"}, AllowRules: rules, MCPServers: map[string]mcpServer{
		"test": {Type: "http", URL: httpServer.URL, Headers: map[string]string{"X-Test-Token": "test-token"}},
	}}
	result := runSkill(ctx, project, runDir, nodeDir, n, "use echo", projectConfig{}, "hi")
	if result.Status != "success" || unauthorized.Load() {
		t.Fatalf("result = %+v, unauthorized = %v", result, unauthorized.Load())
	}
}

func TestMCPServerWithoutAllowedToolsIsNotResolved(t *testing.T) {
	n := &node{MCPServers: map[string]mcpServer{"unused": {Command: "{{ aws_ssm('/missing') }}"}}}
	group, err := newMCPGroup(t.Context(), n, nil)
	if err != nil || group != nil {
		t.Fatalf("group = %v, error = %v", group, err)
	}
}
