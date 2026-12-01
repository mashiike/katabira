package main

import (
	"context"
	"fmt"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

func newOpenAIWebBackend(modelName string, settings webProviderSettings) (webBackend, error) {
	if settings.APIKey == "" {
		return webBackend{}, fmt.Errorf("OPENAI_API_KEY is required for OpenAI WebSearch/WebFetch")
	}
	options := []option.RequestOption{option.WithAPIKey(settings.APIKey)}
	if settings.BaseURL != "" {
		options = append(options, option.WithBaseURL(settings.BaseURL))
	}
	client := openai.NewClient(options...)
	call := func(ctx context.Context, prompt, action, rawURL string) (webResult, error) {
		response, err := client.Responses.New(ctx, responses.ResponseNewParams{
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
	return webBackend{
		search: func(ctx context.Context, query string) (webResult, error) {
			return call(ctx, "Search the public web for this query and summarize results with citations: "+query, "search", "")
		},
		fetch: func(ctx context.Context, rawURL string) (webResult, error) {
			return call(ctx, "Open this exact URL using web_search, read the page, and summarize it faithfully: "+rawURL, "open_page", rawURL)
		},
	}, nil
}
