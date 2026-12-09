package katabira

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"
)

var geminiRegistration = providerRegistration{
	name:    "gemini",
	aliases: []string{"google"},
	sampleEntry: `auth:
  type: api_key
  api_key: "{{ env('GOOGLE_API_KEY') }}"
`,
	build: newGeminiProvider,
}

var (
	_ webSearcher = (*geminiProvider)(nil)
	_ webFetcher  = (*geminiProvider)(nil)
)

type geminiSettings struct {
	Auth struct {
		Type   string `yaml:"type"`
		APIKey string `yaml:"api_key"`
	} `yaml:"auth"`
}

type geminiProvider struct {
	apiKey string
	client *genai.Client
}

func newGeminiProvider(ctx context.Context, settings renderedSettings) (provider, error) {
	var s geminiSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Auth.Type != "api_key" {
		return nil, fmt.Errorf("provider gemini requires auth.type: api_key")
	}
	if s.Auth.APIKey == "" {
		return nil, fmt.Errorf("provider gemini requires auth.api_key")
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{APIKey: s.Auth.APIKey})
	if err != nil {
		return nil, err
	}
	return &geminiProvider{apiKey: s.Auth.APIKey, client: client}, nil
}

// Model returns a Gemini model that uses the API key.
func (p *geminiProvider) Model(ctx context.Context, name string) (model.LLM, error) {
	return gemini.NewModel(ctx, name, &genai.ClientConfig{APIKey: p.apiKey})
}

// WebSearch asks modelName to answer with Google Search grounding and returns
// the grounding chunks as sources.
func (p *geminiProvider) WebSearch(ctx context.Context, modelName, query string) (webResult, error) {
	response, err := p.client.Models.GenerateContent(ctx, modelName,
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
}

// WebFetch asks modelName to read rawURL with URL context. It returns an error
// when Gemini retrieved no URL.
func (p *geminiProvider) WebFetch(ctx context.Context, modelName, rawURL string) (webResult, error) {
	response, err := p.client.Models.GenerateContent(ctx, modelName,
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
		return webResult{}, fmt.Errorf("the Gemini URL context did not retrieve %s", rawURL)
	}
	return result, nil
}
