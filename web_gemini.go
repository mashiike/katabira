package main

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/genai"
)

func newGeminiWebBackend(ctx context.Context, modelName string, settings webProviderSettings) (webBackend, error) {
	if settings.APIKey == "" {
		return webBackend{}, fmt.Errorf("GOOGLE_API_KEY is required for Gemini WebSearch/WebFetch")
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{APIKey: settings.APIKey})
	if err != nil {
		return webBackend{}, err
	}
	return webBackend{
		search: func(ctx context.Context, query string) (webResult, error) {
			response, err := client.Models.GenerateContent(ctx, modelName,
				genai.Text("Search the web for: "+query+". Return a concise factual summary with source URLs."),
				&genai.GenerateContentConfig{Tools: []*genai.Tool{{GoogleSearch: &genai.GoogleSearch{}}}})
			if err != nil {
				return webResult{}, err
			}
			result := webResult{Content: response.Text()}
			for _, candidate := range response.Candidates {
				if candidate.GroundingMetadata == nil {
					continue
				}
				for _, chunk := range candidate.GroundingMetadata.GroundingChunks {
					if chunk.Web != nil && chunk.Web.URI != "" {
						result.Sources = append(result.Sources, webSource{URL: chunk.Web.URI, Title: chunk.Web.Title})
					}
				}
			}
			return result, nil
		},
		fetch: func(ctx context.Context, rawURL string) (webResult, error) {
			response, err := client.Models.GenerateContent(ctx, modelName,
				genai.Text("Read the content at "+rawURL+" and summarize it faithfully. Include the source URL."),
				&genai.GenerateContentConfig{Tools: []*genai.Tool{{URLContext: &genai.URLContext{}}}})
			if err != nil {
				return webResult{}, err
			}
			result := webResult{Content: response.Text()}
			for _, candidate := range response.Candidates {
				if candidate.URLContextMetadata == nil {
					continue
				}
				for _, meta := range candidate.URLContextMetadata.URLMetadata {
					if meta.RetrievedURL != "" && strings.Contains(string(meta.URLRetrievalStatus), "SUCCESS") {
						result.Sources = append(result.Sources, webSource{URL: meta.RetrievedURL})
					}
				}
			}
			if len(result.Sources) == 0 {
				return webResult{}, fmt.Errorf("Gemini URL context did not retrieve %s", rawURL)
			}
			return result, nil
		},
	}, nil
}
