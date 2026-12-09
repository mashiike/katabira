package katabira

import (
	"context"
	"fmt"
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

// webTools builds the WebSearch and WebFetch tools for a node. A provider
// without webSearcher gets a WebSearch tool that reports it is unsupported, and
// one without webFetcher reads pages with fetchWeb.
func webTools(p provider, providerName, modelName string, search, fetch bool) ([]tool.Tool, error) {
	searchWeb := func(context.Context, string) (webResult, error) {
		return webResult{}, fmt.Errorf("WebSearch is not supported by provider %q", providerName)
	}
	if searcher, ok := p.(webSearcher); ok {
		searchWeb = func(ctx context.Context, query string) (webResult, error) {
			return searcher.WebSearch(ctx, modelName, query)
		}
	}
	fetchPage := fetchWeb
	if fetcher, ok := p.(webFetcher); ok {
		fetchPage = func(ctx context.Context, rawURL string) (webResult, error) {
			return fetcher.WebFetch(ctx, modelName, rawURL)
		}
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
			return searchWeb(ctx, args.Query)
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
			return fetchPage(ctx, args.URL)
		})
		if err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	return tools, nil
}
