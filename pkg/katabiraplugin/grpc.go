package katabiraplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"runtime/debug"
	"sync"

	"github.com/hashicorp/go-plugin"
	"github.com/mashiike/katabira/pkg/katabiraplugin/pluginpb"
	"google.golang.org/adk/v2/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ProviderPlugin connects a Provider to go-plugin. A plugin sets Impl; katabira
// leaves it nil and receives a *ProviderConnection from go-plugin's Dispense.
type ProviderPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	Impl Provider
}

var _ plugin.GRPCPlugin = (*ProviderPlugin)(nil)

// GRPCServer registers Impl on the plugin's gRPC server.
func (p *ProviderPlugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	if p.Impl == nil {
		return errors.New("katabiraplugin: ProviderPlugin.Impl is nil")
	}
	pluginpb.RegisterProviderServer(s, &providerGRPCServer{impl: p.Impl})
	return nil
}

// GRPCClient returns a *ProviderConnection for katabira.
func (p *ProviderPlugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	return &ProviderConnection{client: pluginpb.NewProviderClient(conn)}, nil
}

// providerGRPCServer serves a Provider over the plugin's gRPC server. It
// accepts Configure only once, so a process that reaches the plugin's socket
// cannot replace the settings katabira sent.
type providerGRPCServer struct {
	pluginpb.UnimplementedProviderServer
	impl       Provider
	mu         sync.Mutex
	configured bool
}

func (s *providerGRPCServer) Configure(ctx context.Context, req *pluginpb.ConfigureRequest) (*pluginpb.ConfigureResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configured {
		return nil, status.Error(codes.FailedPrecondition, "the plugin is already configured")
	}
	if err := s.impl.Configure(ctx, NewSettings(req.GetSettingsJson())); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.configured = true
	_, search := s.impl.(WebSearcher)
	_, fetch := s.impl.(WebFetcher)
	return &pluginpb.ConfigureResponse{WebSearch: search, WebFetch: fetch}, nil
}

func (s *providerGRPCServer) GenerateContent(req *pluginpb.GenerateContentRequest, stream grpc.ServerStreamingServer[pluginpb.GenerateContentResponse]) error {
	var llmReq model.LLMRequest
	if err := json.Unmarshal(req.GetRequestJson(), &llmReq); err != nil {
		return status.Errorf(codes.InvalidArgument, "decode model request: %v", err)
	}
	llmReq.Model = req.GetModel()
	for resp, err := range s.impl.GenerateContent(stream.Context(), &llmReq, req.GetStream()) {
		if err != nil {
			return status.Error(codes.Unknown, err.Error())
		}
		data, err := json.Marshal(resp)
		if err != nil {
			return status.Errorf(codes.Internal, "encode model response: %v", err)
		}
		if err := stream.Send(&pluginpb.GenerateContentResponse{ResponseJson: data}); err != nil {
			return err
		}
	}
	return nil
}

func (s *providerGRPCServer) WebSearch(ctx context.Context, req *pluginpb.WebSearchRequest) (*pluginpb.WebResult, error) {
	searcher, ok := s.impl.(WebSearcher)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "this plugin does not serve WebSearch")
	}
	result, err := searcher.WebSearch(ctx, req.GetModel(), req.GetQuery())
	if err != nil {
		return nil, status.Error(codes.Unknown, err.Error())
	}
	return webResultMessage(result), nil
}

func (s *providerGRPCServer) WebFetch(ctx context.Context, req *pluginpb.WebFetchRequest) (*pluginpb.WebResult, error) {
	fetcher, ok := s.impl.(WebFetcher)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "this plugin does not serve WebFetch")
	}
	result, err := fetcher.WebFetch(ctx, req.GetModel(), req.GetUrl())
	if err != nil {
		return nil, status.Error(codes.Unknown, err.Error())
	}
	return webResultMessage(result), nil
}

// recoverUnaryPanics and recoverStreamPanics turn a panic in a Provider into
// an Internal error of that call, so one request cannot end the plugin
// process that every request of a serve endpoint shares.
func recoverUnaryPanics(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = status.Errorf(codes.Internal, "plugin panicked: %v\n%s", recovered, debug.Stack())
		}
	}()
	return handler(ctx, req)
}

