package main

import (
	"context"
	"encoding/json"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.uber.org/mock/gomock"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type llmStep func(t *testing.T, req *model.LLMRequest) *genai.Content

func scriptedModel(t *testing.T, steps ...llmStep) {
	t.Helper()
	ctrl := gomock.NewController(t)
	llm := NewMockLLM(ctrl)
	llm.EXPECT().Name().Return("scripted").AnyTimes()
	call := 0
	llm.EXPECT().GenerateContent(gomock.Any(), gomock.Any(), gomock.Any()).Times(len(steps)).DoAndReturn(
		func(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
			content := steps[call](t, req)
			call++
			return func(yield func(*model.LLMResponse, error) bool) {
				yield(&model.LLMResponse{Content: content, TurnComplete: true}, nil)
			}
		})
	original := modelFactory
	modelFactory = func(context.Context, string, string) (model.LLM, error) { return llm, nil }
	t.Cleanup(func() { modelFactory = original })
}

func callTool(name string, args map[string]any) llmStep {
	return func(*testing.T, *model.LLMRequest) *genai.Content {
		return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: name, Args: args}}}}
	}
}

func finalJSON(text string) llmStep {
	return func(*testing.T, *model.LLMRequest) *genai.Content {
		return genai.NewContentFromText(text, genai.RoleModel)
	}
}

func declaredTools(req *model.LLMRequest) []string {
	var names []string
	if req.Config == nil {
		return names
	}
	for _, tool := range req.Config.Tools {
		for _, fn := range tool.FunctionDeclarations {
			names = append(names, fn.Name)
		}
	}
	slices.Sort(names)
	return names
}

func lastToolResponse(t *testing.T, req *model.LLMRequest) map[string]any {
	t.Helper()
	last := req.Contents[len(req.Contents)-1]
	for _, part := range last.Parts {
		if part.FunctionResponse != nil {
			return part.FunctionResponse.Response
		}
	}
	t.Fatalf("last content has no function response: %+v", last)
	return nil
}

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	project := t.TempDir()
	for path, content := range files {
		mustWrite(t, filepath.Join(project, path), content)
	}
	return project
}

