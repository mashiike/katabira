package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
	"gopkg.in/yaml.v3"
)

func TestProviderSelection(t *testing.T) {
	for _, tt := range []struct {
		provider string
		key      string
	}{
		{"gemini", "GOOGLE_API_KEY"},
		{"claude", "ANTHROPIC_API_KEY"},
		{"openai", "OPENAI_API_KEY"},
	} {
		t.Run(tt.provider, func(t *testing.T) {
			t.Setenv(tt.key, "")
			if _, err := newModel(t.Context(), tt.provider, "test-model"); err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("missing credential error = %v", err)
			}
			t.Setenv(tt.key, "test-key")
			if _, err := newModel(t.Context(), tt.provider, "test-model"); err != nil {
				t.Fatalf("construct %s model: %v", tt.provider, err)
			}
		})
	}
}

func TestAgentSelectionOverridesProviderAndModelAsPair(t *testing.T) {
	var cfg projectConfig
	cfg.DefaultAgent.Provider = "gemini"
	cfg.DefaultAgent.Model = "gemini-model"
	var meta skillMeta
	provider, modelName, err := agentSelection(cfg, meta)
	if err != nil || provider != "gemini" || modelName != "gemini-model" {
		t.Fatalf("default selection: %q %q %v", provider, modelName, err)
	}
	meta.Agent.Provider = "claude"
	if _, _, err := agentSelection(cfg, meta); err == nil {
		t.Fatal("partial override was accepted")
	}
	meta.Agent.Model = "claude-model"
	provider, modelName, err = agentSelection(cfg, meta)
	if err != nil || provider != "claude" || modelName != "claude-model" {
		t.Fatalf("override selection: %q %q %v", provider, modelName, err)
	}
}

func TestOllamaUsesChatEndpointAndNeverForwardsOpenAIKey(t *testing.T) {
	var path, authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		authorization = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	t.Setenv("OPENAI_API_KEY", "must-not-be-forwarded")
	t.Setenv("OLLAMA_BASE_URL", server.URL+"/v1")
	llm, err := newModel(t.Context(), "ollama", "qwen3:1.7b")
	if err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}}
	for range llm.GenerateContent(t.Context(), req, false) {
	}
	if path != "/v1/chat/completions" || authorization != "Bearer ollama" {
		t.Fatalf("path=%q authorization=%q", path, authorization)
	}
}

func TestInitProviderChoice(t *testing.T) {
	for _, provider := range []string{"gemini", "claude", "openai", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			project := filepath.Join(t.TempDir(), "project")
			input := strings.NewReader("example\n" + provider + "\nmodel-id\n")
			if err := initProject(project, input, io.Discard); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(project, "katabira.yml"))
			if err != nil {
				t.Fatal(err)
			}
			var cfg projectConfig
			if err := yaml.Unmarshal(data, &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.DefaultAgent.Provider != provider || cfg.DefaultAgent.Model != "model-id" {
				t.Fatalf("config = %+v", cfg.DefaultAgent)
			}
		})
	}
}

func TestOllamaLive(t *testing.T) {
	if os.Getenv("KATABIRA_OLLAMA_LIVE") != "1" {
		t.Skip("set KATABIRA_OLLAMA_LIVE=1 to use the local Ollama server")
	}
	llm, err := newModel(t.Context(), "ollama", "qwen3:0.6b")
	if err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("Say hi in one word.", genai.RoleUser)}}
	var text string
	for response, err := range llm.GenerateContent(t.Context(), req, false) {
		if err != nil {
			t.Fatal(err)
		}
		if response.Content != nil {
			for _, part := range response.Content.Parts {
				text += part.Text
			}
		}
	}
	if strings.TrimSpace(text) == "" {
		t.Fatal("Ollama returned no text")
	}
}
