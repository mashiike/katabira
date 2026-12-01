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
	if profile := profileFromContext(ctx); profile != nil {
		return profile.model(ctx, provider, modelName)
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
		if key != "" {
			return anthropicmodel.NewModel(ctx, modelName, anthropicmodel.ClientConfig{
				Backend: anthropicmodel.BackendAnthropic,
				APIKey:  key,
			})
		}
		return newClaudeWIFModel(modelName)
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
	case "bedrock":
		return newBedrockModel(ctx, modelName, "", "")
	default:
		return nil, fmt.Errorf("unsupported provider %q (choose gemini, claude, openai, ollama, or bedrock)", provider)
	}
}

func newProfileModel(ctx context.Context, provider, modelName string, auth profileAuth, authType, baseURL, region string, resolve func(string, string) (string, error)) (model.LLM, error) {
	apiKey := func() (string, error) {
		key, err := resolve("auth.api_key", auth.APIKey)
		if err != nil {
			return "", err
		}
		if key == "" {
			return "", fmt.Errorf("provider %q requires auth.api_key", provider)
		}
		return key, nil
	}
	switch provider {
	case "gemini":
		if authType != "api_key" {
			return nil, fmt.Errorf("provider %q requires auth.type: api_key", provider)
		}
		if baseURL != "" {
			return nil, fmt.Errorf("provider %q does not support base_url", provider)
		}
		key, err := apiKey()
		if err != nil {
			return nil, err
		}
		return gemini.NewModel(ctx, modelName, &genai.ClientConfig{APIKey: key})
	case "anthropic":
		switch authType {
		case "api_key":
			key, err := apiKey()
			if err != nil {
				return nil, err
			}
			return anthropicmodel.NewModel(ctx, modelName, anthropicmodel.ClientConfig{Backend: anthropicmodel.BackendAnthropic, APIKey: key, BaseURL: baseURL})
		case "wif":
			fields := []struct {
				name string
				raw  string
				dest *string
			}{
				{"auth.source", auth.Source, &auth.Source},
				{"auth.federation_rule_id", auth.FederationRuleID, &auth.FederationRuleID},
				{"auth.organization_id", auth.OrganizationID, &auth.OrganizationID},
				{"auth.service_account_id", auth.ServiceAccountID, &auth.ServiceAccountID},
				{"auth.workspace_id", auth.WorkspaceID, &auth.WorkspaceID},
			}
			for _, field := range fields {
				value, err := resolve(field.name, field.raw)
				if err != nil {
					return nil, err
				}
				*field.dest = value
			}
			if baseURL != "" {
				return nil, fmt.Errorf("Claude WIF does not support base_url")
			}
			return newClaudeWIFModelFromProfile(modelName, auth)
		default:
			return nil, fmt.Errorf("provider %q supports auth.type api_key or wif", provider)
		}
	case "openai":
		if authType != "api_key" {
			return nil, fmt.Errorf("provider %q requires auth.type: api_key", provider)
		}
		key, err := apiKey()
		if err != nil {
			return nil, err
		}
		return openaimodel.NewModel(ctx, modelName, &openaimodel.ClientConfig{APIKey: key, BaseURL: baseURL, API: openaimodel.APIResponses})
	case "ollama":
		if authType != "" && authType != "none" {
			return nil, fmt.Errorf("provider %q requires auth.type: none", provider)
		}
		if baseURL == "" {
			baseURL = "http://localhost:11434/v1"
		}
		return openaimodel.NewModel(ctx, modelName, &openaimodel.ClientConfig{APIKey: "ollama", BaseURL: baseURL, API: openaimodel.APIChatCompletions})
	case "bedrock":
		if authType != "aws" {
			return nil, fmt.Errorf("provider %q requires auth.type: aws", provider)
		}
		if baseURL != "" {
			return nil, fmt.Errorf("provider %q does not support base_url", provider)
		}
		awsProfile, err := resolve("auth.profile", auth.Profile)
		if err != nil {
			return nil, err
		}
		return newBedrockModel(ctx, modelName, region, awsProfile)
	default:
		return nil, fmt.Errorf("unsupported provider %q", provider)
	}
}
