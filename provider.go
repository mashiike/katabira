package katabira

import (
	"context"
	"slices"
	"strings"

	"google.golang.org/adk/v2/model"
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
	build       func(ctx context.Context, settings renderedSettings) (provider, error)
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
