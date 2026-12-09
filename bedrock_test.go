package katabira

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestBedrockModelSignsRequestWithAWSConfig(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_REGION", "us-west-2")
	t.Setenv("ANTHROPIC_API_KEY", "must-not-be-used")
	var requestURL, requestPath, authorization, apiKey string
	var requestBody map[string]any
	oldTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requestURL = r.URL.String()
		requestPath = r.URL.Path
		authorization = r.Header.Get("Authorization")
		apiKey = r.Header.Get("x-api-key")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if err := json.Unmarshal(body, &requestBody); err != nil {
			t.Error(err)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"msg_test","type":"message","role":"assistant","model":"us.anthropic.claude-sonnet-4-5-20250929-v1:0","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`)),
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	name := "us.anthropic.claude-sonnet-4-5-20250929-v1:0"
	p, err := providerFromYAML(t, "bedrock", "auth: {type: aws}\n")
	if err != nil {
		t.Fatal(err)
	}
	llm, err := p.Model(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}}
	var output string
	for response, err := range llm.GenerateContent(t.Context(), req, false) {
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range response.Content.Parts {
			output += part.Text
		}
	}
	if output != "hello" || requestPath != "/model/"+name+"/invoke" || !strings.Contains(requestURL, "bedrock-runtime.us-west-2.amazonaws.com") {
		t.Fatalf("output=%q requestURL=%q requestPath=%q", output, requestURL, requestPath)
	}
	if !strings.HasPrefix(authorization, "AWS4-HMAC-SHA256 ") || apiKey != "" || strings.Contains(authorization, "bedrock-placeholder") {
		t.Fatalf("authorization=%q x-api-key=%q", authorization, apiKey)
	}
	if requestBody["anthropic_version"] == nil || requestBody["model"] != nil {
		t.Fatalf("request body = %v", requestBody)
	}
}

func TestBedrockProfileSelectsAWSAuth(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_REGION", "us-west-2")
	p, err := providerFromYAML(t, "bedrock", "auth: {type: aws}\nregion: \"{{ env('BEDROCK_TEST_REGION', 'us-east-1') }}\"\n")
	if err != nil {
		t.Fatal(err)
	}
	bedrock, ok := p.(*bedrockProvider)
	if !ok {
		t.Fatalf("provider = %T, want *bedrockProvider", p)
	}
	if bedrock.cfg.Region != "us-east-1" {
		t.Fatalf("region = %q", bedrock.cfg.Region)
	}
	if _, err := providerFromYAML(t, "bedrock", "auth: {type: api_key}\nregion: us-east-1\n"); err == nil || !strings.Contains(err.Error(), "auth.type: aws") {
		t.Fatalf("invalid Bedrock auth error = %v", err)
	}
}
