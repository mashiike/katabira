package katabira

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore/types"
)

func TestWebToolPermissionRules(t *testing.T) {
	for _, name := range []string{"WebSearch", "WebFetch"} {
		if _, err := parseRule(name, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := parseRule(name+"(example.com)", false); err == nil {
			t.Fatalf("%s accepted a path pattern", name)
		}
	}
	policy := newPolicyFixture(t, "WebFetch", nil).policy
	if !policy.hasTool("WebFetch") || policy.hasTool("WebSearch") {
		t.Fatal("WebFetch permission unexpectedly enabled WebSearch")
	}
	tools, err := webTools(&ollamaProvider{}, "ollama", "unused", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name() != "WebFetch" {
		t.Fatalf("registered tools = %v", tools)
	}
}

type fakeAgentCoreSearch struct {
	input *bedrockagentcore.InvokeWebSearchInput
}

func (f *fakeAgentCoreSearch) InvokeWebSearch(_ context.Context, input *bedrockagentcore.InvokeWebSearchInput, _ ...func(*bedrockagentcore.Options)) (*bedrockagentcore.InvokeWebSearchOutput, error) {
	f.input = input
	return &bedrockagentcore.InvokeWebSearchOutput{Results: []types.WebSearchResult{{
		Title: aws.String("Example"), Url: aws.String("https://example.com"), Text: aws.String("Description"),
	}}}, nil
}

func TestAgentCoreWebSearch(t *testing.T) {
	fake := &fakeAgentCoreSearch{}
	bedrock := &bedrockProvider{agentCore: fake}
	result, err := bedrock.WebSearch(context.Background(), "unused", "query")
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(fake.input.WebSearchId) != "web-search.v1" || aws.ToString(fake.input.SearchQuery) != "query" {
		t.Fatalf("request = %+v", fake.input)
	}
	if len(result.Sources) != 1 || result.Sources[0].URL != "https://example.com" || !strings.Contains(result.Content, "Description") {
		t.Fatalf("result = %+v", result)
	}
	if _, err := bedrock.WebSearch(context.Background(), "unused", strings.Repeat("x", 201)); err == nil {
		t.Fatal("expected overlong query rejection")
	}
}

func TestWebFetchRejectsPrivateAddressesAndExtractsHTML(t *testing.T) {
	for _, raw := range []string{"http://localhost/", "http://127.0.0.1/", "http://[::1]/", "http://169.254.169.254/", "file:///etc/passwd",
		"http://100.100.100.200/", "http://198.18.0.1/", "http://[64:ff9b::a9fe:a9fe]/", "http://[2002:a00:1::]/", "http://[::a00:1]/"} {
		if err := validateWebURL(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if publicIP(netip.MustParseAddr("10.0.0.1")) || !publicIP(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public IP detection failed")
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body:       io.NopCloser(strings.NewReader("<html><head><title>Page title</title><script>secret</script></head><body><h1>Heading</h1><p>Text</p></body></html>")),
			Request:    req,
		}, nil
	})}
	result, err := fetchWebWithClient(context.Background(), "https://example.com/page", client)
	if err != nil {
		t.Fatal(err)
	}
	if result.Sources[0].Title != "Page title" || !strings.Contains(result.Content, "Heading") || strings.Contains(result.Content, "secret") {
		t.Fatalf("result = %+v", result)
	}
}
