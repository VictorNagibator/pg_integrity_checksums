package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/cli"
)

// main only wires signals and exits with the code returned by cli.Run.
// Ctrl-C and SIGTERM (a timeout, a stopped container) cancel the context,
// which cancels the running queries on the server; see pgdb.OpenWithOptions.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		// A second signal ends the program at once, if the server does not
		// answer the cancel request.
		<-ctx.Done()
		stop()
	}()
	code := cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if ctx.Err() != nil && code != 0 {
		fmt.Fprintln(os.Stderr, "interrupted by a signal")
	}
	os.Exit(code)
}
