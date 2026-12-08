// Package katabiraplugin is for writing katabira plugins in Go and for
// katabira to talk to them.
//
// A plugin is an executable named katabira-plugin-<name> that katabira starts
// with hashicorp/go-plugin and calls over gRPC. Its main function calls
// ServeProvider with a Provider; katabira then calls Configure once with the
// plugin's profiles.yml entry and calls GenerateContent for every model
// request of the Skill nodes that use the plugin as their provider.
//
// A plugin starts with no environment from katabira except PATH, HOME, USER,
// LANG, LC_*, and TMPDIR. Credentials reach it only through its profiles.yml entry,
// where env() is rendered before Configure.
package katabiraplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/adk/v2/model"
	"google.golang.org/grpc"
)

// ProtocolVersion is the version of the katabira plugin protocol. katabira
// refuses a plugin built for another version.
const ProtocolVersion = 1

// ProviderPluginKind is the go-plugin plugin-set key under which a plugin
// serves an LLM provider. Other kinds of katabira plugins would use other
// keys.
const ProviderPluginKind = "provider"

// MaxMessageBytes is the largest gRPC message a plugin receives or sends. It
// is above the 10 MiB request body limit of katabira serve so that a model
// request built from a large webhook body still fits. katabira's side has no
// lower limit: go-plugin dials with math.MaxInt32.
const MaxMessageBytes = 64 << 20

// Handshake is the go-plugin handshake shared by katabira and its plugins.
var Handshake = plugin.HandshakeConfig{
	ProtocolVersion:  ProtocolVersion,
	MagicCookieKey:   "KATABIRA_PLUGIN",
	MagicCookieValue: "a2F0YWJpcmEtcGx1Z2lu",
}

// Settings is a plugin's profiles.yml entry with env() rendered.
type Settings struct {
	raw json.RawMessage
}

// NewSettings wraps the JSON object of a profiles.yml entry.
func NewSettings(raw json.RawMessage) Settings {
	return Settings{raw: raw}
}

// Decode stores the settings in out, which is usually a pointer to a struct
// with json tags. It returns an error for keys that out does not have, so a
// misspelled setting fails when katabira starts the plugin.
func (s Settings) Decode(out any) error {
	data := s.raw
	if len(data) == 0 {
		data = []byte("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("decode plugin settings: %w", err)
	}
	return nil
}

// Provider is an LLM provider served by a plugin. katabira shares one
// Provider between every Skill node that uses it, and calls GenerateContent
// concurrently, so implementations must be safe for concurrent use.
type Provider interface {
	// Configure receives the plugin's profiles.yml entry. An error stops the
	// run, or serve startup, before any node runs.
	Configure(ctx context.Context, settings Settings) error
	// GenerateContent answers one model request, as google.golang.org/adk
	// model.LLM does. req.Model holds the model name the node selected.
	GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error]
}

// WebResult is the answer of WebSearch or WebFetch.
type WebResult struct {
	Content string
	Sources []WebSource
}

// WebSource is a page that a WebResult is based on.
type WebSource struct {
	URL   string
	Title string
}

// WebSearcher is implemented by a Provider that serves the WebSearch tool.
type WebSearcher interface {
	WebSearch(ctx context.Context, modelName, query string) (WebResult, error)
}

// WebFetcher is implemented by a Provider that serves the WebFetch tool.
// Without it, katabira fetches pages itself.
type WebFetcher interface {
	WebFetch(ctx context.Context, modelName, rawURL string) (WebResult, error)
}

// ServeProvider runs the plugin's gRPC server for p and returns when katabira
// stops the plugin. Call it from main. The plugin also exits when katabira
// itself is gone, for example after SIGKILL, so that it is not left running.
func ServeProvider(p Provider) {
	go exitWhenParentExits(os.Getppid(), os.Getppid, time.Second, os.Exit)
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: Handshake,
		Plugins:         plugin.PluginSet{ProviderPluginKind: &ProviderPlugin{Impl: p}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts,
				grpc.MaxRecvMsgSize(MaxMessageBytes),
				grpc.MaxSendMsgSize(MaxMessageBytes),
				grpc.ChainUnaryInterceptor(recoverUnaryPanics),
				grpc.ChainStreamInterceptor(recoverStreamPanics),
			)...)
		},
		Logger: hclog.New(&hclog.LoggerOptions{Output: os.Stderr, JSONFormat: true, Level: hclog.Warn}),
	})
}

// exitWhenParentExits calls exit once getppid no longer returns parent, which
// happens when the parent dies and the process is re-parented. It runs for
// the life of the plugin process.
func exitWhenParentExits(parent int, getppid func() int, interval time.Duration, exit func(int)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		if getppid() != parent {
			exit(1)
			return
		}
	}
}
