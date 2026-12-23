//go:build !linux

package transfer

// diskRoom doesn't know on other platforms.
func diskRoom(string) (r Room, isTmpfs bool) { return Room{Bytes: -1}, false }

func OnDisk(string) int64 { return 0 }

// systemTotalRAMBytes returns 0 (unknown) on non-Linux platforms.
func systemTotalRAMBytes() uint64 {
	return 0
}

// lowerProcessPriority is a no-op on non-Linux platforms.
func lowerProcessPriority(int) {}

// growPipe is a no-op on non-Linux platforms.
func growPipe(any) {}
