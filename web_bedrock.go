package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
)

type agentCoreWebSearcher interface {
	InvokeWebSearch(context.Context, *bedrockagentcore.InvokeWebSearchInput, ...func(*bedrockagentcore.Options)) (*bedrockagentcore.InvokeWebSearchOutput, error)
}

func newBedrockWebBackend(ctx context.Context, settings webProviderSettings) (webBackend, error) {
	var options []func(*awsconfig.LoadOptions) error
	if settings.Region != "" {
		options = append(options, awsconfig.WithRegion(settings.Region))
	}
	if settings.AWSProfile != "" {
		options = append(options, awsconfig.WithSharedConfigProfile(settings.AWSProfile))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return webBackend{}, fmt.Errorf("load AWS config for AgentCore WebSearch: %w", err)
	}
	if cfg.Region == "" {
		return webBackend{}, fmt.Errorf("AWS region is required for AgentCore WebSearch")
	}
	return bedrockWebBackend(bedrockagentcore.NewFromConfig(cfg)), nil
}

func bedrockWebBackend(client agentCoreWebSearcher) webBackend {
	return webBackend{
		search: func(ctx context.Context, query string) (webResult, error) {
			query = strings.TrimSpace(query)
			if len([]rune(query)) > 200 {
				return webResult{}, fmt.Errorf("AgentCore WebSearch query exceeds 200 characters")
			}
			output, err := client.InvokeWebSearch(ctx, &bedrockagentcore.InvokeWebSearchInput{
				SearchQuery: aws.String(query),
				WebSearchId: aws.String("web-search.v1"),
				MaxResults:  aws.Int32(10),
			})
			if err != nil {
				return webResult{}, err
			}
			result := webResult{Sources: make([]webSource, 0, len(output.Results))}
			var content strings.Builder
			for _, item := range output.Results {
				source := webSource{
					URL:     aws.ToString(item.Url),
					Title:   aws.ToString(item.Title),
					Snippet: aws.ToString(item.Text),
				}
				result.Sources = append(result.Sources, source)
				fmt.Fprintf(&content, "%s\n%s\n%s\n\n", source.Title, source.URL, source.Snippet)
			}
			result.Content = strings.TrimSpace(content.String())
			return result, nil
		},
		fetch: fetchWeb,
	}
}
