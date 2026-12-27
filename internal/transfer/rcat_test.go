package transfer

import (
	"bytes"
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive/drivetest"
)

// wrapRclone is the real rclone behind a script, which may answer in its place.
func wrapRclone(t *testing.T, script string) string {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	p := filepath.Join(t.TempDir(), "rclone")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\nexec "+bin+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := checkWait
	checkWait = 10 * time.Millisecond
	t.Cleanup(func() { checkWait = old })
	return p
}

// before176 is an rclone that doesn't compare what it sends.
const before176 = `case $1 in version) echo rclone v1.75.2; exit;; rcat) shift; set -- rcat --ignore-checksum "$@";; esac`

func content(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8)
	}
	return b
}

func give(data []byte) func(func(io.Reader) error) error {
	return func(rcat func(io.Reader) error) error { return rcat(bytes.NewReader(data)) }
}

func TestWhatIsDamagedOnTheWay(t *testing.T) {
	const (
		there = "Animes/Show.tar.enc"
		stuck = "couldn't be deleted"
	)
	data := content(600 << 10)
	bad := slices.Clone(data)
	bad[len(bad)/2] ^= 1
	tell := func(b []byte) string { return fmt.Sprintf("%s %x", there, md5.Sum(b)) }

	for name, c := range map[string]struct {
		damage      int
		denied      bool
		there       []byte // what is there in the end
		trash       int
		did, reason string
	}{
		"nothing":                   {there: data, did: "receive"},
		"once":                      {damage: 1, there: data, trash: 1, did: "receive trash receive"},
		"twice":                     {damage: 2, trash: 2, did: "receive trash receive trash", reason: "twice in a row"},
		"once, and it stays there":  {damage: 1, denied: true, there: data, did: "receive replace"},
		"twice, and it stays there": {damage: 2, denied: true, there: bad, did: "receive replace", reason: stuck},
	} {
		for age, bin := range map[string]string{"new": wrapRclone(t, ""), "old": wrapRclone(t, before176)} {
			for size, flags := range map[string][]string{"small": nil, "in pieces": {"--drive-upload-cutoff", "1k", "--drive-chunk-size", "256k"}} {
				t.Run(name+"/"+age+"/"+size, func(t *testing.T) {
					d, serve := drivetest.Serve(t)
					d.Damage(c.damage)
					if c.denied {
						d.Deny("*")
					}
					tr := NewTracker("", nil)
					to := Rcat{Bin: bin, Flags: append(serve, flags...), Target: "gd:" + there, Size: int64(len(data)), TellsMD5: true, Tracker: tr}
					same, err := to.Send(t.Context(), give(data))

					if c.reason == "" && (err != nil || !same) || c.reason != "" && (!errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), c.reason) || same) {
						t.Errorf("sent: %v, %v", same, err)
					}
					if c.reason == stuck && !strings.Contains(err.Error(), "delete gd:"+there) {
						t.Errorf("doesn't say what to delete: %v", err)
					}
					if warned := strings.Join(tr.Snapshot().Warnings, "; "); (c.damage > 0) != (warned == "Show.tar.enc arrived damaged on the remote, so it had to be sent again") {
						t.Errorf("warned %q", warned)
					}
					var did []string
					for _, what := range d.Did() {
						did = append(did, strings.TrimSuffix(what, " "+there))
					}
					if got := strings.Join(did, " "); got != c.did {
						t.Errorf("Google was asked to %q, want %q", got, c.did)
					}
					var want []string
					if c.there != nil {
						want = []string{tell(c.there)}
					}
					if got := d.Sums(false); !slices.Equal(got, want) {
						t.Errorf("there is %q, want %q", got, want)
					}
					if got := len(d.Paths(true)); got != c.trash {
						t.Errorf("%d in the trash, want %d", got, c.trash)
					}
				})
			}
		}
	}
}

