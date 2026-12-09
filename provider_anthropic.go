package katabira

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/config"
	"github.com/anthropics/anthropic-sdk-go/option"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/anthropicmodel"
)

var anthropicRegistration = providerRegistration{
	name:    "anthropic",
	aliases: []string{"claude"},
	sampleEntry: `auth:
  type: api_key
  api_key: "{{ env('ANTHROPIC_API_KEY') }}"
`,
	build: newAnthropicProvider,
}

var (
	_ webSearcher = (*anthropicProvider)(nil)
	_ webFetcher  = (*anthropicProvider)(nil)
)

type anthropicAuth struct {
	Type             string `yaml:"type"`
	APIKey           string `yaml:"api_key"`
	Source           string `yaml:"source"`
	FederationRuleID string `yaml:"federation_rule_id"`
	OrganizationID   string `yaml:"organization_id"`
	ServiceAccountID string `yaml:"service_account_id"`
	WorkspaceID      string `yaml:"workspace_id"`
}

type anthropicSettings struct {
	Auth    anthropicAuth `yaml:"auth"`
	BaseURL string        `yaml:"base_url"`
}

// anthropicProvider authenticates with an API key, or with WIF when wif is set.
type anthropicProvider struct {
	apiKey  string
	baseURL string
	wif     *claudeWIFTokens
}

func newAnthropicProvider(_ context.Context, settings renderedSettings) (provider, error) {
	var s anthropicSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	switch s.Auth.Type {
	case "api_key":
		if s.Auth.APIKey == "" {
			return nil, fmt.Errorf("provider anthropic requires auth.api_key")
		}
		return &anthropicProvider{apiKey: s.Auth.APIKey, baseURL: s.BaseURL}, nil
	case "wif":
		if s.BaseURL != "" {
			return nil, fmt.Errorf("base_url is not supported with Claude WIF")
		}
		tokens, err := newClaudeWIFTokens(s.Auth)
		if err != nil {
			return nil, err
		}
		return &anthropicProvider{wif: tokens}, nil
	default:
		return nil, fmt.Errorf("provider anthropic supports auth.type api_key or wif")
	}
}

// Model returns a Claude model that uses the API key or WIF.
func (p *anthropicProvider) Model(ctx context.Context, name string) (model.LLM, error) {
	if p.wif != nil {
		return &claudeWIFModel{name: name, tokens: p.wif}, nil
	}
	return anthropicmodel.NewModel(ctx, name, anthropicmodel.ClientConfig{Backend: anthropicmodel.BackendAnthropic, APIKey: p.apiKey, BaseURL: p.baseURL})
}

// WebSearch asks modelName to use Claude's web search tool and returns its
// citations as sources. It returns an error when the tool was not used.
func (p *anthropicProvider) WebSearch(ctx context.Context, modelName, query string) (webResult, error) {
	return p.callWebTool(ctx, modelName,
		"Search the web for the following query and summarize the results with citations: "+query,
		[]anthropic.ToolUnionParam{{OfWebSearchTool20250305: &anthropic.WebSearchTool20250305Param{}}},
		"web_search_tool_result")
}

// WebFetch asks modelName to read rawURL with Claude's web fetch tool. When
// the answer has no citation, rawURL is the source.
func (p *anthropicProvider) WebFetch(ctx context.Context, modelName, rawURL string) (webResult, error) {
	result, err := p.callWebTool(ctx, modelName,
		"Fetch this URL and summarize the fetched page faithfully: "+rawURL,
		[]anthropic.ToolUnionParam{{OfWebFetchTool20250910: &anthropic.WebFetchTool20250910Param{}}},
		"web_fetch_tool_result")
	if err != nil {
		return webResult{}, err
	}
	if len(result.Sources) == 0 {
		result.Sources = []webSource{{URL: rawURL}}
	}
	return result, nil
}

func (p *anthropicProvider) callWebTool(ctx context.Context, modelName, prompt string, tools []anthropic.ToolUnionParam, usedType string) (webResult, error) {
	options := []option.RequestOption{}
	if p.wif != nil {
		token, err := p.wif.accessToken(ctx)
		if err != nil {
			return webResult{}, err
		}
		options = append(options, option.WithAuthToken(token), option.WithHeader("anthropic-beta", config.OAuthAPIBetaHeader))
	} else {
		options = append(options, option.WithAPIKey(p.apiKey))
	}
	if p.baseURL != "" {
		options = append(options, option.WithBaseURL(p.baseURL))
	}
	client := anthropic.NewClient(options...)
	message, err := client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(modelName),
		MaxTokens: 2048,
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(prompt))},
		Tools:     tools,
	})
	if err != nil {
		return webResult{}, err
	}
	var result webResult
	var text strings.Builder
	used := false
	for _, block := range message.Content {
		if block.Type == usedType {
			used = true
		}
		if block.Type != "text" {
			continue
		}
		value := block.AsText()
		text.WriteString(value.Text)
		for _, citation := range value.Citations {
			if citation.URL != "" {
				result.Sources = append(result.Sources, webSource{URL: citation.URL, Title: citation.Title})
			}
		}
	}
	if !used {
		return webResult{}, fmt.Errorf("the Claude model did not use its %s tool", usedType)
	}
	result.Content = text.String()
	return result, nil
}
