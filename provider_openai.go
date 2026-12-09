package katabira

import (
	"context"
	"fmt"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/openaimodel"
)

var openAIRegistration = providerRegistration{
	name: "openai",
	sampleEntry: `auth:
  type: api_key
  api_key: "{{ env('OPENAI_API_KEY') }}"
`,
	build: newOpenAIProvider,
}

var (
	_ webSearcher = (*openAIProvider)(nil)
	_ webFetcher  = (*openAIProvider)(nil)
)

type openAISettings struct {
	Auth struct {
		Type   string `yaml:"type"`
		APIKey string `yaml:"api_key"`
	} `yaml:"auth"`
	BaseURL string `yaml:"base_url"`
}

type openAIProvider struct {
	apiKey  string
	baseURL string
	client  openai.Client
}

func newOpenAIProvider(_ context.Context, settings renderedSettings) (provider, error) {
	var s openAISettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Auth.Type != "api_key" {
		return nil, fmt.Errorf("provider openai requires auth.type: api_key")
	}
	if s.Auth.APIKey == "" {
		return nil, fmt.Errorf("provider openai requires auth.api_key")
	}
	options := []option.RequestOption{option.WithAPIKey(s.Auth.APIKey)}
	if s.BaseURL != "" {
		options = append(options, option.WithBaseURL(s.BaseURL))
	}
	return &openAIProvider{apiKey: s.Auth.APIKey, baseURL: s.BaseURL, client: openai.NewClient(options...)}, nil
}

// Model returns an OpenAI model that uses the Responses API.
func (p *openAIProvider) Model(ctx context.Context, name string) (model.LLM, error) {
	return openaimodel.NewModel(ctx, name, &openaimodel.ClientConfig{APIKey: p.apiKey, BaseURL: p.baseURL, API: openaimodel.APIResponses})
}

// WebSearch asks modelName to search with the web_search tool. It returns an
// error when the model did not run a search action.
func (p *openAIProvider) WebSearch(ctx context.Context, modelName, query string) (webResult, error) {
	return p.callWithWebSearchTool(ctx, modelName, "Search the public web for this query and summarize results with citations: "+query, "search", "")
}

// WebFetch asks modelName to open rawURL with the web_search tool. It returns an
// error when the model did not run an open_page action.
func (p *openAIProvider) WebFetch(ctx context.Context, modelName, rawURL string) (webResult, error) {
	return p.callWithWebSearchTool(ctx, modelName, "Open this exact URL using web_search, read the page, and summarize it faithfully: "+rawURL, "open_page", rawURL)
}

func (p *openAIProvider) callWithWebSearchTool(ctx context.Context, modelName, prompt, action, rawURL string) (webResult, error) {
	response, err := p.client.Responses.New(ctx, responses.ResponseNewParams{
		Model: shared.ResponsesModel(modelName),
		Input: responses.ResponseNewParamsInputUnion{OfString: param.NewOpt(prompt)},
		Tools: []responses.ToolUnionParam{{OfWebSearch: &responses.WebSearchToolParam{Type: "web_search"}}},
		Store: param.NewOpt(false),
	})
	if err != nil {
		return webResult{}, err
	}
	result := webResult{Content: response.OutputText()}
	used := false
	for _, item := range response.Output {
		if item.Type == "web_search_call" && (action == "" || item.Action.Type == action) {
			used = true
		}
		for _, content := range item.Content {
			for _, citation := range content.Annotations {
				if citation.Type == "url_citation" && citation.URL != "" {
					result.Sources = append(result.Sources, webSource{URL: citation.URL, Title: citation.Title})
				}
			}
		}
	}
	if !used {
		return webResult{}, fmt.Errorf("OpenAI did not use web_search action %q", action)
	}
	if rawURL != "" && len(result.Sources) == 0 {
		result.Sources = []webSource{{URL: rawURL}}
	}
	return result, nil
}
