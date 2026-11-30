package main

import (
	"context"
	"encoding/json"
	"fmt"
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

type readNodeArgs struct {
	NodeExecutionID string `json:"node_execution_id"`
}

type readNodeResponse struct {
	Result string `json:"result"`
}

type writeReportArgs struct {
	Content string `json:"content"`
}

type writeReportResponse struct {
	Path string `json:"path"`
}

func runSkill(ctx context.Context, project, runDir, nodeDir string, n *node, rendered string, cfg projectConfig, input string) nodeResult {
	provider, modelName, err := agentSelection(cfg, n.Meta)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	model, err := newModel(ctx, provider, modelName)
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	var tools []tool.Tool
	var writtenPath string
	if len(n.Deps) > 0 {
		readTool, err := functiontool.New(functiontool.Config{
			Name:        "read_node_result",
			Description: "Read the JSON result of an upstream node using its node execution ID.",
		}, func(_ agent.Context, args readNodeArgs) (readNodeResponse, error) {
			prefix := runIDFromDir(runDir) + "/"
			if !strings.HasPrefix(args.NodeExecutionID, prefix) {
				return readNodeResponse{}, fmt.Errorf("node execution ID is not from this run")
			}
			id := strings.TrimPrefix(args.NodeExecutionID, prefix)
			allowed := false
			for _, dep := range n.Deps {
				if dep == id {
					allowed = true
					break
				}
			}
			if !allowed {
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
	if slices.Contains(strings.Fields(n.Meta.AllowedTools), "write_report") {
		var reportDirs []string
		for _, dep := range n.Deps {
			data, err := os.ReadFile(filepath.Join(runDir, "nodes", dep, "result.json"))
			if err != nil {
				return nodeResult{Status: "failed", Remarks: err.Error()}
			}
			var upstream struct {
				Output struct {
					ReportDir string `json:"report_dir"`
				} `json:"output"`
			}
			if err := json.Unmarshal(data, &upstream); err != nil {
				return nodeResult{Status: "failed", Remarks: err.Error()}
			}
			if upstream.Output.ReportDir != "" {
				reportDirs = append(reportDirs, upstream.Output.ReportDir)
			}
		}
		if len(reportDirs) != 1 {
			return nodeResult{Status: "failed", Remarks: "write_report requires exactly one upstream report_dir"}
		}
		reportDir := reportDirs[0]
		if !filepath.IsAbs(reportDir) {
			reportDir = filepath.Join(project, reportDir)
		}
		reportDir, err = filepath.EvalSymlinks(reportDir)
		if err != nil {
			return nodeResult{Status: "failed", Remarks: err.Error()}
		}
		writeTool, err := functiontool.New(functiontool.Config{
			Name:        "write_report",
			Description: "Write report.md in the directory supplied by an upstream node. Pass the full Markdown as content.",
		}, func(_ agent.Context, args writeReportArgs) (writeReportResponse, error) {
			if strings.TrimSpace(args.Content) == "" {
				return writeReportResponse{}, fmt.Errorf("report content is empty")
			}
			path := filepath.Join(reportDir, "report.md")
			temp, err := os.CreateTemp(reportDir, ".report-*.md")
			if err != nil {
				return writeReportResponse{}, err
			}
			defer os.Remove(temp.Name())
			if _, err := temp.WriteString(args.Content); err != nil {
				temp.Close()
				return writeReportResponse{}, err
			}
			if err := temp.Close(); err != nil {
				return writeReportResponse{}, err
			}
			if err := os.Rename(temp.Name(), path); err != nil {
				return writeReportResponse{}, err
			}
			writtenPath = path
			return writeReportResponse{Path: path}, nil
		})
		if err != nil {
			return nodeResult{Status: "failed", Remarks: err.Error()}
		}
		tools = append(tools, writeTool)
	}
	instruction := rendered + "\n\nYou are executing one node of a workflow. " +
		"Use read_node_result for each referenced upstream node. " +
		"Your final response must be ONLY a JSON object with keys status, output, and optional remarks. " +
		"Allowed status values: success, failed, skip_downstream. " +
		"For success, output must match the JSON Schema in the output-schema block when present. " +
		"Do not wrap the final JSON in Markdown fences."
	requiresReport := slices.Contains(strings.Fields(n.Meta.AllowedTools), "write_report")
	if requiresReport {
		instruction += " Before reporting success, you MUST call write_report with the complete report Markdown. " +
			"Set output.report_path to the exact path returned by that tool. Never invent a path."
	}
	a, err := llmagent.New(llmagent.Config{
		Name:        strings.ReplaceAll(n.ID, "-", "_"),
		Description: n.Meta.Description,
		Model:       model,
		Instruction: instruction,
		Tools:       tools,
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
	trace, err := os.Create(filepath.Join(nodeDir, "trace.jsonl"))
	if err != nil {
		return nodeResult{Status: "failed", Remarks: err.Error()}
	}
	defer trace.Close()
	messageText := input
	for attempt := 0; attempt < 3; attempt++ {
		var finalText string
		message := genai.NewContentFromText(messageText, genai.RoleUser)
		for event, runErr := range r.Run(ctx, "local", created.Session.ID(), message, agent.RunConfig{}) {
			if runErr != nil {
				return nodeResult{Status: "failed", Remarks: "agent: " + runErr.Error()}
			}
			if data, err := json.Marshal(event); err == nil {
				fmt.Fprintln(trace, string(data))
			}
			if event.IsFinalResponse() && event.LLMResponse.Content != nil {
				var text strings.Builder
				for _, part := range event.LLMResponse.Content.Parts {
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
		var result nodeResult
		if err := json.Unmarshal([]byte(finalText), &result); err != nil {
			return nodeResult{Status: "failed", Remarks: "final response is not JSON: " + err.Error()}
		}
		if err := validateNodeResult(result, n.Schema); err != nil {
			return nodeResult{Status: "failed", Remarks: err.Error()}
		}
		if requiresReport && result.Status == "success" {
			var output struct {
				ReportPath string `json:"report_path"`
			}
			if err := json.Unmarshal(result.Output, &output); err != nil {
				return nodeResult{Status: "failed", Remarks: err.Error()}
			}
			if writtenPath == "" || output.ReportPath != writtenPath {
				if writtenPath == "" {
					messageText = "Your previous success response was invalid: write_report was never called. " +
						"Call read_node_result for the referenced nodes, then call write_report with the full Markdown. " +
						"Only after the tool succeeds, return JSON with its exact path."
				} else {
					messageText = fmt.Sprintf("Your previous report_path was wrong. The write_report tool returned %q. Return success JSON with this exact path.", writtenPath)
				}
				continue
			}
			if _, err := os.Stat(writtenPath); err != nil {
				return nodeResult{Status: "failed", Remarks: "report was not written: " + err.Error()}
			}
		}
		return result
	}
	return nodeResult{Status: "failed", Remarks: "agent did not call write_report with a matching report_path after three attempts"}
}
