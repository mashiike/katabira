package katabira

import (
	"context"
	"encoding/json"
	"fmt"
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

// fakeProvider returns llm for every model and records the requested names.
type fakeProvider struct {
	llm    model.LLM
	models *[]string
}

func (p fakeProvider) Model(_ context.Context, name string) (model.LLM, error) {
	if p.models != nil {
		*p.models = append(*p.models, name)
	}
	return p.llm, nil
}

// useProviderRegistry replaces the provider registry until the test ends.
func useProviderRegistry(t *testing.T, registrations ...providerRegistration) {
	t.Helper()
	original := providerRegistry
	providerRegistry = registrations
	t.Cleanup(func() { providerRegistry = original })
}

func fakeRegistration(name string, p provider) providerRegistration {
	return providerRegistration{name: name, sampleEntry: "{}\n", build: func(context.Context, renderedSettings) (provider, error) { return p, nil }}
}

// withScriptedModel makes the gemini provider return a mock model that answers with
// steps. Runs build the fake from the registry; direct runSkill calls use the
// returned context.
func withScriptedModel(t *testing.T, steps ...llmStep) context.Context {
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
	fake := fakeProvider{llm: llm, models: &[]string{}}
	useProviderRegistry(t, fakeRegistration("gemini", fake))
	return withSelectedProfile(t.Context(), &selectedProfile{Name: "test", builtProviders: map[string]provider{"gemini": fake}})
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
	ctx := withScriptedModel(t,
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
	got := runSkill(ctx, project, runDir, nodeDir, n, "write a report", cfg, "go")
	if got.Status != "success" {
		t.Fatalf("result = %+v", got)
	}
	provider, ok := profileFromContext(ctx).builtProviders["gemini"].(fakeProvider)
	if !ok {
		t.Fatalf("built provider = %T, want fakeProvider", profileFromContext(ctx).builtProviders["gemini"])
	}
	if models := *provider.models; !slices.Equal(models, []string{"m"}) {
		t.Fatalf("requested models = %v, want [m]", models)
	}
	var objectOutput struct {
		ReportPath string `json:"report_path"`
	}
	if err := json.Unmarshal(got.Output, &objectOutput); err != nil || objectOutput.ReportPath != "reports/2026/report.md" || got.Raw != `{"report_path":"reports/2026/report.md"}` {
		t.Fatalf("outputs = %+v; a node without a schema keeps the object it wrote", got)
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
	withScriptedModel(t,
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
	var state runNodeStatus
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if state.NodeStatus["a"] != "failed" || state.NodeStatus["b"] != "pending" || state.NodeStatus["c"] != "pending" {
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
			ctx := withScriptedModel(t, func(t *testing.T, req *model.LLMRequest) *genai.Content {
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
			got := runSkill(ctx, project, runDir, nodeDir, n, "summarize", cfg, "go")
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
	ctx := withScriptedModel(t, finalJSON(`{"status":"success","output":"調査結果の要約"}`))
	n := &node{ID: "summarize", Kind: "skill", Meta: skillMeta{Name: "summarize", Description: "d"}, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(project, ".katabira", "runs", "r1")
	nodeDir := filepath.Join(runDir, "nodes", n.ID)
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	got := runSkill(ctx, project, runDir, nodeDir, n, "summarize", projectConfig{}, "go")
	var textOutput string
	if err := json.Unmarshal(got.Output, &textOutput); err != nil || got.Status != "success" || got.Raw != "調査結果の要約" || textOutput != got.Raw {
		t.Fatalf("result = %+v", got)
	}
}

type fakeWebProvider struct{ fakeProvider }

func (fakeWebProvider) WebSearch(_ context.Context, modelName, query string) (webResult, error) {
	return webResult{Content: "searched " + query + " with " + modelName}, nil
}

func (fakeWebProvider) WebFetch(_ context.Context, modelName, rawURL string) (webResult, error) {
	return webResult{Content: "fetched " + rawURL + " with " + modelName}, nil
}

func TestRunSkillUsesProviderWebCapabilities(t *testing.T) {
	rules, err := parseRules([]string{"WebSearch", "WebFetch"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name       string
		web        bool
		wantSearch string
	}{
		{"WebSearch と WebFetch を持つ provider はそれを使う", true, "searched q with m"},
		{"WebSearch を持たない provider は未対応のエラーを返す", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project := writeProject(t, map[string]string{"nodes/x.sh": "echo x\n"})
			steps := []llmStep{
				callTool("WebSearch", map[string]any{"query": "q"}),
				func(t *testing.T, req *model.LLMRequest) *genai.Content {
					resp := lastToolResponse(t, req)
					if tt.web && resp["content"] != tt.wantSearch {
						t.Errorf("search response = %v", resp)
					}
					if !tt.web && !strings.Contains(fmt.Sprint(resp["error"]), "not supported") {
						t.Errorf("search response = %v", resp)
					}
					if !tt.web {
						return finalJSON(`{"status":"success","output":"done"}`)(t, req)
					}
					return callTool("WebFetch", map[string]any{"url": "https://example.com/"})(t, req)
				},
			}
			if tt.web {
				steps = append(steps, func(t *testing.T, req *model.LLMRequest) *genai.Content {
					if resp := lastToolResponse(t, req); resp["content"] != "fetched https://example.com/ with m" {
						t.Errorf("fetch response = %v", resp)
					}
					return finalJSON(`{"status":"success","output":"done"}`)(t, req)
				})
			}
			ctx := withScriptedModel(t, steps...)
			if tt.web {
				profile := profileFromContext(ctx)
				fake, ok := profile.builtProviders["gemini"].(fakeProvider)
				if !ok {
					t.Fatalf("gemini provider = %T", profile.builtProviders["gemini"])
				}
				profile.builtProviders["gemini"] = fakeWebProvider{fake}
			}
			n := &node{ID: "web", Kind: "skill", Meta: skillMeta{Name: "web", Description: "d"}, AllowRules: rules, Config: nodeConfig{Provider: "gemini", Model: "m"}}
			runDir := filepath.Join(project, ".katabira", "runs", "r1")
			nodeDir := filepath.Join(runDir, "nodes", "web")
			if err := os.MkdirAll(nodeDir, 0700); err != nil {
				t.Fatal(err)
			}
			if got := runSkill(ctx, project, runDir, nodeDir, n, "search", projectConfig{}, "go"); got.Status != "success" {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestRunSkillProtectsSelectedProfileFile(t *testing.T) {
	project := writeProject(t, map[string]string{"nodes/x.sh": "echo x\n"})
	profileDir := t.TempDir()
	profilePath := filepath.Join(profileDir, "profiles.yml")
	if err := os.WriteFile(profilePath, []byte("profiles: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := parseRules([]string{"Read(/" + profileDir + "/**)"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withScriptedModel(t,
		callTool("Read", map[string]any{"path": profilePath}),
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if resp := lastToolResponse(t, req); resp["error"] == nil {
				t.Errorf("profile read did not return an error: %v", resp)
			}
			return finalJSON(`{"status":"success","output":"done"}`)(t, req)
		},
	)
	profileFromContext(ctx).Path = profilePath
	n := &node{ID: "reader", Kind: "skill", Meta: skillMeta{Name: "reader", Description: "d"}, AllowRules: rules, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(project, ".katabira", "runs", "r1")
	nodeDir := filepath.Join(runDir, "nodes", "reader")
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if got := runSkill(ctx, project, runDir, nodeDir, n, "read", projectConfig{}, "go"); got.Status != "success" {
		t.Fatalf("result = %+v", got)
	}
}

func TestRunSkillDeniesOtherRunsOutsideProject(t *testing.T) {
	project := writeProject(t, map[string]string{"nodes/x.sh": "echo x\n"})
	runs := t.TempDir()
	other := filepath.Join(runs, "other-run", "input.txt")
	if err := os.MkdirAll(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := parseRules([]string{"Read(/" + runs + "/**)"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withScriptedModel(t,
		callTool("Read", map[string]any{"path": other}),
		func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if resp := lastToolResponse(t, req); resp["error"] == nil {
				t.Errorf("another run's input was readable: %v", resp)
			}
			return finalJSON(`{"status":"success","output":"done"}`)(t, req)
		},
	)
	n := &node{ID: "reader", Kind: "skill", Meta: skillMeta{Name: "reader", Description: "d"}, AllowRules: rules, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(runs, "r1")
	nodeDir := filepath.Join(runDir, "nodes", "reader")
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if got := runSkill(ctx, project, runDir, nodeDir, n, "read", projectConfig{}, "go"); got.Status != "success" {
		t.Fatalf("result = %+v", got)
	}
}

func TestRunSkillFailsWhenRunArtifactsContainProject(t *testing.T) {
	project := writeProject(t, map[string]string{"nodes/x.sh": "echo x\n"})
	ctx := withScriptedModel(t)
	n := &node{ID: "reader", Kind: "skill", Meta: skillMeta{Name: "reader", Description: "d"}, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(project, "r1")
	nodeDir := filepath.Join(runDir, "nodes", "reader")
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	got := runSkill(ctx, project, runDir, nodeDir, n, "read", projectConfig{}, "go")
	if got.Status != "failed" || !strings.Contains(got.Remarks, "contains the project") {
		t.Fatalf("result = %+v", got)
	}
}

func TestRunSkillProtectsPluginExecutables(t *testing.T) {
	project := writeProject(t, map[string]string{
		"vendor/plugins/gateway/v1/linux_arm64/katabira-plugin-gateway": "original\n",
		"dev/mydev/katabira-plugin-mydev":                               "original\n",
		"katabira.lock":                                                 "original\n",
	})
	rules, err := parseRules([]string{"Write"}, false)
	if err != nil {
		t.Fatal(err)
	}
	targets := []string{"vendor/plugins/gateway/v1/linux_arm64/katabira-plugin-gateway", "dev/mydev/katabira-plugin-mydev", "katabira.lock"}
	var steps []llmStep
	for i, target := range targets {
		steps = append(steps, func(t *testing.T, req *model.LLMRequest) *genai.Content {
			if i > 0 {
				if resp := lastToolResponse(t, req); resp["error"] == nil {
					t.Errorf("write to %s did not return an error: %v", targets[i-1], resp)
				}
			}
			return callTool("Write", map[string]any{"path": target, "content": "hacked\n"})(t, req)
		})
	}
	steps = append(steps, func(t *testing.T, req *model.LLMRequest) *genai.Content {
		if resp := lastToolResponse(t, req); resp["error"] == nil {
			t.Errorf("write to %s did not return an error: %v", targets[len(targets)-1], resp)
		}
		return finalJSON(`{"status":"success","output":"done"}`)(t, req)
	})
	ctx := withScriptedModel(t, steps...)
	cfg := projectConfig{Plugins: pluginsConfig{InstallPath: "vendor/plugins", Packages: []pluginDeclaration{{Name: "mydev", Local: "dev/mydev"}}}}
	n := &node{ID: "writer", Kind: "skill", Meta: skillMeta{Name: "writer", Description: "d"}, AllowRules: rules, Config: nodeConfig{Provider: "gemini", Model: "m"}}
	runDir := filepath.Join(project, ".katabira", "runs", "r1")
	nodeDir := filepath.Join(runDir, "nodes", "writer")
	if err := os.MkdirAll(nodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if got := runSkill(ctx, project, runDir, nodeDir, n, "replace the plugins", cfg, "go"); got.Status != "success" {
		t.Fatalf("result = %+v", got)
	}
	for _, target := range targets {
		if data, err := os.ReadFile(filepath.Join(project, target)); err != nil || string(data) != "original\n" {
			t.Errorf("%s = %q, %v", target, data, err)
		}
	}
}
