// Command katabira runs a workflow written as a DAG of Skill and shell nodes.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mashiike/katabira"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	code := katabira.Run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