// What the source fails to give must not end up as a shorter file, which would
// look complete: a container has its list of files at the start.
func TestSourceThatFails(t *testing.T) {
	data := content(300 << 10)
	broken := errors.New("the network dropped")
	for name, c := range map[string]struct {
		from io.Reader
		want error
	}{
		"halfway":     {io.MultiReader(bytes.NewReader(data[:100<<10]), &failing{broken}), broken},
		"at the end":  {io.MultiReader(bytes.NewReader(data), &failing{broken}), broken},
		"ends early":  {bytes.NewReader(data[:len(data)-1]), io.ErrUnexpectedEOF},
		"has nothing": {bytes.NewReader(nil), io.ErrUnexpectedEOF},
	} {
		for age, bin := range map[string]string{"new": wrapRclone(t, ""), "old": wrapRclone(t, before176)} {
			t.Run(name+"/"+age, func(t *testing.T) {
				d, flags := drivetest.Serve(t)
				_, err := Rcat{Bin: bin, Flags: flags, Target: "gd:Show.tar.enc", Size: int64(len(data))}.
					Send(t.Context(), func(rcat func(io.Reader) error) error { return rcat(c.from) })
				if !errors.Is(err, c.want) || errors.Is(err, ErrDamaged) {
					t.Errorf("err = %v, want %v", err, c.want)
				}
				if did := d.Did(); len(did) > 0 || len(d.Paths(false)) > 0 {
					t.Errorf("Google was asked to %q, and has %q", did, d.Paths(false))
				}
			})
		}
	}
}

