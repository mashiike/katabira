package katabira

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
)

func TestClaudeWIFRefreshesExpiredAccessToken(t *testing.T) {
	var identityCalls, exchanges int
	m := &claudeWIFTokens{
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
		name: "test-model",
		tokens: &claudeWIFTokens{
			identityToken: func(context.Context) (string, error) { return "assertion", nil },
			exchange: func(context.Context, string) (*config.Credentials, error) {
				return &config.Credentials{AccessToken: "access-token", ExpiresAt: &expiry}, nil
			},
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

func builtinProfileModel(t *testing.T, providerName, modelName string) (model.LLM, error) {
	t.Helper()
	profile, err := builtinProfile()
	if err != nil {
		t.Fatal(err)
	}
	if err := profile.buildProviders(t.Context(), []string{providerName}); err != nil {
		return nil, err
	}
	p, err := profile.builtProvider(providerName)
	if err != nil {
		return nil, err
	}
	return p.Model(t.Context(), modelName)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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
	llm, err := builtinProfileModel(t, "ollama", "qwen3:1.7b")
	if err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}}
	var callErr error
	for _, err := range llm.GenerateContent(t.Context(), req, false) {
		callErr = err
	}
	if callErr == nil {
		t.Fatal("the call succeeded, but the test server answers with an error status")
	}
	if path != "/v1/chat/completions" || authorization != "Bearer ollama" {
		t.Fatalf("path=%q authorization=%q", path, authorization)
	}
}

func TestInitProviderChoice(t *testing.T) {
	for _, provider := range []string{"gemini", "google", "claude", "anthropic", "openai", "ollama", "bedrock"} {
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
			cfg, err := parseProjectConfig(data)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Nodes.config.Provider != provider || cfg.Nodes.config.Model != "model-id" {
				t.Fatalf("config = %+v", cfg.Nodes.config)
			}
		})
	}
}

func TestInitDefaultModelAndUnsupportedProvider(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if err := initProject(project, strings.NewReader("example\ngoogle\n\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(project, "katabira.yml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseProjectConfig(data)
	if err != nil || cfg.Nodes.config.Model != "gemini-flash-latest" {
		t.Fatalf("model = %q, %v", cfg.Nodes.config.Model, err)
	}
	other := filepath.Join(t.TempDir(), "other")
	if err := initProject(other, strings.NewReader("example\nmistral\nm\n"), io.Discard); err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("unsupported provider error = %v", err)
	}
}

func TestOllamaLive(t *testing.T) {
	if os.Getenv("KATABIRA_OLLAMA_LIVE") != "1" {
		t.Skip("set KATABIRA_OLLAMA_LIVE=1 to use the local Ollama server")
	}
	llm, err := builtinProfileModel(t, "ollama", "qwen3:0.6b")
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
