//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// exitSignals includes SIGHUP because closing a terminal sends SIGHUP to the
// foreground process group on Unix.
func exitSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
}
