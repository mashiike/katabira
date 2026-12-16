package katabira

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
	"google.golang.org/genai"
)

//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -destination=llm_mock_test.go -package=katabira google.golang.org/adk/v2/model LLM

type readNodeArgs struct {
	NodeExecutionID string `json:"node_execution_id"`
}

type readNodeResponse struct {
	Result string `json:"result"`
}

func runSkill(ctx context.Context, project, runDir, nodeDir string, n *node, rendered string, cfg projectConfig, input string) nodeResult {
	profile := profileFromContext(ctx)
	if profile == nil {
		return nodeResult{Status: "failed", Remarks: "no profile is selected for this run"}
	}
	nodeProvider, err := profile.builtProvider(n.Config.Provider)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	model, err := nodeProvider.Model(ctx, n.Config.Model)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	runArtifacts := filepath.Dir(runDir)
	if _, inside := relSegments(runArtifacts, project); inside {
		return nodeResult{Status: "failed", Remarks: fmt.Sprintf("the run artifacts directory %s contains the project, so Skill nodes cannot be kept out of other runs; set run.store or KATABIRA_RUNS_DIR to a directory that does not contain the project", runArtifacts)}
	}
	runArtifactsRule, err := directoryDenyRule("Read", runArtifacts)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	pluginRules, err := cfg.Plugins.executableDenyRules(project)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	denyRules := append(slices.Clone(cfg.denyRules), runArtifactsRule)
	policy, err := newToolPolicy(project, home, defaultTempRoots(), n.AllowRules, append(denyRules, pluginRules...))
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	if profile.Path != "" {
		if err := policy.protectProfile(profile.Path); err != nil {
			return nodeResult{Status: "failed", Remarks: err.Error()}
		}
	}
	tools, err := builtinTools(policy, bashProcessEnv(n.Config.BashEnvs, os.Environ()))
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	if policy.hasTool("WebFetch", "WebSearch") {
		web, err := webTools(nodeProvider, n.Config.Provider, n.Config.Model, policy.hasTool("WebSearch"), policy.hasTool("WebFetch"))
		if err != nil {
			return nodeResult{Status: "failed", Remarks: err.Error()}
		}
		tools = append(tools, web...)
	}
	if len(n.Deps) > 0 {
		readTool, err := functiontool.New(functiontool.Config{
			Name:        "ReadNodeResult",
			Description: "Read the JSON result of an upstream node using its node execution ID.",
		}, func(_ agent.Context, args readNodeArgs) (readNodeResponse, error) {
			prefix := runIDFromDir(runDir) + "/"
			if !strings.HasPrefix(args.NodeExecutionID, prefix) {
				return readNodeResponse{}, fmt.Errorf("node execution ID is not from this run")
			}
			id := strings.TrimPrefix(args.NodeExecutionID, prefix)
			if !slices.Contains(n.Deps, id) {
				return readNodeResponse{}, fmt.Errorf("node %q is not a dependency", id)
			}
			data, err := os.ReadFile(filepath.Join(runDir, "nodes", id, "result.json"))
			if err != nil {
				return readNodeResponse{}, err
			}
			return readNodeResponse{Result: string(data)}, nil
		})
		if err != nil {
			return nodeResult{Status: "failed", Remarks: err.Error()}
		}
		tools = append(tools, readTool)
	}
	mcpTools, err := newMCPGroup(ctx, n, tools)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	var toolsets []tool.Toolset
	if mcpTools != nil {
		defer func() {
			if err := mcpTools.Close(); err != nil {
				slog.Warn("cannot close MCP toolset", "error", mcpTools.redact(err.Error()))
			}
		}()
		toolsets = append(toolsets, mcpTools)
	}
	instruction := rendered + "\n\nYou are executing one node of a workflow. " +
		"Use ReadNodeResult for each referenced upstream node. " +
		"Your final response must be ONLY a JSON object with keys status, output, and optional remarks. " +
		"Allowed status values: success, failed, skip_downstream. " +
		"For success, output may be a JSON string or object. " +
		"Do not wrap the final JSON in Markdown fences."
	if n.Schema != "" {
		instruction += "\n\nThe output object must match this JSON Schema:\n" + n.Schema
	}
	a, err := llmagent.New(llmagent.Config{
		Name:        strings.ReplaceAll(n.ID, "-", "_"),
		Description: n.Meta.Description,
		Model:       model,
		Instruction: instruction,
		Tools:       tools,
		Toolsets:    toolsets,
	})
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	service := session.InMemoryService()
	appName := cfg.Name
	if appName == "" {
		appName = "katabira"
	}
	created, err := service.Create(ctx, &session.CreateRequest{AppName: appName, UserID: "local"})
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	r, err := runner.New(runner.Config{AppName: appName, Agent: a, SessionService: service})
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	trace, err := os.OpenFile(filepath.Join(nodeDir, "trace.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	var traceWriter io.Writer = trace
	if mcpTools != nil {
		traceWriter = mcpTraceWriter{writer: trace, group: mcpTools}
	}
	result := runAgent(ctx, r, created.Session.ID(), input, traceWriter, nodeDir, n.Schema)
	if mcpTools != nil {
		result.Remarks = mcpTools.redact(result.Remarks)
	}
	if err := trace.Close(); err != nil && result.Status != "failed" {
		return nodeResult{Status: "failed", Remarks: "trace: " + err.Error()}
	}
	return result
}

func runAgent(ctx context.Context, r *runner.Runner, sessionID, input string, trace io.Writer, nodeDir, schema string) nodeResult {
	var finalText string
	message := genai.NewContentFromText(input, genai.RoleUser)
	for event, runErr := range r.Run(ctx, "local", sessionID, message, agent.RunConfig{}) {
		if runErr != nil {
			return nodeResult{Status: "failed", Remarks: "agent: " + runErr.Error()}
		}
		data, err := json.Marshal(event)
		if err != nil {
			return nodeResult{Status: "failed", Remarks: "trace: " + err.Error()}
		}
		if _, err := fmt.Fprintln(trace, string(data)); err != nil {
			return nodeResult{Status: "failed", Remarks: "trace: " + err.Error()}
		}
		if event.Content != nil {
			for _, part := range event.Content.Parts {
				if part.FunctionCall != nil {
					slog.Info("tool called", "node", filepath.Base(nodeDir), "tool", part.FunctionCall.Name)
				}
			}
		}
		if event.IsFinalResponse() && event.Content != nil {
			var text strings.Builder
			for _, part := range event.Content.Parts {
				text.WriteString(part.Text)
			}
			finalText = text.String()
		}
	}
	finalText = strings.TrimSpace(finalText)
	if finalText == "" {
		return nodeResult{Status: "failed", Remarks: "agent returned no final response"}
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "final.txt"), []byte(finalText), 0600); err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	result, err := parseNodeResponse([]byte(finalText), schema)
	if err != nil {
		return nodeResult{Status: "failed", Raw: result.Raw, Remarks: err.Error()}
	}
	return result
}
