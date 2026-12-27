//go:build !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos)

package termimg

import (
	"os"
	"time"

	"anicli-tui/internal/i18n"
)

// QueryTerminal is not available on this platform: covers use block text
// unless a protocol is chosen in the settings.
func QueryTerminal(in, out *os.File, queries string, timeout time.Duration) (Caps, error) {
	return Caps{}, i18n.Error("the terminal can't be asked on this platform")
}
