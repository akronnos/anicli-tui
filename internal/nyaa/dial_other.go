//go:build !linux

package nyaa

import "time"

func giveUpAfter(uintptr, time.Duration) {}