func recoverStreamPanics(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = status.Errorf(codes.Internal, "plugin panicked: %v\n%s", recovered, debug.Stack())
		}
	}()
	return handler(srv, stream)
}

func webResultMessage(result WebResult) *pluginpb.WebResult {
	resp := &pluginpb.WebResult{Content: result.Content}
	for _, s := range result.Sources {
		resp.Sources = append(resp.Sources, &pluginpb.WebSource{Url: s.URL, Title: s.Title})
	}
	return resp
}

// WebCapabilities are the optional web methods a configured plugin serves.
type WebCapabilities struct {
	WebSearch bool
	WebFetch  bool
}

// ProviderConnection is katabira's connection to a provider plugin. It is
// safe for concurrent use.
type ProviderConnection struct {
	client pluginpb.ProviderClient
}

// Configure sends settingsJSON, the plugin's profiles.yml entry as a JSON
// object, and returns the optional methods the plugin serves. A plugin that
// does not serve a provider fails here.
func (c *ProviderConnection) Configure(ctx context.Context, settingsJSON []byte) (WebCapabilities, error) {
	resp, err := c.client.Configure(ctx, &pluginpb.ConfigureRequest{SettingsJson: settingsJSON})
	if status.Code(err) == codes.Unimplemented {
		return WebCapabilities{}, errors.New("the plugin does not serve a katabira provider")
	}
	if err != nil {
		return WebCapabilities{}, unwrapStatus(err)
	}
	return WebCapabilities{WebSearch: resp.GetWebSearch(), WebFetch: resp.GetWebFetch()}, nil
}

// GenerateContent sends one model request to the plugin and yields its
// responses. Canceling ctx ends the call in the plugin as well.
func (c *ProviderConnection) GenerateContent(ctx context.Context, modelName string, req *model.LLMRequest, streaming bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		data, err := json.Marshal(req)
		if err != nil {
			yield(nil, fmt.Errorf("encode model request: %w", err))
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := c.client.GenerateContent(ctx, &pluginpb.GenerateContentRequest{Model: modelName, RequestJson: data, Stream: streaming})
		if err != nil {
			yield(nil, unwrapStatus(err))
			return
		}
		for {
			msg, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				yield(nil, unwrapStatus(err))
				return
			}
			var resp model.LLMResponse
			if err := json.Unmarshal(msg.GetResponseJson(), &resp); err != nil {
				yield(nil, fmt.Errorf("decode model response: %w", err))
				return
			}
			if !yield(&resp, nil) {
				return
			}
		}
	}
}

// WebSearch calls the plugin's WebSearch.
func (c *ProviderConnection) WebSearch(ctx context.Context, modelName, query string) (WebResult, error) {
	resp, err := c.client.WebSearch(ctx, &pluginpb.WebSearchRequest{Model: modelName, Query: query})
	if err != nil {
		return WebResult{}, unwrapStatus(err)
	}
	return webResultOf(resp), nil
}

// WebFetch calls the plugin's WebFetch.
func (c *ProviderConnection) WebFetch(ctx context.Context, modelName, rawURL string) (WebResult, error) {
	resp, err := c.client.WebFetch(ctx, &pluginpb.WebFetchRequest{Model: modelName, Url: rawURL})
	if err != nil {
		return WebResult{}, unwrapStatus(err)
	}
	return webResultOf(resp), nil
}

func webResultOf(resp *pluginpb.WebResult) WebResult {
	result := WebResult{Content: resp.GetContent()}
	for _, s := range resp.GetSources() {
		result.Sources = append(result.Sources, WebSource{URL: s.GetUrl(), Title: s.GetTitle()})
	}
	return result
}

// unwrapStatus keeps context errors recognizable with errors.Is and turns
// other gRPC statuses into plain errors carrying the plugin's message.
func unwrapStatus(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	switch st.Code() {
	case codes.Canceled:
		return fmt.Errorf("plugin call canceled: %w", context.Canceled)
	case codes.DeadlineExceeded:
		return fmt.Errorf("plugin call timed out: %w", context.DeadlineExceeded)
	}
	return errors.New(st.Message())
}
