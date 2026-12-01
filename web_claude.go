package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/config"
	"github.com/anthropics/anthropic-sdk-go/option"
)

func newClaudeWebBackend(modelName string, settings webProviderSettings) (webBackend, error) {
	if settings.APIKey == "" && settings.WIF == nil {
		return webBackend{}, fmt.Errorf("Claude WebSearch/WebFetch requires an API key or WIF")
	}
	call := func(ctx context.Context, prompt string, tools []anthropic.ToolUnionParam, usedType string) (webResult, error) {
		options := []option.RequestOption{}
		if settings.WIF != nil {
			token, err := settings.WIF.accessToken(ctx)
			if err != nil {
				return webResult{}, err
			}
			options = append(options, option.WithAuthToken(token), option.WithHeader("anthropic-beta", config.OAuthAPIBetaHeader))
		} else {
			options = append(options, option.WithAPIKey(settings.APIKey))
		}
		if settings.BaseURL != "" {
			options = append(options, option.WithBaseURL(settings.BaseURL))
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
			return webResult{}, fmt.Errorf("Claude did not use its %s tool", usedType)
		}
		result.Content = text.String()
		return result, nil
	}
	return webBackend{
		search: func(ctx context.Context, query string) (webResult, error) {
			return call(ctx,
				"Search the web for the following query and summarize the results with citations: "+query,
				[]anthropic.ToolUnionParam{{OfWebSearchTool20250305: &anthropic.WebSearchTool20250305Param{}}},
				"web_search_tool_result")
		},
		fetch: func(ctx context.Context, rawURL string) (webResult, error) {
			result, err := call(ctx,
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
		},
	}, nil
}