// A folder keeps what is cut short, and it would be in the way of the next try.
func TestWhatIsCutShortInAFolder(t *testing.T) {
	data := content(5 << 20)
	other := bytes.Repeat([]byte("from another device"), 100)
	broken := errors.New("the network dropped")
	for name, c := range map[string]struct {
		n     int  // of data, before it fails or is cancelled
		stops bool // cancelled
		keeps bool // KeepsCut
		over  string
		there []byte
	}{
		"fails at once":              {keeps: true},
		"fails early":                {n: 100, keeps: true},
		"fails":                      {n: 4 << 20, keeps: true},
		"is cancelled":               {n: 4 << 20, stops: true, keeps: true},
		"something else is there":    {n: 100, keeps: true, over: `[ $1 = rcat ] && { cat > /dev/null; exec sleep 60; }`, there: other},
		"somebody else deletes that": {n: 4 << 20},
	} {
		for age, script := range map[string]string{"new": "", "old": before176} {
			t.Run(name+"/"+age, func(t *testing.T) {
				dir := t.TempDir()
				file, asked := filepath.Join(dir, "Show.tar.enc"), filepath.Join(dir, "asked")
				if c.there != nil {
					if err := os.WriteFile(file, c.there, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				to := Rcat{Target: ":local:" + file, Size: int64(len(data)), KeepsCut: c.keeps, Bin: wrapRclone(t, "[ $1 = cat ] && : > '"+asked+"'\n"+c.over+"\n"+script)}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				_, err := to.Send(ctx, func(rcat func(io.Reader) error) error {
					return rcat(io.MultiReader(bytes.NewReader(data[:c.n]), readerFunc(func([]byte) (int, error) {
						for end := time.Now().Add(5 * time.Second); c.n > 1<<20 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
							if st, err := os.Stat(file); err == nil && st.Size() > 0 {
								break // some of it is there
							}
						}
						if c.stops {
							cancel()
							return 0, ctx.Err()
						}
						return 0, broken
					})))
				})
				if want := map[bool]error{true: context.Canceled, false: broken}[c.stops]; !errors.Is(err, want) {
					t.Errorf("err = %v, want %v", err, want)
				}
				got, err := os.ReadFile(file)
				if c.keeps && !bytes.Equal(got, c.there) || !c.keeps && len(got) == 0 {
					t.Errorf("there are %d bytes, %v", len(got), err)
				}
				if _, err := os.Stat(asked); (err == nil) != c.keeps {
					t.Errorf("asked what is there: %v", err == nil)
				}
			})
		}
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type failing struct{ err error }

func (f *failing) Read([]byte) (int, error) { return 0, f.err }

// rclone leaves out what is beyond the size it was told, and says nothing.
func TestMoreThanWasTold(t *testing.T) {
	data := content(300 << 10)
	d, flags := drivetest.Serve(t)
	flags = append(flags, "--drive-upload-cutoff", "1k", "--drive-chunk-size", "256k")
	_, err := Rcat{Bin: wrapRclone(t, ""), Flags: flags, Target: "gd:Show.tar.enc", Size: int64(len(data)) - 100}.Send(t.Context(), give(data))
	if !errors.Is(err, ErrDamaged) || len(d.Paths(false)) > 0 {
		t.Errorf("err = %v, and there is %q", err, d.Paths(false))
	}
}

// An older rclone doesn't compare, and what the service says may be worth
// little: then nothing is deleted, nor sent again.
func TestWhatCantBeCompared(t *testing.T) {
	data := content(5000)
	for name, c := range map[string]struct {
		script string // of the old rclone, before it runs
		same   bool
		warned string
	}{
		"it can":                      {same: true},
		"no MD5":                      {script: `[ $1 = lsjson ] && { rclone "$@" | sed 's/"md5": *"[0-9a-f]*"//'; exit; }`},
		"no MD5 nor size":             {script: `[ $1 = lsjson ] && { echo '{"Size": -1}'; exit; }`},
		"it is asked twice":           {script: `[ $1 = lsjson ] && [ ! -e "$0.asked" ] && { touch "$0.asked"; echo 'connection lost' >&2; exit 1; }`, same: true},
		"no answer":                   {script: `[ $1 = lsjson ] && { echo '2026/12/23 10:00:00 ERROR : connection lost' >&2; exit 1; }`, warned: "ERROR : connection lost"},
		"what was there before":       {script: `[ $1 = lsjson ] && { echo '{"Size": 5000, "ModTime": "2020-01-01T00:00:00Z", "Hashes": {"md5": "00"}}'; exit; }`, warned: "the remote still shows the earlier one"},
		"another device sent its own": {script: `[ $1 = lsjson ] && { for f; do :; done; printf '%5000s' x > "${f#:local:}"; }`, warned: "there is another file in its place"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, sends := t.TempDir(), 0
			tr := NewTracker("", nil)
			to := Rcat{Bin: wrapRclone(t, before176+"\n"+c.script), Target: ":local:" + dir + "/Show.tar.enc", Size: int64(len(data)), Tracker: tr}
			same, err := to.Send(t.Context(), func(rcat func(io.Reader) error) error {
				sends++
				return rcat(bytes.NewReader(data))
			})
			if err != nil || same != c.same || sends != 1 {
				t.Errorf("sent %d times: %v, %v", sends, same, err)
			}
			snap := tr.Snapshot()
			if warned := strings.Join(snap.Warnings, "; "); (warned != "") != (c.warned != "") || !strings.HasSuffix(warned, c.warned) {
				t.Errorf("warned %q, want %q", warned, c.warned)
			}
			if snap.Activity != "" {
				t.Errorf("goes on saying %q", snap.Activity)
			}
			if got, err := os.ReadFile(filepath.Join(dir, "Show.tar.enc")); len(got) != len(data) || err != nil {
				t.Errorf("has %d bytes, %v", len(got), err)
			}
		})
	}
}

// Only the size can tell, where there is no MD5.
func TestOlderRcloneThatSendsTooLittle(t *testing.T) {
	data, dir := content(5000), t.TempDir()
	file, once := filepath.Join(dir, "Show.tar.enc"), filepath.Join(dir, "once")
	to := Rcat{Target: ":local:" + file, Size: int64(len(data)), Bin: wrapRclone(t, before176+`
[ $1 = lsjson ] && { rclone "$@" | sed 's/"md5": *"[0-9a-f]*"//'; exit; }
[ $1 = rcat ] && [ ! -e '`+once+`' ] && { touch '`+once+`'; head -c 100 > '`+file+`'; cat > /dev/null; exit; }`)}
	if same, err := to.Send(t.Context(), give(data)); same || err != nil {
		t.Errorf("sent: %v, %v", same, err)
	}
	if got, err := os.ReadFile(file); !bytes.Equal(got, data) {
		t.Errorf("has %d bytes, %v", len(got), err)
	}
}

// What can't be made again right away is left for a later try, if it is gone.
func TestDamagedAndNotSentAgain(t *testing.T) {
	data := content(5000)
	for name, denied := range map[string]bool{"deleted": false, "not deleted": true} {
		t.Run(name, func(t *testing.T) {
			d, flags := drivetest.Serve(t)
			d.Damage(1)
			if denied {
				d.Deny("*")
			}
			tr := NewTracker("", nil)
			_, err := Rcat{Bin: wrapRclone(t, ""), Flags: flags, Target: "gd:Show.tar.enc", Size: int64(len(data)), Once: true, Tracker: tr}.Send(t.Context(), give(data))
			if err == nil || !strings.Contains(err.Error(), "arrived damaged on the remote and ") || errors.Is(err, ErrDamaged) != denied || len(d.Paths(false)) > 0 != denied {
				t.Errorf("err = %v, and there is %q", err, d.Paths(false))
			}
			want := []string{"receive Show.tar.enc", "trash Show.tar.enc"}
			if denied {
				want = want[:1]
			}
			if did := d.Did(); !slices.Equal(did, want) || len(tr.Snapshot().Warnings) > 0 {
				t.Errorf("Google was asked to %q, and it warned %q", did, tr.Snapshot().Warnings)
			}
		})
	}
}

// Some services don't say that a file isn't there: it seems empty.
func TestDamagedWhereNothingIsMissing(t *testing.T) {
	data := content(5000)
	d, flags := drivetest.Serve(t)
	d.Damage(1)
	to := Rcat{Bin: wrapRclone(t, `[ $1 = cat ] && { rclone "$@" 2> /dev/null; exit 0; }`), Flags: flags, Target: "gd:Show.tar.enc", Size: int64(len(data))}
	if _, err := to.Send(t.Context(), give(data)); err != nil || !slices.Equal(d.Paths(false), []string{"Show.tar.enc"}) {
		t.Errorf("%v, and there is %q", err, d.Paths(false))
	}
}

// What another device put there is neither deleted nor replaced.
func TestDamagedAndThenAnotherIsThere(t *testing.T) {
	data, dir := content(5000), t.TempDir()
	file, sends := filepath.Join(dir, "Show.tar.enc"), 0
	tr := NewTracker("", nil)
	to := Rcat{Target: ":local:" + file, Size: int64(len(data)), Tracker: tr, Bin: wrapRclone(t, `[ $1 = rcat ] && {
cat > /dev/null; echo "from another device" > '`+file+`'; echo 'Failed to rcat: corrupted on transfer: md5 hashes differ' >&2; exit 1; }`)}
	_, err := to.Send(t.Context(), func(rcat func(io.Reader) error) error {
		sends++
		return rcat(bytes.NewReader(data))
	})
	if err == nil || !strings.Contains(err.Error(), "there is another file in its place") || errors.Is(err, ErrDamaged) || sends != 1 || len(tr.Snapshot().Warnings) > 0 {
		t.Errorf("sent %d times: %v, %q", sends, err, tr.Snapshot().Warnings)
	}
	if got, err := os.ReadFile(file); string(got) != "from another device\n" {
		t.Errorf("there is %q, %v", got, err)
	}
}

// If the second one doesn't get there, the first must not be left to count.
func TestDamagedAndThenTheNetworkFails(t *testing.T) {
	data := content(5000)
	for name, denied := range map[string]bool{"deleted": false, "not deleted": true} {
		t.Run(name, func(t *testing.T) {
			d, flags := drivetest.Serve(t)
			d.Damage(1)
			if denied {
				d.Deny("*")
			}
			once := filepath.Join(t.TempDir(), "once")
			bin := wrapRclone(t, `[ $1 = rcat ] && { [ -e '`+once+`' ] && { cat > /dev/null; echo 'connection reset by peer' >&2; exit 1; }; touch '`+once+`'; }`)
			_, err := Rcat{Bin: bin, Flags: flags, Target: "gd:Show.tar.enc", Size: int64(len(data))}.Send(t.Context(), give(data))
			if err == nil || errors.Is(err, ErrDamaged) != denied || strings.Contains(err.Error(), "connection reset") == denied || len(d.Paths(false)) > 0 != denied {
				t.Errorf("err = %v, and there is %q", err, d.Paths(false))
			}
		})
	}
}

func TestCancelOnceItArrivedDamaged(t *testing.T) {
	data := content(5000)
	for age, bin := range map[string]string{"new": wrapRclone(t, ""), "old": wrapRclone(t, before176)} {
		d, flags := drivetest.Serve(t)
		d.Damage(1)
		ctx, cancel := context.WithCancel(t.Context())
		_, err := Rcat{Bin: bin, Flags: flags, Target: "gd:Show.tar.enc", Size: int64(len(data))}.Send(ctx, func(rcat func(io.Reader) error) error {
			defer cancel()
			return rcat(bytes.NewReader(data))
		})
		if did := strings.Join(d.Did(), "; "); err != context.Canceled || did != "receive Show.tar.enc; trash Show.tar.enc" {
			t.Errorf("%s: %v, and Google was asked to %q", age, err, did)
		}
	}
}

// Cancelling while it is compared doesn't undo what was sent.
func TestCancelWhileComparing(t *testing.T) {
	data, dir := content(5000), t.TempDir()
	asked := filepath.Join(dir, "asked")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(asked); err == nil {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	tr := NewTracker("", nil)
	to := Rcat{Bin: wrapRclone(t, before176+"\n[ $1 = lsjson ] && { touch '"+asked+"'; exec sleep 30; }"), Target: ":local:" + dir + "/Show.tar.enc", Size: int64(len(data)), Tracker: tr}
	if same, err := to.Send(ctx, give(data)); same || err != nil {
		t.Errorf("sent: %v, %v", same, err)
	}
	if got := tr.Snapshot().Warnings; len(got) != 1 || !strings.HasSuffix(got[0], ": cancelled") {
		t.Errorf("warned %q", got)
	}
}

// Who has rclone not compare doesn't want it from aniCLI either.
func TestIgnoreChecksum(t *testing.T) {
	data := content(5000)
	for age, bin := range map[string]string{"new": wrapRclone(t, ""), "old": wrapRclone(t, before176)} {
		d, flags := drivetest.Serve(t)
		d.Damage(1)
		same, err := Rcat{Bin: bin, Flags: append(flags, "--ignore-checksum"), Target: "gd:Show.tar.enc", Size: int64(len(data)), TellsMD5: true}.Send(t.Context(), give(data))
		if same || err != nil || strings.Join(d.Did(), ";") != "receive Show.tar.enc" {
			t.Errorf("%s: sent: %v, %v", age, same, err)
		}
	}
}

func TestWhichRclonesCompare(t *testing.T) {
	for says, want := range map[string]bool{
		"rclone v1.76.0": true, "rclone v1.76.1\n- os/version: arch": true, "rclone v1.77.0-beta.9001.abcdef": true, "rclone v2.0.0": true, "rclone v1.100.3": true,
		"rclone v1.75.2": false, "rclone v1.60.1-DEV": false, "": false, "another program": false,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "said"), []byte(says), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := comparesUploads(t.Context(), wrapRclone(t, "cat '"+dir+"/said'; exit")); got != want {
			t.Errorf("%q compares: %v", says, got)
		}
	}
	if comparesUploads(t.Context(), "/nowhere/rclone") {
		t.Error("one that isn't there compares")
	}
}

// An episode that waits on the remote is read from there into the container,
// where nothing would tell that it is damaged.
func TestParkedEpisodeThatArrivesDamaged(t *testing.T) {
	d, flags := drivetest.Serve(t)
	d.Damage(1)
	ep, data := filepath.Join(t.TempDir(), "enc-0.mkv"), content(300<<10)
	if err := os.WriteFile(ep, data, 0o600); err != nil {
		t.Fatal(err)
	}
	tr := NewTracker("", nil)
	s, err := NewRcloneScratchSession("gd:tmp", wrapRclone(t, ""), flags, "", tr)
	if err != nil {
		t.Fatal(err)
	}
	size, open, err := s.StageEncodedFile(t.Context(), ep, "enc-0.mkv", "Show/ep1.mkv")
	if err != nil || size != int64(len(data)) {
		t.Fatal(size, err)
	}
	rc, err := open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	if cerr := rc.Close(); err != nil || cerr != nil || !bytes.Equal(got, data) {
		t.Errorf("read %d bytes, %v, %v", len(got), err, cerr)
	}
	if _, err := os.Stat(ep); !os.IsNotExist(err) {
		t.Errorf("the one on this device: %v", err)
	}
	if warned := tr.Snapshot().Warnings; len(warned) != 1 || !strings.HasPrefix(warned[0], "Show/ep1.mkv arrived damaged") {
		t.Errorf("warned %q", warned)
	}
	if trash := d.Paths(true); len(trash) > 0 {
		t.Errorf("the trash has %q", trash)
	}
}
