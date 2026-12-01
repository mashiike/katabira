package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestLoadSelectedProfileAndAlternateFile(t *testing.T) {
	project := t.TempDir()
	projectFile := filepath.Join(project, "profiles.yml")
	otherFile := filepath.Join(t.TempDir(), "profiles.yml")
	if err := os.WriteFile(projectFile, []byte("profiles:\n  main:\n    providers:\n      ollama: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherFile, []byte("profiles:\n  staging:\n    providers:\n      anthropic:\n        auth:\n          type: wif\n          source: github\n"), 0600); err != nil {
		t.Fatal(err)
	}
	selected, err := loadSelectedProfile(project, "", "", "main")
	if err != nil || selected.Name != "main" || selected.Path != projectFile {
		t.Fatalf("project profile = %+v, %v", selected, err)
	}
	selected, err = loadSelectedProfile(project, otherFile, "staging", "main")
	if err != nil || selected.Name != "staging" || selected.Path != otherFile {
		t.Fatalf("alternate profile = %+v, %v", selected, err)
	}
	selected, err = loadSelectedProfile(project, filepath.Dir(otherFile), "staging", "main")
	if err != nil || selected.Path != otherFile {
		t.Fatalf("alternate profile directory = %+v, %v", selected, err)
	}
	if _, err := loadSelectedProfile(project, otherFile, "missing", "main"); err == nil {
		t.Fatal("missing profile was accepted")
	}
	if _, err := loadSelectedProfile(project, filepath.Join(project, "missing.yml"), "", ""); err == nil {
		t.Fatal("missing explicit file was accepted")
	}
}

func TestProfileResolvesOnlySelectedProvider(t *testing.T) {
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	t.Setenv("KATABIRA_TEST_OPENAI_KEY", "profile-key")
	t.Setenv("OPENAI_API_KEY", "ambient-key")
	selected := &selectedProfile{Name: "main", Config: executionProfile{Providers: map[string]providerProfile{
		"openai": {
			Auth:    profileAuth{Type: "api_key", APIKey: "{{ env('KATABIRA_TEST_OPENAI_KEY') }}"},
			BaseURL: server.URL,
		},
		"anthropic": {Auth: profileAuth{Type: "api_key", APIKey: "{{ env('UNSET_KATABIRA_TEST_KEY') }}"}},
	}}}
	ctx := withSelectedProfile(t.Context(), selected)
	llm, err := newModel(ctx, "openai", "test-model")
	if err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}}
	for range llm.GenerateContent(ctx, req, false) {
	}
	if authorization != "Bearer profile-key" {
		t.Fatalf("authorization = %q", authorization)
	}
	if _, err := newModel(ctx, "claude", "test-model"); err == nil || !strings.Contains(err.Error(), "UNSET_KATABIRA_TEST_KEY") {
		t.Fatalf("missing selected provider key: %v", err)
	}
}

func TestProfileWIFOverridesAmbientAPIKey(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "ambient-key")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "https://pipelines.actions.githubusercontent.com/token")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "request-token")
	selected := &selectedProfile{Name: "main", Config: executionProfile{Providers: map[string]providerProfile{
		"anthropic": {Auth: profileAuth{Type: "wif", Source: "github", FederationRuleID: "fdrl_test", OrganizationID: "org_test"}},
	}}}
	llm, err := newModel(withSelectedProfile(context.Background(), selected), "claude", "test-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := llm.(*claudeWIFModel); !ok {
		t.Fatalf("model type = %T, want WIF", llm)
	}
}

func TestInitCreatesProfileWithoutSecrets(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("example\nclaude\nmodel-id\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(project, "profiles.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "{{ env('ANTHROPIC_API_KEY') }}") {
		t.Fatalf("profile does not use env template: %s", data)
	}
	configData, err := os.ReadFile(filepath.Join(project, "katabira.yml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseProjectConfig(configData)
	if err != nil || cfg.DefaultProfile != "main" {
		t.Fatalf("default profile = %q, %v", cfg.DefaultProfile, err)
	}
	if _, err := os.Stat(filepath.Join(project, ".katabira")); !os.IsNotExist(err) {
		t.Fatalf(".katabira exists after init: %v", err)
	}
}

func TestRunUsesAlternateProfilesFile(t *testing.T) {
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, "nodes"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "katabira.yml"), []byte("name: test\ndefault_profile: main\ndefault_agent:\n  provider: gemini\n  model: unused\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "nodes", "only.sh"), []byte("#!/bin/sh\nprintf '{\"status\":\"success\",\"output\":{}}' > \"$KATABIRA_RESULT_FILE\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(t.TempDir(), "profiles.yml")
	if err := os.WriteFile(otherFile, []byte("profiles:\n  staging:\n    providers:\n      ollama: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if err := runProjectWithOptions(t.Context(), project, strings.NewReader("request"), &output, "", otherFile, "staging"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "only: success") {
		t.Fatalf("run output = %q", output.String())
	}
}
