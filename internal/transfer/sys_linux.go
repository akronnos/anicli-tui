//go:build linux

package transfer

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// systemTotalRAMBytes returns total physical RAM in bytes on Linux, or 0 if unavailable.
func systemTotalRAMBytes() uint64 {
	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil || si.Unit <= 0 {
		return 0
	}
	return uint64(si.Totalram) * uint64(si.Unit)
}

// growPipe makes the buffer of a pipe large enough for a few video frames, so
// the processes at its ends take turns less often.
func growPipe(p any) {
	f, ok := p.(syscall.Conn)
	if !ok {
		return
	}
	if c, err := f.SyscallConn(); err == nil { // Fd would make the pipe blocking
		_ = c.Control(func(fd uintptr) { _, _ = unix.FcntlInt(fd, unix.F_SETPIPE_SZ, 1<<20) })
	}
}

// DropCache has n bytes of f, from off on, come from the disk when they are read
// next, and not from memory, as far as the disk has them.
func DropCache(f *os.File, off, n int64) {
	_ = unix.Fadvise(int(f.Fd()), off, n, unix.FADV_DONTNEED)
}

// TakesFilesOf reports whether the disk of f, a new file, takes files of n
// bytes, as far as it tells at once. Those of FAT32 end at 4 GiB.
func TakesFilesOf(f *os.File, n int64) bool {
	var st unix.Statfs_t
	if n < 4<<30 || unix.Fstatfs(int(f.Fd()), &st) != nil {
		return true
	}
	switch int64(st.Type) {
	case unix.MSDOS_SUPER_MAGIC:
		return false
	case unix.V9FS_MAGIC: // a drive of Windows under WSL, which could be anything
		defer f.Truncate(0)
		return f.Truncate(n) == nil
	}
	return true
}

// lowerProcessPriority lowers CPU niceness (+19) and I/O priority (Idle/BE-7)
// on all OS threads belonging to pid so heavy transcoding never starves UI/desktop interactivity.
func lowerProcessPriority(pid int) {
	if pid <= 0 {
		return
	}
	tids := listProcessTIDs(pid)
	for _, tid := range tids {
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, tid, 19)
		if _, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, 1, uintptr(tid), uintptr(3<<13)); errno != 0 {
			_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, 1, uintptr(tid), uintptr((2<<13)|7))
		}
	}
}

func listProcessTIDs(pid int) []int {
	entries, err := os.ReadDir("/proc/" + strconv.Itoa(pid) + "/task")
	if err != nil || len(entries) == 0 {
		return []int{pid}
	}
	out := make([]int, 0, len(entries))
	for _, e := range entries {
		name := strings.TrimSpace(e.Name())
		if tid, perr := strconv.Atoi(name); perr == nil && tid > 0 {
			out = append(out, tid)
		}
	}
	if len(out) == 0 {
		return []int{pid}
	}
	return out
}
