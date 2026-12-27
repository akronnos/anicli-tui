package library

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// smbRun has rclone, an SMB client that isn't ours, sign in and do something.
func (l *lib) smbRun(user, password string, args ...string) (string, error) {
	l.t.Helper()
	hidden, err := exec.Command("rclone", "obscure", password).Output()
	if err != nil {
		l.t.Fatal(err)
	}
	cmd := exec.Command("rclone", append(args, "--smb-host", "127.0.0.1", "--smb-port", l.Port(), "--smb-user", user,
		"--smb-pass", strings.TrimSpace(string(hidden)), "--config", os.DevNull, "--retries", "1", "--low-level-retries", "1")...)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		l.t.Logf("rclone %q: %v: %s", args, err, errs.String())
	}
	return string(out), err
}

func TestSMBBrowsesAndPlaysTheBackup(t *testing.T) {
	needRclone(t)
	isolate(t)
	ep1, ep2 := blob("one", 3_000_000), blob("two", 2_500_000)
	remote := ":local:" + t.TempDir()
	upload(t, remote, "[#x] 100% a+b", map[string][]byte{"S1/ep 01.mkv": ep1})
	upload(t, remote, "[#x] 100% a+b", map[string][]byte{"S1/ep 02.mkv": ep2})
	l := start(t, Sources{RemoteDir: remote, Password: key})

	out, err := l.smbRun(User, pass, "lsf", "-R", "--format", "ps", ":smb:"+Share)
	if err != nil {
		t.Fatal(err)
	}
	var season string
	for line := range strings.Lines(out) {
		if p, ok := strings.CutSuffix(line, "/S1/;-1\n"); ok {
			season = p + "/S1"
		}
	}
	if season == "" || strings.ContainsAny(season, "#%+") ||
		!strings.Contains(out, season+"/ep 01.mkv;3000000\n") || !strings.Contains(out, season+"/ep 02.mkv;2500000\n") {
		t.Fatalf("lsf:\n%s", out)
	}
	for name, want := range map[string][]byte{"/ep 01.mkv": ep1, "/ep 02.mkv": ep2} {
		for _, off := range []string{"0", "1048577", "2499990"} {
			got, err := l.smbRun(User, pass, "cat", "--offset", off, ":smb:"+Share+"/"+season+name)
			n := map[string]int{"0": 0, "1048577": 1048577, "2499990": 2499990}[off]
			if err != nil || got != string(want[n:]) {
				t.Errorf("%s from %s gave %d bytes, %v", name, off, len(got), err)
			}
		}
	}
	if st := l.Stats(); st.Active != 0 || st.Served < int64(len(ep1)+len(ep2)) {
		t.Errorf("stats = %+v", st)
	}
}

func TestSMBRefusesStrangersAndChanges(t *testing.T) {
	needRclone(t)
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/ep.mkv", blob("ep", 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	l := start(t, Sources{LocalDir: dir})
	if out, err := l.smbRun(User, pass, "lsf", "-R", ":smb:"+Share); err != nil || !strings.Contains(out, "ep.mkv") {
		t.Fatalf("lsf = %q, %v", out, err)
	}
	for _, who := range [][2]string{{User, "wrong"}, {"another", pass}, {"", ""}} {
		if out, err := l.smbRun(who[0], who[1], "lsf", ":smb:"+Share); err == nil {
			t.Errorf("%q got in: %q", who, out)
		}
	}
	src := t.TempDir()
	if err := os.WriteFile(src+"/new.mkv", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"copy", src, ":smb:" + Share + "/Downloads"},
		{"deletefile", ":smb:" + Share + "/Downloads/ep.mkv"},
		{"mkdir", ":smb:" + Share + "/Downloads/new"},
	} {
		if _, err := l.smbRun(User, pass, args...); err == nil {
			t.Errorf("%q worked", args)
		}
	}
	if got, err := os.ReadDir(dir); err != nil || len(got) != 1 {
		t.Errorf("folder has %v, %v", got, err)
	}
}
