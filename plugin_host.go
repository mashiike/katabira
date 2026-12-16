package katabira

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/mashiike/katabira/pkg/katabiraplugin"
	"google.golang.org/adk/v2/model"
)

// pluginLaunch is what katabira needs to start the declared plugins of a
// project: the project, its plugins section, and whether the caller is serve,
// which refuses local plugins.
type pluginLaunch struct {
	project string
	plugins pluginsConfig
	serving bool
}

// registration returns a provider registration that starts the plugin named
// name, or false when the project declares no such plugin.
func (l pluginLaunch) registration(name string) (providerRegistration, bool) {
	p, ok := l.plugins.lookup(name)
	if !ok {
		return providerRegistration{}, false
	}
	return providerRegistration{
		name: p.Name,
		build: func(ctx context.Context, settings renderedSettings) (provider, error) {
			return l.start(ctx, p, settings)
		},
	}, true
}

// verifiedExecutable returns the path of the plugin's executable after
// checking that deps installed it as katabira.lock records, or, for a local
// plugin, that the caller may run one; it logs a warning for a local plugin.
func (l pluginLaunch) verifiedExecutable(p pluginDeclaration) (string, error) {
	if p.isLocal() {
		if l.serving {
			return "", fmt.Errorf("plugin %s is local (%s); serve runs only plugins installed by katabira deps", p.Name, p.Local)
		}
		path := filepath.Join(l.project, filepath.FromSlash(p.Local), p.executableName())
		slog.Warn("starting a local plugin without verification", "plugin", p.Name, "path", path)
		return path, checkRegularExecutable(l.project, path, p)
	}
	lock, err := readPluginLock(l.project)
	if errors.Is(err, errPluginLockMissing) {
		return "", fmt.Errorf("plugin %s is not installed; run katabira deps", p.Name)
	}
	if err != nil {
		return "", err
	}
	want, err := l.plugins.declarationHash()
	if err != nil {
		return "", err
	}
	if lock.DeclarationHash != want {
		return "", fmt.Errorf("katabira.lock does not match the plugins in katabira.yml; run katabira deps")
	}
	locked, ok := lock.lookup(p.Name)
	if !ok || locked.Source != p.Source || locked.Version != p.Version {
		return "", fmt.Errorf("katabira.lock has no %s %s; run katabira deps", p.Name, p.Version)
	}
	platform := currentPlatform()
	if _, ok := locked.Assets[platform]; !ok {
		return "", fmt.Errorf("plugin %s %s has no release asset for %s", p.Name, p.Version, platform)
	}
	dir := pluginExecutableDirectory(l.project, l.plugins.installPath(), p.Name, p.Version, platform)
	installed, err := installedAsLocked(dir, p, locked, platform)
	if err != nil {
		return "", err
	}
	if !installed {
		return "", fmt.Errorf("plugin %s %s for %s is not installed as katabira.lock records; run katabira deps --platform %s", p.Name, p.Version, platform, platform)
	}
	path := filepath.Join(dir, p.executableName())
	if err := checkRegularExecutable(l.project, path, p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("plugin %s %s is not installed for %s; run katabira deps --platform %s", p.Name, p.Version, platform, platform)
		}
		return "", err
	}
	return path, nil
}

// checkRegularExecutable accepts path only when it is an executable regular
// file reached from project without following a symbolic link below the
// project directory.
func checkRegularExecutable(project, path string, p pluginDeclaration) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("plugin %s: %w", p.Name, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("plugin %s: %s is not an executable regular file", p.Name, path)
	}
	rel, err := filepath.Rel(project, path)
	if err != nil {
		return err
	}
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != filepath.Join(resolvedProject, rel) {
		return fmt.Errorf("plugin %s: %s goes through a symbolic link", p.Name, path)
	}
	return nil
}

