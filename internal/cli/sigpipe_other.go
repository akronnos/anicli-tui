//go:build !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos)

package cli

// stdioBroken: systems without SIGPIPE (Windows) never ask.
func stdioBroken() bool { return false }
