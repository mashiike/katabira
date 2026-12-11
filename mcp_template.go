package katabira

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

type ssmParameterGetter interface {
	GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

type mcpStringResolver struct {
	ctx     context.Context
	getter  ssmParameterGetter
	gcp     *gcpSecretResolver
	cache   map[string]string
	secrets []string
}

func (r *mcpStringResolver) gcpSecret(name string) (string, error) {
	if r.gcp == nil {
		r.gcp = &gcpSecretResolver{}
	}
	value, err := r.gcp.get(r.ctx, name)
	if err == nil {
		r.secrets = append(r.secrets, value)
	}
	return value, err
}

func (r *mcpStringResolver) awsSSM(name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("aws_ssm requires a parameter name")
	}
	if value, ok := r.cache[name]; ok {
		return value, nil
	}
	if r.getter == nil {
		cfg, err := awsconfig.LoadDefaultConfig(r.ctx)
		if err != nil {
			return "", fmt.Errorf("aws_ssm(%q): load AWS configuration: %w", name, err)
		}
		if cfg.Region == "" {
			return "", fmt.Errorf("aws_ssm(%q): AWS region is required", name)
		}
		r.getter = ssm.NewFromConfig(cfg)
	}
	decrypt := true
	output, err := r.getter.GetParameter(r.ctx, &ssm.GetParameterInput{Name: &name, WithDecryption: &decrypt})
	if err != nil {
		return "", fmt.Errorf("aws_ssm(%q): %w", name, err)
	}
	if output.Parameter == nil || output.Parameter.Value == nil {
		return "", fmt.Errorf("aws_ssm(%q): parameter has no value", name)
	}
	if r.cache == nil {
		r.cache = make(map[string]string)
	}
	r.cache[name] = *output.Parameter.Value
	r.secrets = append(r.secrets, *output.Parameter.Value)
	return *output.Parameter.Value, nil
}

func (r *mcpStringResolver) render(source string) (string, error) {
	var calls callErrors
	env := func(name string, fallback ...string) (string, error) {
		value, err := templateEnv(name, fallback...)
		if err == nil {
			if _, present := os.LookupEnv(name); present {
				r.secrets = append(r.secrets, value)
			}
		} else {
			calls = append(calls, err)
		}
		return value, err
	}
	return calls.check(renderTemplate(source, map[string]any{
		"env":        env,
		"aws_ssm":    calls.record(r.awsSSM),
		"gcp_secret": calls.record(r.gcpSecret),
	}, false))
}

func (r *mcpStringResolver) redact(text string) string {
	for _, secret := range r.secrets {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
		encoded, _ := json.Marshal(secret)
		if len(encoded) >= 2 {
			text = strings.ReplaceAll(text, string(encoded[1:len(encoded)-1]), "[REDACTED]")
		}
	}
	return text
}

func (r *mcpStringResolver) server(source mcpServer) (mcpServer, error) {
	var err error
	server := source
	server.Args = slices.Clone(source.Args)
	server.Command, err = r.render(source.Command)
	if err != nil {
		return mcpServer{}, fmt.Errorf("command: %w", err)
	}
	for i, arg := range source.Args {
		server.Args[i], err = r.render(arg)
		if err != nil {
			return mcpServer{}, fmt.Errorf("args[%d]: %w", i, err)
		}
	}
	server.Env = make(map[string]string, len(source.Env))
	for key, value := range source.Env {
		if key == "" || strings.ContainsRune(key, '=') {
			return mcpServer{}, fmt.Errorf("invalid env name %q", key)
		}
		server.Env[key], err = r.render(value)
		if err != nil {
			return mcpServer{}, fmt.Errorf("env %q: %w", key, err)
		}
	}
	server.URL, err = r.render(source.URL)
	if err != nil {
		return mcpServer{}, fmt.Errorf("url: %w", err)
	}
	server.Headers = make(map[string]string, len(source.Headers))
	for key, value := range source.Headers {
		server.Headers[key], err = r.render(value)
		if err != nil {
			return mcpServer{}, fmt.Errorf("header %q: %w", key, err)
		}
	}
	if server.transport() == "stdio" && strings.ContainsRune(server.Command, os.PathSeparator) && !filepath.IsAbs(server.Command) {
		server.Command = filepath.Join(server.Origin, server.Command)
	}
	if server.transport() == "http" {
		parsed, err := url.Parse(server.URL)
		if err != nil || parsed.Host == "" {
			return mcpServer{}, fmt.Errorf("url must use HTTPS or loopback HTTP")
		}
		validScheme := parsed.Scheme == "https" || (parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname()))
		if !validScheme {
			return mcpServer{}, fmt.Errorf("url must use HTTPS or loopback HTTP")
		}
	}
	return server, nil
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
