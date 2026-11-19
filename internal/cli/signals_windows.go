//go:build windows

package cli

import (
	"os"
	"syscall"
)

// exitSignals includes SIGTERM because the Go runtime delivers it when the
// console window is closed (CTRL_CLOSE_EVENT). Windows then gives the process a
// few seconds to clean up before terminating it.
func exitSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
