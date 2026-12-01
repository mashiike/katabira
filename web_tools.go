package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

type webSearchArgs struct {
	Query string `json:"query"`
}

type webFetchArgs struct {
	URL string `json:"url"`
}

type webSource struct {
	URL     string `json:"url,omitempty"`
	Title   string `json:"title,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

type webResult struct {
	Content string      `json:"content,omitempty"`
	Sources []webSource `json:"sources,omitempty"`
}

type webBackend struct {
	search func(context.Context, string) (webResult, error)
	fetch  func(context.Context, string) (webResult, error)
}

type webProviderSettings struct {
	APIKey     string
	BaseURL    string
	Region     string
	AWSProfile string
	WIF        *claudeWIFModel
}

func providerWebTools(ctx context.Context, provider, modelName string, search, fetch bool) ([]tool.Tool, error) {
	settings, err := loadWebProviderSettings(ctx, provider)
	if err != nil {
		return nil, err
	}
	var backend webBackend
	switch canonicalProvider(provider) {
	case "gemini":
		backend, err = newGeminiWebBackend(ctx, modelName, settings)
	case "anthropic":
		backend, err = newClaudeWebBackend(modelName, settings)
	case "openai":
		backend, err = newOpenAIWebBackend(modelName, settings)
	case "bedrock":
		backend, err = newBedrockWebBackend(ctx, settings)
	case "ollama":
		backend = webBackend{
			search: func(context.Context, string) (webResult, error) {
				return webResult{}, fmt.Errorf("WebSearch is not supported by Ollama")
			},
			fetch: fetchWeb,
		}
	default:
		return nil, fmt.Errorf("WebSearch/WebFetch are not supported by provider %q", provider)
	}
	if err != nil {
		return nil, err
	}
	var tools []tool.Tool
	if search {
		t, err := functiontool.New(functiontool.Config{
			Name:        "WebSearch",
			Description: "Search the public web for a query and return cited results using the selected provider.",
		}, func(ctx agent.Context, args webSearchArgs) (webResult, error) {
			if strings.TrimSpace(args.Query) == "" {
				return webResult{}, fmt.Errorf("query is empty")
			}
			return backend.search(ctx, args.Query)
		})
		if err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	if fetch {
		t, err := functiontool.New(functiontool.Config{
			Name:        "WebFetch",
			Description: "Fetch and read a public web URL using the selected provider.",
		}, func(ctx agent.Context, args webFetchArgs) (webResult, error) {
			if err := validateWebURL(args.URL); err != nil {
				return webResult{}, err
			}
			return backend.fetch(ctx, args.URL)
		})
		if err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	return tools, nil
}

func loadWebProviderSettings(ctx context.Context, provider string) (webProviderSettings, error) {
	provider = canonicalProvider(provider)
	var settings webProviderSettings
	if selected := profileFromContext(ctx); selected != nil {
		entry, err := selected.provider(provider)
		if err != nil {
			return settings, err
		}
		resolve := func(field, raw string) (string, error) {
			value, err := renderProfileValue(raw)
			if err != nil {
				return "", fmt.Errorf("profile %q provider %q field %s: %w", selected.Name, provider, field, err)
			}
			return value, nil
		}
		if settings.APIKey, err = resolve("auth.api_key", entry.Auth.APIKey); err != nil {
			return settings, err
		}
		if settings.BaseURL, err = resolve("base_url", entry.BaseURL); err != nil {
			return settings, err
		}
		if settings.Region, err = resolve("region", entry.Region); err != nil {
			return settings, err
		}
		if settings.AWSProfile, err = resolve("auth.profile", entry.Auth.Profile); err != nil {
			return settings, err
		}
		if provider == "anthropic" && entry.Auth.Type == "wif" {
			auth := entry.Auth
			for _, field := range []struct {
				name string
				raw  string
				dst  *string
			}{
				{"auth.source", entry.Auth.Source, &auth.Source},
				{"auth.federation_rule_id", entry.Auth.FederationRuleID, &auth.FederationRuleID},
				{"auth.organization_id", entry.Auth.OrganizationID, &auth.OrganizationID},
				{"auth.service_account_id", entry.Auth.ServiceAccountID, &auth.ServiceAccountID},
				{"auth.workspace_id", entry.Auth.WorkspaceID, &auth.WorkspaceID},
			} {
				if *field.dst, err = resolve(field.name, field.raw); err != nil {
					return settings, err
				}
			}
			llm, err := newClaudeWIFModelFromProfile("web-tool", auth)
			if err != nil {
				return settings, err
			}
			settings.WIF = llm.(*claudeWIFModel)
		}
		return settings, nil
	}
	switch provider {
	case "gemini":
		settings.APIKey = os.Getenv("GOOGLE_API_KEY")
	case "anthropic":
		settings.APIKey = os.Getenv("ANTHROPIC_API_KEY")
		if settings.APIKey == "" && os.Getenv("ANTHROPIC_WIF_SOURCE") != "" {
			llm, err := newClaudeWIFModel("web-tool")
			if err != nil {
				return settings, err
			}
			settings.WIF = llm.(*claudeWIFModel)
		}
	case "openai":
		settings.APIKey = os.Getenv("OPENAI_API_KEY")
	case "bedrock", "ollama":
	}
	return settings, nil
}
