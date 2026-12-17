//go:build !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos)

package termimg

import (
	"errors"
	"os"
	"time"
)

// QueryTerminal is not available on this platform: covers use block text
// unless a protocol is chosen in the settings.
func QueryTerminal(in, out *os.File, queries string, timeout time.Duration) (Caps, error) {
	return Caps{}, errors.New("consulta ao terminal indisponível nesta plataforma")
}