// start launches the plugin, checks that it serves a provider, and sends it
// its profiles.yml entry. The plugin gets only the environment variables that
// Skill-node Bash gets by default, so credentials reach it only through
// settings.
func (l pluginLaunch) start(ctx context.Context, p pluginDeclaration, settings renderedSettings) (provider, error) {
	path, err := l.verifiedExecutable(p)
	if err != nil {
		return nil, err
	}
	settingsJSON, err := settings.encodeJSON()
	if err != nil {
		return nil, fmt.Errorf("plugin %s settings: %w", p.Name, err)
	}
	cmd := exec.Command(path)
	cmd.Dir = l.project
	cmd.Env = bashProcessEnv(nil, os.Environ())
	client := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig:  katabiraplugin.Handshake,
		Plugins:          plugin.PluginSet{katabiraplugin.ProviderPluginKind: &katabiraplugin.ProviderPlugin{}},
		Cmd:              cmd,
		SkipHostEnv:      true,
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		Managed:          true,
		Logger:           hclog.New(&hclog.LoggerOptions{Name: "plugin." + p.Name, Output: os.Stderr, JSONFormat: true, Level: hclog.Warn}),
	})
	started := false
	defer func() {
		if !started {
			client.Kill()
		}
	}()
	rpcClient, err := client.Client()
	if err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Name, err)
	}
	raw, err := rpcClient.Dispense(katabiraplugin.ProviderPluginKind)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", p.Name, err)
	}
	providerClient, ok := raw.(*katabiraplugin.ProviderConnection)
	if !ok {
		return nil, fmt.Errorf("plugin %s: unexpected client %T", p.Name, raw)
	}
	caps, err := providerClient.Configure(ctx, settingsJSON)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", p.Name, err)
	}
	started = true
	base := &pluginProvider{name: p.Name, client: client, provider: providerClient}
	switch {
	case caps.WebSearch && caps.WebFetch:
		return struct {
			*pluginProvider
			pluginWebSearch
			pluginWebFetch
		}{base, pluginWebSearch{base}, pluginWebFetch{base}}, nil
	case caps.WebSearch:
		return struct {
			*pluginProvider
			pluginWebSearch
		}{base, pluginWebSearch{base}}, nil
	case caps.WebFetch:
		return struct {
			*pluginProvider
			pluginWebFetch
		}{base, pluginWebFetch{base}}, nil
	}
	return base, nil
}

// pluginProvider is a provider served by a running plugin process. Close
// stops the process.
type pluginProvider struct {
	name     string
	client   *plugin.Client
	provider *katabiraplugin.ProviderConnection
}

func (p *pluginProvider) Model(_ context.Context, name string) (model.LLM, error) {
	return &pluginModel{name: name, plugin: p}, nil
}

func (p *pluginProvider) Close() error {
	p.client.Kill()
	return nil
}

type pluginWebSearch struct{ p *pluginProvider }

func (s pluginWebSearch) WebSearch(ctx context.Context, modelName, query string) (webResult, error) {
	result, err := s.p.provider.WebSearch(ctx, modelName, query)
	return toWebResult(result), err
}

type pluginWebFetch struct{ p *pluginProvider }

func (f pluginWebFetch) WebFetch(ctx context.Context, modelName, rawURL string) (webResult, error) {
	result, err := f.p.provider.WebFetch(ctx, modelName, rawURL)
	return toWebResult(result), err
}

func toWebResult(result katabiraplugin.WebResult) webResult {
	out := webResult{Content: result.Content}
	for _, s := range result.Sources {
		out.Sources = append(out.Sources, webSource{URL: s.URL, Title: s.Title})
	}
	return out
}

// pluginModel is one model of a plugin provider, as ADK's model.LLM.
type pluginModel struct {
	name   string
	plugin *pluginProvider
}

func (m *pluginModel) Name() string {
	return m.name
}

func (*pluginModel) Capabilities() model.Capabilities {
	return model.Capabilities{}
}

func (m *pluginModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	if m.plugin.client.Exited() {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(nil, fmt.Errorf("plugin %s has exited; restart katabira to start it again", m.plugin.name))
		}
	}
	return m.plugin.provider.GenerateContent(ctx, m.name, req, stream)
}
