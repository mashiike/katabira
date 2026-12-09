package katabira

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/bedrock"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/anthropicmodel"
)

var bedrockRegistration = providerRegistration{
	name: "bedrock",
	sampleEntry: `auth:
  type: aws
`,
	build: newBedrockProvider,
}

var _ webSearcher = (*bedrockProvider)(nil)

type bedrockSettings struct {
	Auth struct {
		Type    string `yaml:"type"`
		Profile string `yaml:"profile"`
	} `yaml:"auth"`
	Region string `yaml:"region"`
}

type agentCoreWebSearcher interface {
	InvokeWebSearch(context.Context, *bedrockagentcore.InvokeWebSearchInput, ...func(*bedrockagentcore.Options)) (*bedrockagentcore.InvokeWebSearchOutput, error)
}

// bedrockProvider runs Claude models on Amazon Bedrock and searches the web
// with AgentCore. WebFetch uses fetchWeb.
type bedrockProvider struct {
	cfg       aws.Config
	agentCore agentCoreWebSearcher
}

func newBedrockProvider(ctx context.Context, settings renderedSettings) (provider, error) {
	var s bedrockSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Auth.Type != "aws" {
		return nil, fmt.Errorf("provider bedrock requires auth.type: aws")
	}
	var options []func(*awsconfig.LoadOptions) error
	if region := strings.TrimSpace(s.Region); region != "" {
		options = append(options, awsconfig.WithRegion(region))
	}
	if profile := strings.TrimSpace(s.Auth.Profile); profile != "" {
		options = append(options, awsconfig.WithSharedConfigProfile(profile))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load AWS config for Bedrock: %w", err)
	}
	if cfg.Region == "" {
		return nil, fmt.Errorf("AWS region is required for Bedrock (set region in profiles.yml or AWS_REGION)")
	}
	return &bedrockProvider{cfg: cfg, agentCore: bedrockagentcore.NewFromConfig(cfg)}, nil
}

// Model returns a Claude model on Amazon Bedrock signed with the AWS config.
func (p *bedrockProvider) Model(ctx context.Context, name string) (model.LLM, error) {
	// ADK's Anthropic adapter currently requires a first-party credential at
	// construction. Bedrock middleware replaces this placeholder Authorization
	// header with SigV4 or an AWS bearer token before sending the request.
	return anthropicmodel.NewModel(ctx, name, anthropicmodel.ClientConfig{
		Backend:        anthropicmodel.BackendAnthropic,
		AuthToken:      "bedrock-placeholder",
		RequestOptions: []option.RequestOption{bedrock.WithConfig(p.cfg)},
	})
}

// WebSearch searches with AgentCore. Queries over 200 characters are rejected.
func (p *bedrockProvider) WebSearch(ctx context.Context, _ string, query string) (webResult, error) {
	query = strings.TrimSpace(query)
	if len([]rune(query)) > 200 {
		return webResult{}, fmt.Errorf("AgentCore WebSearch query exceeds 200 characters")
	}
	output, err := p.agentCore.InvokeWebSearch(ctx, &bedrockagentcore.InvokeWebSearchInput{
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
}
