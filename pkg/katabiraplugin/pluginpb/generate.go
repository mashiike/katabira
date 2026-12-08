// Package pluginpb is the gRPC protocol between katabira and its plugins,
// generated from katabira_plugin_v1.proto.
package pluginpb

//go:generate protoc --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative katabira_plugin_v1.proto
