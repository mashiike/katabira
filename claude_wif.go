package main

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go/config"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/anthropicmodel"
)

const claudeWIFAudience = "https://api.anthropic.com"

// The ADK Anthropic adapter currently requires a static credential at construction.
// This wrapper obtains a fresh WIF access token before each model request, reusing
// it until shortly before expiry. The ADK adapter is created for each request.
type claudeWIFModel struct {
	name          string
	identityToken func(context.Context) (string, error)
	exchange      func(context.Context, string) (*config.Credentials, error)
	mu            sync.Mutex
	credentials   *config.Credentials

	// Only set by tests. Production requests always use Anthropic's default URL.
	baseURL    string
	httpClient *http.Client
}

func newClaudeWIFModel(modelName string) (model.LLM, error) {
	if strings.TrimSpace(os.Getenv("ANTHROPIC_WIF_SOURCE")) == "" {
		return nil, fmt.Errorf("ANTHROPIC_API_KEY or ANTHROPIC_WIF_SOURCE (aws, github, gcloud) is required for Claude")
	}
	if os.Getenv("ANTHROPIC_BASE_URL") != "" {
		return nil, fmt.Errorf("ANTHROPIC_BASE_URL is not supported with Claude WIF")
	}
	return newClaudeWIFModelFromProfile(modelName, profileAuth{
		Source:           os.Getenv("ANTHROPIC_WIF_SOURCE"),
		FederationRuleID: os.Getenv("ANTHROPIC_FEDERATION_RULE_ID"),
		OrganizationID:   os.Getenv("ANTHROPIC_ORGANIZATION_ID"),
		ServiceAccountID: os.Getenv("ANTHROPIC_SERVICE_ACCOUNT_ID"),
		WorkspaceID:      os.Getenv("ANTHROPIC_WORKSPACE_ID"),
	})
}

func newClaudeWIFModelFromProfile(modelName string, auth profileAuth) (model.LLM, error) {
	source := strings.ToLower(strings.TrimSpace(auth.Source))
	if source == "" {
		return nil, fmt.Errorf("Claude WIF requires auth.source (aws, github, gcloud)")
	}
	ruleID := strings.TrimSpace(auth.FederationRuleID)
	organizationID := strings.TrimSpace(auth.OrganizationID)
	if ruleID == "" || organizationID == "" {
		return nil, fmt.Errorf("Claude WIF requires auth.federation_rule_id and auth.organization_id")
	}
	identityToken, err := newClaudeIdentityTokenSource(source)
	if err != nil {
		return nil, err
	}
	params := config.FederationExchangeParams{
		FederationRuleID: ruleID,
		OrganizationID:   organizationID,
		ServiceAccountID: strings.TrimSpace(auth.ServiceAccountID),
		WorkspaceID:      strings.TrimSpace(auth.WorkspaceID),
	}
	return &claudeWIFModel{
		name:          modelName,
		identityToken: identityToken,
		exchange: func(ctx context.Context, assertion string) (*config.Credentials, error) {
			request := params
			request.Assertion = assertion
			return config.ExchangeFederationAssertion(ctx, request)
		},
	}, nil
}

func newClaudeIdentityTokenSource(source string) (func(context.Context) (string, error), error) {
	switch source {
	case "aws":
		return awsIdentityToken, nil
	case "github":
		requestURL := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL")
		requestToken := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
		if requestURL == "" || requestToken == "" {
			return nil, fmt.Errorf("GitHub WIF requires ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN (grant id-token: write)")
		}
		client := &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		return func(ctx context.Context) (string, error) {
			return githubIdentityToken(ctx, requestURL, requestToken, client)
		}, nil
	case "gcloud":
		return gcloudIdentityToken, nil
	default:
		return nil, fmt.Errorf("unsupported Claude WIF source %q (choose aws, github, or gcloud)", source)
	}
}

func awsIdentityToken(ctx context.Context) (string, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("load AWS credentials for Claude WIF: %w", err)
	}
	if cfg.Region == "" {
		return "", fmt.Errorf("AWS region is required for Claude WIF (set AWS_REGION or AWS_DEFAULT_REGION)")
	}
	result, err := sts.NewFromConfig(cfg).GetWebIdentityToken(ctx, &sts.GetWebIdentityTokenInput{
		Audience:         []string{claudeWIFAudience},
		SigningAlgorithm: aws.String("RS256"),
		DurationSeconds:  aws.Int32(900),
	})
	if err != nil {
		return "", fmt.Errorf("get AWS STS identity token: %w", err)
	}
	if result.WebIdentityToken == nil || *result.WebIdentityToken == "" {
		return "", fmt.Errorf("AWS STS returned an empty identity token")
	}
	return *result.WebIdentityToken, nil
}

func githubIdentityToken(ctx context.Context, rawURL, requestToken string, client *http.Client) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || (u.Hostname() != "actions.githubusercontent.com" && !strings.HasSuffix(u.Hostname(), ".actions.githubusercontent.com")) {
		return "", fmt.Errorf("invalid GitHub Actions OIDC request URL")
	}
	query := u.Query()
	query.Set("audience", claudeWIFAudience)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", fmt.Errorf("build GitHub Actions OIDC request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+requestToken)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request GitHub Actions identity token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub Actions identity token request failed: HTTP %d", resp.StatusCode)
	}
	var result struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode GitHub Actions identity token response: %w", err)
	}
	if result.Value == "" {
		return "", fmt.Errorf("GitHub Actions returned an empty identity token")
	}
	return result.Value, nil
}

func gcloudIdentityToken(ctx context.Context) (string, error) {
	output, err := exec.CommandContext(ctx, "gcloud", "auth", "print-identity-token", "--audiences="+claudeWIFAudience, "--include-email").Output()
	if err != nil {
		return "", fmt.Errorf("gcloud auth print-identity-token: %w", err)
	}
	token := strings.TrimSpace(string(output))
	if token == "" {
		return "", fmt.Errorf("gcloud returned an empty identity token")
	}
	return token, nil
}

func (m *claudeWIFModel) Name() string { return m.name }

func (m *claudeWIFModel) accessToken(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.credentials != nil && m.credentials.ExpiresAt != nil && time.Until(*m.credentials.ExpiresAt) > time.Minute {
		return m.credentials.AccessToken, nil
	}
	assertion, err := m.identityToken(ctx)
	if err != nil {
		return "", err
	}
	credentials, err := m.exchange(ctx, assertion)
	if err != nil {
		return "", fmt.Errorf("exchange Claude WIF identity token: %w", err)
	}
	if credentials == nil || credentials.AccessToken == "" {
		return "", fmt.Errorf("Claude WIF exchange returned no access token")
	}
	m.credentials = credentials
	return credentials.AccessToken, nil
}

func (m *claudeWIFModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		token, err := m.accessToken(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		backend, err := anthropicmodel.NewModel(ctx, m.name, anthropicmodel.ClientConfig{
			Backend:        anthropicmodel.BackendAnthropic,
			AuthToken:      token,
			BaseURL:        m.baseURL,
			HTTPClient:     m.httpClient,
			RequestOptions: []option.RequestOption{option.WithHeader("anthropic-beta", config.OAuthAPIBetaHeader)},
		})
		if err != nil {
			yield(nil, err)
			return
		}
		backend.GenerateContent(ctx, req, stream)(yield)
	}
}