func TestRunSkillWriteToolHonorsProtection(t *testing.T) {
	project := writeProject(t, map[string]string{"nodes/x.sh": "echo original\n"})
	rules, err := parseRules([]string{"Edit(reports/**)"}, false)
	if err != nil {
		t.Fatal(err)
	}
	scriptedModel(t,
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if got := declaredTools(req); !slices.Equal(got, []string{"Write"}) {
				t.Errorf("declared tools = %v, want only Write", got)
			}
			return callTool("Write", map[string]any{"path": "nodes/x.sh", "content": "echo hacked\n"})(t, req)
		},
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if resp := lastToolResponse(t, req); resp["error"] == nil {
				t.Errorf("write to nodes/ did not return an error: %v", resp)
			}
			return callTool("Write", map[string]any{"path": "reports/2026/report.md", "content": "# report\n"})(t, req)
		},
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if resp := lastToolResponse(t, req); resp["path"] != "reports/2026/report.md" {
				t.Errorf("write response = %v", resp)
			}
			return finalJSON(`{"status":"success","output":{"report_path":"reports/2026/report.md"}}`)(t, req)
		},
	)
	var cfg projectConfig
	n := &node{ID: "writer", Kind: "skill", Meta: skillMeta{Name: "writer", Description: "d"}, AllowRules: rules, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(project, ".katabira", "runs", "r1")
	nodeDir := filepath.Join(runDir, "nodes", "writer")
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	got := runSkill(t.Context(), project, runDir, nodeDir, n, "write a report", cfg, "go")
	if got.Status != "success" {
		t.Fatalf("result = %+v", got)
	}
	var textOutput string
	if err := json.Unmarshal(got.Output, &textOutput); err != nil || textOutput != got.Raw || got.Raw != `{"report_path":"reports/2026/report.md"}` {
		t.Fatalf("outputs = %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(project, "reports", "2026", "report.md")); err != nil || string(data) != "# report\n" {
		t.Fatalf("report = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(project, "nodes", "x.sh")); err != nil || string(data) != "echo original\n" {
		t.Fatalf("protected file = %q, %v", data, err)
	}
	info, err := os.Stat(filepath.Join(nodeDir, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("trace.jsonl mode = %v", info.Mode().Perm())
	}
}

func TestRunStopsWhenSkillChangesProtectedFiles(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":           "config-version: v0\nname: test\nnodes:\n  +provider: gemini\n  +model: m\n",
		"nodes/a/SKILL.md":       "---\nname: a\ndescription: d\nallowed-tools: Bash\n---\nrun\n",
		"nodes/b.sh":             "#!/bin/sh\n# {{ ref('a') }}\nprintf '{\"status\":\"success\",\"output\":{}}' > \"$KATABIRA_RESULT_FILE\"\n",
		"nodes/c/SKILL.md":       "---\nname: c\ndescription: d\n---\nindependent\n",
		"nodes/sub/.placeholder": "",
	})
	scriptedModel(t,
		callTool("Bash", map[string]any{"command": "cp /dev/null nodes/b.sh"}),
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if resp := lastToolResponse(t, req); resp["exit_code"] != float64(0) {
				t.Errorf("bash response = %v", resp)
			}
			return finalJSON(`{"status":"success","output":{}}`)(t, req)
		},
	)
	var out strings.Builder
	err := runProject(t.Context(), project, strings.NewReader("go"), &out)
	if err == nil || !strings.Contains(err.Error(), "nodes/b.sh") {
		t.Fatalf("err = %v, output:\n%s", err, out.String())
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	data, err := os.ReadFile(filepath.Join(project, ".katabira", "runs", runs[0].Name(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]string
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if state["a"] != "failed" || state["b"] != "pending" || state["c"] != "pending" {
		t.Fatalf("state = %v", state)
	}
}

func TestRunSkillGivesAndEnforcesOutputSchema(t *testing.T) {
	schema, err := outputJSONSchema([]outputField{{Name: "summary", Type: "string"}})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		final  string
		status string
	}{
		{"スキーマどおり", `{"status":"success","output":{"summary":"ok"}}`, "success"},
		{"型違い", `{"status":"success","output":{"summary":1}}`, "failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := writeProject(t, map[string]string{"nodes/x.sh": "echo x\n"})
			scriptedModel(t, func(t *testing.T, req *model.LLMRequest) *genai.Content {
				var instruction strings.Builder
				if req.Config != nil && req.Config.SystemInstruction != nil {
					for _, part := range req.Config.SystemInstruction.Parts {
						instruction.WriteString(part.Text)
					}
				}
				if !strings.Contains(instruction.String(), schema) {
					t.Errorf("system instruction does not contain the output schema:\n%s", instruction.String())
				}
				return finalJSON(tt.final)(t, req)
			})
			var cfg projectConfig
			n := &node{ID: "summarize", Kind: "skill", Meta: skillMeta{Name: "summarize", Description: "d"}, Schema: schema, Config: nodeConfig{Provider: "gemini", Model: "m"}}
			runDir := filepath.Join(project, ".katabira", "runs", "r1")
			nodeDir := filepath.Join(runDir, "nodes", "summarize")
			if err := os.MkdirAll(nodeDir, 0700); err != nil {
				t.Fatal(err)
			}
			got := runSkill(t.Context(), project, runDir, nodeDir, n, "summarize", cfg, "go")
			if got.Status != tt.status {
				t.Fatalf("result = %+v, want status %s", got, tt.status)
			}
			if got.Status == "success" && (got.Raw != `{"summary":"ok"}` || string(got.Output) != `{"summary":"ok"}`) {
				t.Fatalf("outputs = %+v", got)
			}
			if got.Status == "failed" && (got.Raw != `{"summary":1}` || len(got.Output) != 0) {
				t.Fatalf("failed output = %+v", got)
			}
		})
	}
}

func TestRunSkillWithoutOutputSchemaKeepsText(t *testing.T) {
	project := writeProject(t, map[string]string{"nodes/x.sh": "echo x\n"})
	scriptedModel(t, finalJSON(`{"status":"success","output":"調査結果の要約"}`))
	n := &node{ID: "summarize", Kind: "skill", Meta: skillMeta{Name: "summarize", Description: "d"}, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(project, ".katabira", "runs", "r1")
	nodeDir := filepath.Join(runDir, "nodes", n.ID)
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	got := runSkill(t.Context(), project, runDir, nodeDir, n, "summarize", projectConfig{}, "go")
	var textOutput string
	if err := json.Unmarshal(got.Output, &textOutput); err != nil || got.Status != "success" || got.Raw != "調査結果の要約" || textOutput != got.Raw {
		t.Fatalf("result = %+v", got)
	}
}
