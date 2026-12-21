//go:build !linux

package transfer

// fsSpaceInfo returns unknown capacity on non-Linux platforms.
func fsSpaceInfo(string) (availBytes uint64, isTmpfs bool, ok bool) {
	return 0, false, false
}

// systemTotalRAMBytes returns 0 (unknown) on non-Linux platforms.
func systemTotalRAMBytes() uint64 {
	return 0
}

// lowerProcessPriority is a no-op on non-Linux platforms.
func lowerProcessPriority(int) {}

// growPipe is a no-op on non-Linux platforms.
func growPipe(any) {}
