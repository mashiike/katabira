package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/anthropicmodel"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"
)

func agentSelection(cfg projectConfig, meta skillMeta) (string, string, error) {
	if (meta.Agent.Provider == "") != (meta.Agent.Model == "") {
		return "", "", fmt.Errorf("agent override must specify provider and model together")
	}
	if meta.Agent.Provider != "" {
		return meta.Agent.Provider, meta.Agent.Model, nil
	}
	if cfg.DefaultAgent.Provider == "" || cfg.DefaultAgent.Model == "" {
		return "", "", fmt.Errorf("default_agent requires provider and model")
	}
	return cfg.DefaultAgent.Provider, cfg.DefaultAgent.Model, nil
}

func newModel(ctx context.Context, provider, modelName string) (model.LLM, error) {
	if modelName == "" {
		return nil, fmt.Errorf("agent model is required")
	}
	switch strings.ToLower(provider) {
	case "gemini", "google":
		key := os.Getenv("GOOGLE_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("GOOGLE_API_KEY is required for Gemini")
		}
		return gemini.NewModel(ctx, modelName, &genai.ClientConfig{APIKey: key})
	case "claude", "anthropic":
		key := os.Getenv("ANTHROPIC_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("ANTHROPIC_API_KEY is required for Claude")
		}
		return anthropicmodel.NewModel(ctx, modelName, anthropicmodel.ClientConfig{
			Backend: anthropicmodel.BackendAnthropic,
			APIKey:  key,
		})
	case "openai":
		key := os.Getenv("OPENAI_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("OPENAI_API_KEY is required for OpenAI")
		}
		return openaimodel.NewModel(ctx, modelName, &openaimodel.ClientConfig{
			APIKey: key,
			API:    openaimodel.APIResponses,
		})
	case "ollama":
		baseURL := strings.TrimSpace(os.Getenv("OLLAMA_BASE_URL"))
		if baseURL == "" {
			baseURL = "http://localhost:11434/v1"
		}
		return openaimodel.NewModel(ctx, modelName, &openaimodel.ClientConfig{
			APIKey:  "ollama", // Ollama ignores it; never forward OPENAI_API_KEY.
			BaseURL: baseURL,
			API:     openaimodel.APIChatCompletions,
		})
	default:
		return nil, fmt.Errorf("unsupported provider %q (choose gemini, claude, openai, or ollama)", provider)
	}
}
