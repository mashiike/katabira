package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/adk/v2/model"
	"gopkg.in/yaml.v3"
)

// provider is a connection to one LLM service that Skill nodes run on. It is
// built from the selected profile's settings while a run is prepared and is
// shared by every node of the run, and by every request when serving, so
// implementations must be safe for concurrent use.
type provider interface {
	Model(ctx context.Context, name string) (model.LLM, error)
}

// webSearcher is implemented by providers that can search the web for the
// WebSearch tool.
type webSearcher interface {
	WebSearch(ctx context.Context, modelName, query string) (webResult, error)
}

// webFetcher is implemented by providers that read web pages for the
// WebFetch tool. Providers without it use fetchWeb.
type webFetcher interface {
	WebFetch(ctx context.Context, modelName, rawURL string) (webResult, error)
}

// providerRegistration describes one kind of provider katabira can build.
// sampleEntry is the provider's profiles.yml entry written by init and used when
// a project has no profiles file.
type providerRegistration struct {
	name        string
	aliases     []string
	sampleEntry string
	build       func(ctx context.Context, settings providerSettings) (provider, error)
}

var providerRegistry = []providerRegistration{
	geminiRegistration,
	anthropicRegistration,
	openAIRegistration,
	ollamaRegistration,
	bedrockRegistration,
}

func lookupRegistration(name string) (providerRegistration, bool) {
	name = strings.ToLower(name)
	for _, registration := range providerRegistry {
		if registration.name == name || slices.Contains(registration.aliases, name) {
			return registration, true
		}
	}
	return providerRegistration{}, false
}

func providerNames() []string {
	names := make([]string, 0, len(providerRegistry))
	for _, registration := range providerRegistry {
		names = append(names, registration.name)
	}
	return names
}

func canonicalProvider(name string) string {
	if registration, ok := lookupRegistration(name); ok {
		return registration.name
	}
	return strings.ToLower(name)
}

// providerSettings is one provider's profiles.yml entry with every string
// value rendered by env(). The provider reads it into its own type with Decode.
// Other scalars keep their text as written, so an unquoted 012345 stays 012345.
type providerSettings struct {
	entry *yaml.Node
}

func newProviderSettings(entry *yaml.Node) (providerSettings, error) {
	rendered, err := renderSettingsNode(entry, "")
	if err != nil {
		return providerSettings{}, err
	}
	return providerSettings{entry: rendered}, nil
}

// renderSettingsNode returns a copy of node with aliases resolved and every
// string value rendered by env(). Mapping keys are not rendered. keyPath is the
// dotted key path of node, used in errors.
func renderSettingsNode(node *yaml.Node, keyPath string) (*yaml.Node, error) {
	if node.Kind == yaml.AliasNode {
		return renderSettingsNode(node.Alias, keyPath)
	}
	out := *node
	out.Content = nil
	switch node.Kind {
	case yaml.ScalarNode:
		rendered, err := renderProfileValue(node.Value)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", keyPath, err)
		}
		out.Value = rendered
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			child := key.Value
			if keyPath != "" {
				child = keyPath + "." + key.Value
			}
			value, err := renderSettingsNode(node.Content[i+1], child)
			if err != nil {
				return nil, err
			}
			out.Content = append(out.Content, key, value)
		}
	default:
		for i, item := range node.Content {
			rendered, err := renderSettingsNode(item, fmt.Sprintf("%s[%d]", keyPath, i))
			if err != nil {
				return nil, err
			}
			out.Content = append(out.Content, rendered)
		}
	}
	return &out, nil
}

// Decode reads the settings into out and rejects keys that out does not have.
func (s providerSettings) Decode(out any) error {
	data, err := yaml.Marshal(s.entry)
	if err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	return decoder.Decode(out)
}
