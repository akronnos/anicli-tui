package transfer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"anicli-tui/internal/childproc"
)

const linuxTmpfsMagic = 0x01021994

// diskRoom tells what an ordinary user can still write on the disk of path, or
// of its nearest parent that exists, and whether that disk is in memory.
func diskRoom(path string) (r Room, isTmpfs bool) {
	unknown := Room{Bytes: -1}
	cur, info := nearest(path)
	if info == nil {
		return unknown, false
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(cur, &fs); err != nil || fs.Bsize <= 0 || fs.Blocks == 0 {
		return unknown, false // some network disks don't tell
	}
	r.Bytes = int64(fs.Bavail) * int64(fs.Bsize)
	if d := wslDisk(); d != nil {
		d.limit(&r, info, fs)
	}
	return r, int64(fs.Type) == linuxTmpfsMagic
}

// nearest is path, or its nearest parent that exists.
func nearest(path string) (string, os.FileInfo) {
	for cur := filepath.Clean(path); ; {
		if info, err := os.Stat(cur); err == nil {
			return cur, info
		}
		up := filepath.Dir(cur)
		if up == cur {
			return cur, nil
		}
		cur = up
	}
}

// SameDisk reports whether what is written to a and to b, which may not exist
// yet, takes from the same disk.
func SameDisk(a, b string) bool {
	_, x := nearest(a)
	_, y := nearest(b)
	return x != nil && y != nil && sameDisk(x, y)
}

func sameDisk(a, b os.FileInfo) bool {
	x, ok := a.Sys().(*syscall.Stat_t)
	y, ok2 := b.Sys().(*syscall.Stat_t)
	return ok && ok2 && x.Dev == y.Dev
}

// OnDisk is what file takes of its disk: less than its size while there are
// parts of it still to be written, and 0 if it doesn't exist.
func OnDisk(file string) int64 {
	if info, err := os.Stat(file); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			return int64(st.Blocks) * 512
		}
	}
	return 0
}

// PunchHole gives the disk back what n bytes of file, from off on, take of it.
// They read as zeros until something is written there again, also by whoever
// has the file open. Disks that can't do that fail with errors.ErrUnsupported.
func PunchHole(file string, off, n int64) error {
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	const keepSize, punchHole = 1, 2 // of linux/falloc.h
	for {
		if err := syscall.Fallocate(int(f.Fd()), keepSize|punchHole, off, n); err != syscall.EINTR {
			return err
		}
	}
}

// hostDisk is what a Linux under WSL 2 has for a disk: a file on a Windows
// drive that grows as Linux writes. Linux counts what the file may grow to,
// usually 1 TiB, as free: never mind how much the drive has.
type hostDisk struct {
	drive string // "C:"
	mount string // where Linux has the drive
	file  string // "" if it wasn't found
}

// limit lowers r, which fits where at is, to what the drive can take, if that
// is on the drive. fs is what Linux says of the disk of at.
func (d *hostDisk) limit(r *Room, at os.FileInfo, fs syscall.Statfs_t) {
	root, err := os.Stat("/")
	if err != nil {
		return
	}
	var size, used int64
	if sameDisk(at, root) {
		size, used = OnDisk(d.file), int64(fs.Blocks-fs.Bfree)*int64(fs.Bsize)
	} else if drive, err := os.Stat(d.mount); err != nil || !sameDisk(at, drive) {
		return
	}
	var host syscall.Statfs_t
	if err := syscall.Statfs(d.mount, &host); err != nil {
		return
	}
	free := int64(host.Bavail) * int64(host.Bsize)
	if n := hostRoom(size, used, free); n < r.Bytes {
		r.Bytes, r.Host, r.HostFree = n, d.drive, free
	}
}

// hostRoom is what fits in a Linux that uses used bytes of a file of size
// bytes, on a drive with free bytes left. The file never shrinks by itself:
// what was deleted in Linux is written over before it grows. Some of the drive
// is left alone: if it fills up, Windows stalls and Linux's disk stops working.
func hostRoom(size, used, free int64) int64 {
	return max(0, size-used) + max(free-2<<30, free/4)
}

// wslDisk finds the file that this Linux runs from: nil outside of WSL 2, and
// when Windows doesn't tell.
var wslDisk = sync.OnceValue(func() *hostDisk {
	mounts, _ := os.ReadFile("/proc/self/mounts")
	drives := windowsDrives(string(mounts))
	for _, dir := range drives {
		reg := filepath.Join(dir, "Windows/System32/reg.exe")
		if _, err := os.Stat(reg); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := childproc.Output(exec.CommandContext(ctx, reg, "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Lxss`, "/s"))
		if err != nil {
			return nil
		}
		name := os.Getenv("WSL_DISTRO_NAME")
		if name == "" { // over SSH, for one
			root, _ := childproc.Output(exec.CommandContext(ctx, "wslpath", "-w", "/")) // \\wsl.localhost\name\
			if at := strings.Split(string(root), `\`); len(at) > 3 {
				name = at[3]
			}
		}
		return diskIn(string(out), name, drives)
	}
	return nil
})

var driveSource = regexp.MustCompile(`^([A-Za-z]:)\\134$`)

// windowsDrives tells where the drives that Linux sees are, by their letters,
// from what /proc/mounts says.
func windowsDrives(mounts string) map[string]string {
	drives := make(map[string]string)
	for line := range strings.Lines(mounts) {
		if f := strings.Fields(line); len(f) > 2 {
			if m := driveSource.FindStringSubmatch(f[0]); m != nil {
				drives[strings.ToUpper(m[1])] = strings.ReplaceAll(f[1], `\040`, " ")
			}
		}
	}
	return drives
}

// diskIn finds the disk of the Linux called name in what reg.exe says of all
// that are installed. A single one needs no name.
func diskIn(registry, name string, drives map[string]string) *hostDisk {
	var all []map[string]string
	for line := range strings.Lines(registry) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "HKEY_") {
			all = append(all, make(map[string]string))
		} else if v := strings.SplitN(line, "    ", 3); len(v) == 3 && len(all) > 0 {
			all[len(all)-1][v[0]] = v[2]
		}
	}
	var found map[string]string
	n := 0
	for _, v := range all {
		if v["BasePath"] == "" {
			continue
		}
		n++
		if n == 1 || strings.EqualFold(v["DistributionName"], name) {
			found = v
		}
	}
	if n == 0 || n > 1 && !strings.EqualFold(found["DistributionName"], name) {
		return nil
	}
	base := strings.TrimPrefix(found["BasePath"], `\\?\`)
	if len(base) < 3 || base[1] != ':' {
		return nil
	}
	d := &hostDisk{drive: strings.ToUpper(base[:2])}
	if d.mount = drives[d.drive]; d.mount == "" {
		return nil
	}
	file := found["VhdFileName"]
	if file == "" {
		file = "ext4.vhdx"
	}
	file = filepath.Join(d.mount, strings.ReplaceAll(base[2:], `\`, "/"), file)
	// reg.exe writes letters such as ã in a code page of its own.
	pattern := strings.Map(func(r rune) rune {
		if r >= 0x80 {
			return '?'
		}
		return r
	}, file)
	if hits, _ := filepath.Glob(pattern); len(hits) == 1 {
		d.file = hits[0]
	}
	return d
}
