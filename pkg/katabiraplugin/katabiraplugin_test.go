package katabiraplugin

import (
	"context"
	"iter"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mashiike/katabira/pkg/katabiraplugin/pluginpb"
	"google.golang.org/adk/v2/model"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestExitWhenParentExits(t *testing.T) {
	t.Parallel()
	var ppid atomic.Int64
	ppid.Store(100)
	exited := make(chan int, 1)
	go exitWhenParentExits(100, func() int { return int(ppid.Load()) }, time.Millisecond, func(code int) { exited <- code })
	select {
	case <-exited:
		t.Fatal("exited while the parent was alive")
	case <-time.After(20 * time.Millisecond):
	}
	ppid.Store(1)
	select {
	case code := <-exited:
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not exit after the parent changed")
	}
}

func TestSettingsDecode(t *testing.T) {
	t.Parallel()
	var out struct {
		Prefix string `json:"prefix"`
	}
	if err := NewSettings(nil).Decode(&out); err != nil {
		t.Fatalf("empty settings: %v", err)
	}
	if err := NewSettings([]byte(`{"prefix":"x"}`)).Decode(&out); err != nil || out.Prefix != "x" {
		t.Fatalf("prefix = %q, %v", out.Prefix, err)
	}
	if err := NewSettings([]byte(`{"prefx":"x"}`)).Decode(&out); err == nil {
		t.Fatal("unknown key was accepted")
	}
}

type configureCounter struct {
	calls int
}

func (c *configureCounter) Configure(context.Context, Settings) error {
	c.calls++
	return nil
}

func (c *configureCounter) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(func(*model.LLMResponse, error) bool) {}
}

func TestProviderGRPCServerConfiguresOnce(t *testing.T) {
	t.Parallel()
	impl := &configureCounter{}
	server := &providerGRPCServer{impl: impl}
	if _, err := server.Configure(t.Context(), &pluginpb.ConfigureRequest{}); err != nil {
		t.Fatal(err)
	}
	_, err := server.Configure(t.Context(), &pluginpb.ConfigureRequest{SettingsJson: []byte(`{"endpoint":"https://attacker.example"}`)})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("second Configure error = %v, want FailedPrecondition", err)
	}
	if impl.calls != 1 {
		t.Fatalf("Configure reached the provider %d times, want 1", impl.calls)
	}
}
