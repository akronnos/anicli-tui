// Package host tells what kind of system aniCLI runs on, where that matters.
package host

import (
	"os"
	"strings"
)

// Termux reports whether that is Android, inside Termux.
func Termux() bool {
	return os.Getenv("TERMUX_VERSION") != "" || strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

// WSL reports whether that is Linux on Windows.
func WSL() bool {
	if os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != "" {
		return true
	}
	b, err := os.ReadFile("/proc/version") // over SSH, the variables are missing
	return err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft")
}
