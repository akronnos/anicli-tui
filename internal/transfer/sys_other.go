//go:build !linux

package transfer

import (
	"errors"
	"os"
)

// diskRoom doesn't know on other platforms.
func diskRoom(string) (r Room, isTmpfs bool) { return Room{Bytes: -1}, false }

// SameDisk doesn't matter where nobody knows what fits.
func SameDisk(string, string) bool { return true }

func OnDisk(string) int64 { return 0 }

func PunchHole(string, int64, int64) error { return errors.ErrUnsupported }

func DropCache(*os.File, int64, int64) {}

func TakesFilesOf(*os.File, int64) bool { return true }

// systemTotalRAMBytes returns 0 (unknown) on non-Linux platforms.
func systemTotalRAMBytes() uint64 {
	return 0
}

// lowerProcessPriority is a no-op on non-Linux platforms.
func lowerProcessPriority(int) {}

// growPipe is a no-op on non-Linux platforms.
func growPipe(any) {}
