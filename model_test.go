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
	"time"

	"github.com/anthropics/anthropic-sdk-go/config"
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
			if tt.provider == "claude" {
				t.Setenv("ANTHROPIC_WIF_SOURCE", "")
			}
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

func TestClaudeWIFSelectionAndCredentialPrecedence(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_WIF_SOURCE", "github")
	t.Setenv("ANTHROPIC_FEDERATION_RULE_ID", "fdrl_test")
	t.Setenv("ANTHROPIC_ORGANIZATION_ID", "org_test")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "https://pipelines.actions.githubusercontent.com/token")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "request-token")
	llm, err := newModel(t.Context(), "claude", "test-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := llm.(*claudeWIFModel); !ok {
		t.Fatalf("model type = %T, want WIF wrapper", llm)
	}
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	llm, err = newModel(t.Context(), "claude", "test-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := llm.(*claudeWIFModel); ok {
		t.Fatal("API key did not take precedence over WIF")
	}
}

func TestClaudeWIFRefreshesExpiredAccessToken(t *testing.T) {
	var identityCalls, exchanges int
	m := &claudeWIFModel{
		name: "test-model",
		identityToken: func(context.Context) (string, error) {
			identityCalls++
			return "assertion", nil
		},
		exchange: func(_ context.Context, assertion string) (*config.Credentials, error) {
			if assertion != "assertion" {
				t.Fatalf("assertion = %q", assertion)
			}
			exchanges++
			expiry := time.Now().Add(5 * time.Minute)
			return &config.Credentials{AccessToken: "access-token", ExpiresAt: &expiry}, nil
		},
	}
	for range 2 {
		if _, err := m.accessToken(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if identityCalls != 1 || exchanges != 1 {
		t.Fatalf("before expiry: identity calls=%d exchanges=%d", identityCalls, exchanges)
	}
	expiry := time.Now().Add(30 * time.Second)
	m.credentials.ExpiresAt = &expiry
	if _, err := m.accessToken(t.Context()); err != nil {
		t.Fatal(err)
	}
	if identityCalls != 2 || exchanges != 2 {
		t.Fatalf("after expiry: identity calls=%d exchanges=%d", identityCalls, exchanges)
	}
}

func TestGitHubIdentityTokenRequest(t *testing.T) {
	var audience, authorization string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		audience = r.URL.Query().Get("audience")
		authorization = r.Header.Get("Authorization")
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"value":"github-jwt"}`)), Header: make(http.Header)}, nil
	})}
	token, err := githubIdentityToken(t.Context(), "https://pipelines.actions.githubusercontent.com/token?x=y", "request-token", client)
	if err != nil {
		t.Fatal(err)
	}
	if token != "github-jwt" || audience != claudeWIFAudience || authorization != "Bearer request-token" {
		t.Fatalf("token=%q audience=%q authorization=%q", token, audience, authorization)
	}
	if _, err := githubIdentityToken(t.Context(), "https://attacker.example/token", "request-token", client); err == nil {
		t.Fatal("untrusted GitHub OIDC URL was accepted")
	}
}

func TestAWSIdentityTokenRequest(t *testing.T) {
	var audience, algorithm string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		audience = r.Form.Get("Audience.member.1")
		algorithm = r.Form.Get("SigningAlgorithm")
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, `<GetWebIdentityTokenResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetWebIdentityTokenResult><WebIdentityToken>aws-jwt</WebIdentityToken></GetWebIdentityTokenResult></GetWebIdentityTokenResponse>`)
	}))
	defer server.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ENDPOINT_URL_STS", server.URL)
	token, err := awsIdentityToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if token != "aws-jwt" || audience != claudeWIFAudience || algorithm != "RS256" {
		t.Fatalf("token=%q audience=%q algorithm=%q", token, audience, algorithm)
	}
}

func TestGcloudIdentityTokenCommand(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf 'gcloud-jwt\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	token, err := gcloudIdentityToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if token != "gcloud-jwt" {
		t.Fatalf("token = %q", token)
	}
}

func TestClaudeWIFRequestUsesOAuthBearerHeader(t *testing.T) {
	var authorization, beta, apiKey string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		beta = r.Header.Get("anthropic-beta")
		apiKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_test","type":"message","role":"assistant","model":"test-model","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()
	expiry := time.Now().Add(5 * time.Minute)
	m := &claudeWIFModel{
		name:          "test-model",
		identityToken: func(context.Context) (string, error) { return "assertion", nil },
		exchange: func(context.Context, string) (*config.Credentials, error) {
			return &config.Credentials{AccessToken: "access-token", ExpiresAt: &expiry}, nil
		},
		baseURL:    server.URL,
		httpClient: server.Client(),
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}}
	var output string
	for response, err := range m.GenerateContent(t.Context(), req, false) {
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range response.Content.Parts {
			output += part.Text
		}
	}
	if output != "hello" || authorization != "Bearer access-token" || !strings.Contains(beta, config.OAuthAPIBetaHeader) || apiKey != "" {
		t.Fatalf("output=%q authorization=%q beta=%q x-api-key=%q", output, authorization, beta, apiKey)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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
