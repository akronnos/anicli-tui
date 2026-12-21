//go:build linux

package transfer

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const linuxTmpfsMagic uint64 = 0x01021994

// fsSpaceInfo walks up from path to the nearest existing ancestor and reports
// unprivileged available bytes plus whether that mount is Linux tmpfs.
func fsSpaceInfo(path string) (availBytes uint64, isTmpfs bool, ok bool) {
	cur := filepath.Clean(path)
	for {
		if _, err := os.Stat(cur); err == nil {
			var st syscall.Statfs_t
			if err := syscall.Statfs(cur, &st); err != nil {
				return 0, false, false
			}
			if st.Bsize <= 0 {
				return 0, false, false
			}
			avail := uint64(st.Bavail) * uint64(st.Bsize)
			return avail, uint64(st.Type) == linuxTmpfsMagic, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return 0, false, false
		}
		cur = parent
	}
}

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
