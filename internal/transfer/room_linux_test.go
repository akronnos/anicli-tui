package transfer

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestHostRoom(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct{ size, used, free, want int64 }{
		{33 * gib, 39 * gib, 47 * gib, 45 * gib}, // just compacted
		{79 * gib, 39 * gib, 4 * gib, 42 * gib},  // most of the file was deleted
		{50 * gib, 50 * gib, 1 * gib, gib / 4},   // little left: small files still go
		{50 * gib, 50 * gib, 0, 0},
	} {
		if got := hostRoom(tc.size, tc.used, tc.free); got != tc.want {
			t.Errorf("%+v: %s", tc, FormatBytes(got))
		}
	}
	r := Room{Bytes: 45 * gib, Host: "C:", HostFree: 47 * gib}
	if got, want := (&NoRoomError{Dir: "/d", Need: 60 * gib, Room: r}).Error(), "não cabe em /d: são 60.0 GiB e só cabem 45.0 GiB (o disco do Linux fica no C: do Windows: 47.0 GiB livres, menos uma reserva)"; got != want {
		t.Errorf("says %q", got)
	}
}

func TestSameDisk(t *testing.T) {
	dir := t.TempDir()
	if !SameDisk(dir, filepath.Join(dir, "nova", "pasta")) || SameDisk(filepath.Join(dir, "nova"), "/proc/nada") {
		t.Error("two folders that aren't there yet go by the nearest that is")
	}
}

// Whether it is a folder of the drive or the Linux disk that it holds, some of
// the drive is left alone. Other disks may be filled.
func TestDriveOfTheLinuxDiskIsNotFilled(t *testing.T) {
	dir := t.TempDir()
	d := &hostDisk{drive: "C:", mount: dir}
	all := Room{Bytes: 1 << 60}
	for at, limited := range map[string]bool{dir: true, "/": true, "/proc": false} {
		info, err := os.Stat(at)
		if err != nil {
			t.Fatal(err)
		}
		r := all
		d.limit(&r, info, syscall.Statfs_t{Bsize: 4096})
		if want := (Room{Bytes: hostRoom(0, 0, r.HostFree), Host: "C:", HostFree: r.HostFree}); limited && (r != want || r.HostFree <= 0) || !limited && r != all {
			t.Errorf("%s: %+v", at, r)
		}
	}
}

func TestWindowsDrives(t *testing.T) {
	got := windowsDrives(`none /mnt/wsl tmpfs rw,relatime 0 0
drivers /usr/lib/wsl/drivers 9p ro,nosuid 0 0
/dev/sdd / ext4 rw,relatime 0 0
C:\134 /mnt/c 9p rw,noatime,aname=drvfs;path=C:\;uid=1000 0 0
d:\134 /mnt/meu\040disco 9p rw 0 0
`)
	if len(got) != 2 || got["C:"] != "/mnt/c" || got["D:"] != "/mnt/meu disco" {
		t.Errorf("found %q", got)
	}
}

func TestDiskIn(t *testing.T) {
	c, d := t.TempDir(), t.TempDir()
	drives := map[string]string{"C:": c, "D:": d}
	arch := filepath.Join(c, "Users/João/AppData/Local/Packages/Arch_1x/LocalState/ext4.vhdx")
	deb := filepath.Join(d, "wsl/debian/disco.vhdx")
	for _, f := range []string{arch, deb} {
		writeFile(t, f, 4096)
	}
	const key = `HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Lxss`
	// As reg.exe writes it: ã is a byte of its code page.
	one := key + "\r\n    DefaultDistribution    REG_SZ    {1111}\r\n\r\n" +
		key + "\\{1111}\r\n    State    REG_DWORD    0x1\r\n    DistributionName    REG_SZ    Arch Linux\r\n" +
		"    BasePath    REG_SZ    \\\\?\\C:\\Users\\Jo\xc6o\\AppData\\Local\\Packages\\Arch_1x\\LocalState\r\n\r\n"
	two := one + key + "\\{2222}\r\n    DistributionName    REG_SZ    debian\r\n" +
		"    BasePath    REG_SZ    D:\\wsl\\debian\r\n    VhdFileName    REG_SZ    disco.vhdx\r\n"
	for _, tc := range []struct{ reg, name, drive, file string }{
		{one, "", "C:", arch},
		{one, "outro", "C:", arch},
		{two, "arch linux", "C:", arch},
		{two, "Debian", "D:", deb},
		{two, "", "", ""},
		{two, "outro", "", ""},
		{key + "\r\n    DefaultDistribution    REG_SZ    {1111}\r\n", "x", "", ""},
		{"", "x", "", ""},
	} {
		got := diskIn(tc.reg, tc.name, drives)
		switch {
		case got == nil:
			if tc.drive != "" {
				t.Errorf("%q wasn't found", tc.name)
			}
		case got.drive != tc.drive || got.file != tc.file || got.mount != drives[tc.drive]:
			t.Errorf("%q: found %+v", tc.name, got)
		}
	}
	if got := diskIn(one, "", map[string]string{"D:": d}); got != nil {
		t.Errorf("on a drive that Linux doesn't see: %+v", got)
	}
	if err := os.Remove(arch); err != nil {
		t.Fatal(err)
	}
	if got := diskIn(one, "", drives); got == nil || got.drive != "C:" || got.file != "" {
		t.Errorf("without the file: %+v", got) // the drive still limits it
	}
	if strings.Contains(one, "João") {
		t.Fatal("the sample must not be UTF-8")
	}
}

// A hole gives the disk its room back at once, also while the file is open,
// and leaves the rest of the file as it is.
func TestPunchHole(t *testing.T) {
	const kib = 1 << 10
	file := filepath.Join(t.TempDir(), "f")
	want := bytes.Repeat([]byte("x"), 1024*kib)
	if err := os.WriteFile(file, want, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	before := OnDisk(file)
	err = PunchHole(file, 256*kib, 512*kib)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("this disk can't do it")
	}
	if err != nil {
		t.Fatal(err)
	}
	if freed := before - OnDisk(file); freed != 512*kib {
		t.Errorf("%d bytes came back, want %d", freed, 512*kib)
	}
	if _, err := f.WriteAt([]byte("again"), 300*kib); err != nil {
		t.Fatal(err)
	}
	if err := PunchHole(file, int64(len(want)), 1); err != nil { // past its end
		t.Error(err)
	}
	clear(want[256*kib : 768*kib])
	copy(want[300*kib:], "again")
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the rest of the file changed (%d bytes, %v)", len(got), err)
	}
	if err := PunchHole(file+".part", 0, 1); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file that isn't there: %v", err)
	}
}
