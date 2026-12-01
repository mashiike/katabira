package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/bedrock"
	"github.com/anthropics/anthropic-sdk-go/option"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/anthropicmodel"
)

func newBedrockModel(ctx context.Context, modelName, region, profile string) (model.LLM, error) {
	var options []func(*awsconfig.LoadOptions) error
	if region = strings.TrimSpace(region); region != "" {
		options = append(options, awsconfig.WithRegion(region))
	}
	if profile = strings.TrimSpace(profile); profile != "" {
		options = append(options, awsconfig.WithSharedConfigProfile(profile))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load AWS config for Bedrock: %w", err)
	}
	if cfg.Region == "" {
		return nil, fmt.Errorf("AWS region is required for Bedrock (set region in profiles.yml or AWS_REGION)")
	}
	// ADK's Anthropic adapter currently requires a first-party credential at
	// construction. Bedrock middleware replaces this placeholder Authorization
	// header with SigV4 or an AWS bearer token before sending the request.
	return anthropicmodel.NewModel(ctx, modelName, anthropicmodel.ClientConfig{
		Backend:        anthropicmodel.BackendAnthropic,
		AuthToken:      "bedrock-placeholder",
		RequestOptions: []option.RequestOption{bedrock.WithConfig(cfg)},
	})
}
