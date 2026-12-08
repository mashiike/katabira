// Command notprovider is a test plugin that completes the katabira handshake
// over gRPC but serves another kind of plugin instead of a provider.
package main

import (
	"context"

	"github.com/hashicorp/go-plugin"
	"github.com/mashiike/katabira/pkg/katabiraplugin"
	"google.golang.org/grpc"
)

type otherKind struct {
	plugin.Plugin
}

func (otherKind) GRPCServer(*plugin.GRPCBroker, *grpc.Server) error {
	return nil
}

func (otherKind) GRPCClient(context.Context, *plugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, nil
}

func main() {
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: katabiraplugin.Handshake,
		Plugins:         plugin.PluginSet{"other": otherKind{}},
		GRPCServer:      plugin.DefaultGRPCServer,
	})
}
