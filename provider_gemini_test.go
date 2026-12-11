package katabira

import (
	"strings"
	"testing"

	"google.golang.org/genai"
	"gopkg.in/yaml.v3"
)

func TestGeminiClientConfig(t *testing.T) {
	for _, tt := range []struct {
		name     string
		settings string
		backend  genai.Backend
		wantErr  string
	}{
		{name: "legacy API key", settings: "auth: {type: api_key, api_key: key}", backend: genai.BackendGeminiAPI},
		{name: "explicit Gemini API", settings: "backend: gemini_api\nauth: {type: api_key, api_key: key}", backend: genai.BackendGeminiAPI},
		{name: "Vertex AI ADC", settings: "backend: vertex_ai\nproject: project-id\nlocation: global\nauth: {type: adc}", backend: genai.BackendVertexAI},
		{name: "API key missing", settings: "auth: {type: api_key}", wantErr: "auth.api_key"},
		{name: "wrong Gemini API auth", settings: "auth: {type: adc}", wantErr: "auth.type: api_key"},
		{name: "wrong Vertex AI auth", settings: "backend: vertex_ai\nproject: p\nlocation: global\nauth: {type: api_key, api_key: key}", wantErr: "auth.type: adc"},
		{name: "Vertex AI API key", settings: "backend: vertex_ai\nproject: p\nlocation: global\nauth: {type: adc, api_key: key}", wantErr: "does not use auth.api_key"},
		{name: "Vertex AI project missing", settings: "backend: vertex_ai\nlocation: global\nauth: {type: adc}", wantErr: "requires project"},
		{name: "Vertex AI location missing", settings: "backend: vertex_ai\nproject: p\nauth: {type: adc}", wantErr: "requires location"},
		{name: "project on Gemini API", settings: "project: p\nauth: {type: api_key, api_key: key}", wantErr: "require backend: vertex_ai"},
		{name: "unsupported backend", settings: "backend: other\nauth: {type: api_key, api_key: key}", wantErr: "unsupported backend"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var settings geminiSettings
			if err := yaml.Unmarshal([]byte(tt.settings), &settings); err != nil {
				t.Fatal(err)
			}
			config, err := settings.clientConfig()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if config.Backend != tt.backend {
				t.Fatalf("backend = %v, want %v", config.Backend, tt.backend)
			}
			if tt.backend == genai.BackendVertexAI {
				if config.Project != "project-id" || config.Location != "global" || config.APIKey != "" || config.Credentials != nil {
					t.Fatalf("Vertex AI config = %+v", config)
				}
			} else if config.APIKey != "key" {
				t.Fatalf("API key = %q", config.APIKey)
			}
		})
	}
}

func TestGeminiProviderUsesGeminiAPIByDefault(t *testing.T) {
	built, err := providerFromYAML(t, "gemini", "auth: {type: api_key, api_key: key}")
	if err != nil {
		t.Fatal(err)
	}
	p, ok := built.(*geminiProvider)
	if !ok {
		t.Fatalf("provider type = %T", built)
	}
	if p.config.Backend != genai.BackendGeminiAPI || p.client.ClientConfig().Backend != genai.BackendGeminiAPI {
		t.Fatalf("model and web backends differ: %v, %v", p.config.Backend, p.client.ClientConfig().Backend)
	}
	if _, err := p.Model(t.Context(), "gemini-2.5-flash"); err != nil {
		t.Fatal(err)
	}
}
