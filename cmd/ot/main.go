// Command ot is one CLI for open-source OSINT tools.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/otinstaller/otinstaller/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// Ctrl+C cancels an install in progress. During `ot run` it is the
	// wrapped tool, not ot, that handles the interrupt.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Execute(ctx, version)
	stop()
	os.Exit(code)
}
