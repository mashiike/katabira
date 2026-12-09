package katabira

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/openaimodel"
)

var ollamaRegistration = providerRegistration{
	name: "ollama",
	sampleEntry: `auth:
  type: none
base_url: "{{ env('OLLAMA_BASE_URL', 'http://localhost:11434/v1') }}"
`,
	build: newOllamaProvider,
}

type ollamaSettings struct {
	Auth struct {
		Type string `yaml:"type"`
	} `yaml:"auth"`
	BaseURL string `yaml:"base_url"`
}

type ollamaProvider struct {
	baseURL string
}

func newOllamaProvider(_ context.Context, settings renderedSettings) (provider, error) {
	var s ollamaSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Auth.Type != "" && s.Auth.Type != "none" {
		return nil, fmt.Errorf("provider ollama requires auth.type: none")
	}
	baseURL := strings.TrimSpace(s.BaseURL)
	if baseURL == "" {
		baseURL = "http://localhost:11434/v1"
	}
	return &ollamaProvider{baseURL: baseURL}, nil
}

// Model returns a model served by Ollama's OpenAI-compatible chat API.
func (p *ollamaProvider) Model(ctx context.Context, name string) (model.LLM, error) {
	return openaimodel.NewModel(ctx, name, &openaimodel.ClientConfig{
		APIKey:  "ollama", // Ollama ignores it; never forward OPENAI_API_KEY.
		BaseURL: p.baseURL,
		API:     openaimodel.APIChatCompletions,
	})
}
