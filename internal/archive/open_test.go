package archive_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/archive"
)

// useDaemon has the folders be listed by the rclone that reads the files, as in
// the interface.
func useDaemon(t *testing.T) {
	usePool(t)
	archive.EnableRemoteListDaemon(true)
	t.Cleanup(func() { archive.EnableRemoteListDaemon(false) })
}

// replace puts another container where p has its own, a day later.
func (p *provider) replace(files ...string) {
	p.t.Helper()
	at := filepath.Join(p.dir, "Letra S", "Show.tar.enc")
	writeContainer(p.t, at, files...)
	if err := os.Chtimes(at, time.Time{}, time.Now().Add(24*time.Hour)); err != nil {
		p.t.Fatal(err)
	}
}

// noneRuns makes sure that each rclone that was started to serve files is gone.
func (p *provider) noneRuns() {
	p.t.Helper()
	for _, line := range p.ran("rcd", "serve", "cat") {
		pid, _ := strconv.Atoi(strings.Fields(line)[0])
		if err := syscall.Kill(pid, 0); err == nil {
			p.t.Errorf("still runs: %s", line)
		}
	}
}

func (p *provider) open(opts archive.PlaybackOptions) *archive.Playback {
	p.t.Helper()
	opts.Password, opts.RcloneBin = partsPass, p.bin
	pb, err := archive.OpenPlayback(p.t.Context(), p.target, opts)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = pb.Close() })
	return pb
}

func readAll(t *testing.T, pb *archive.Playback, name string) string {
	t.Helper()
	found := pb.Entries("Show/" + name)
	if len(found) != 1 {
		t.Fatalf("%d entries for %s", len(found), name)
	}
	rc, err := pb.OpenEntryAt(t.Context(), found[0], 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

// The files of a container stay open from the reading of their indexes: one
// rclone does it all, and nothing is asked for twice.
func TestContainerIsOpenedOnce(t *testing.T) {
	ep1, ep2 := string(makePattern(3<<20, 1)), string(makePattern(2<<20, 2))
	for _, pooled := range []bool{true, false} {
		t.Run(fmt.Sprintf("pooled=%t", pooled), func(t *testing.T) {
			p := newProvider(t, true, "ep1.mkv", ep1)
			writeContainer(t, filepath.Join(p.dir, "Letra S", "Show.part2.tar.enc"), "ep2.mkv", ep2)
			if pooled {
				usePool(t)
			}
			pb := p.open(archive.PlaybackOptions{})
			atOpening := p.asked()
			for name, want := range map[string]string{"ep1.mkv": ep1, "ep2.mkv": ep2} {
				if got := readAll(t, pb, name); got != want {
					t.Errorf("%s: read %d bytes, not what was sent", name, len(got))
				}
			}
			if asked := p.asked(); len(asked) != 2 {
				t.Errorf("asked for %q to read two files, and %q before", asked, atOpening)
			}
			if slices.Contains(atOpening, "0-15") {
				t.Errorf("looked at the start again: %q", atOpening)
			}
			rclones := 2 // one for each file
			if pooled {
				rclones = 1
			}
			if ran := p.ran("rcd", "serve", "cat"); len(ran) != rclones || len(p.ran("rcd")) != rclones {
				t.Errorf("ran %q", ran)
			}
		})
	}
}

// With the size unknown, its answer comes together with the start of the file.
func TestUnknownSizeIsAskedForWithTheStart(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(3<<20, 1)))
	both := make(chan struct{})
	p.answers(func(_ http.ResponseWriter, start, _ int64) bool {
		if start == 0 {
			close(both) // asked for once
		}
		return false
	})
	if pb := p.open(archive.PlaybackOptions{}); len(pb.Entries()) != 1 {
		t.Errorf("found %d files", len(pb.Entries()))
	}
	select {
	case <-both:
	default:
		t.Error("the start wasn't asked for")
	}
	asked := p.asked()
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"-32", "0-65535"}) {
		t.Errorf("asked for %q", asked)
	}
}

// A container that its folder lists as it was when its index was read isn't
// looked at again: the first thing asked for is what is wanted of it.
func TestKnownContainerIsReadRightAway(t *testing.T) {
	ep1 := string(makePattern(3<<20, 1))
	for _, how := range []string{"played", "restored"} {
		t.Run(how, func(t *testing.T) {
			p := newProvider(t, how == "restored", "ep1.mkv", ep1) // with an index, only its ends are read
			useDaemon(t)
			opts := archive.PeekOptions{Password: partsPass, RcloneBin: p.bin}
			if how == "restored" {
				opts.KnownSize = p.size()
			}
			idx, err := archive.Peek(t.Context(), p.target, opts)
			if err != nil {
				t.Fatal(err)
			}
			p.asked()
			if how == "played" {
				pb := p.open(archive.PlaybackOptions{Index: idx, KnownSize: idx.CipherSize})
				if asked := p.asked(); len(asked) != 0 {
					t.Errorf("opening it asked for %q", asked)
				}
				if got := readAll(t, pb, "ep1.mkv"); got != ep1 {
					t.Errorf("read %d bytes, not what was sent", len(got))
				}
			} else {
				dest := t.TempDir()
				p.mustRestore(dest, func(o *archive.RestoreOptions) { o.Index = idx })
				if readTree(t, dest)["Show/ep1.mkv"] != ep1 {
					t.Error("restored something else")
				}
			}
			if asked := p.asked(); len(asked) != 1 {
				t.Errorf("asked for %q", asked)
			}
			if ran := p.ran("rcd", "serve", "cat", "lsjson"); len(ran) != 1 {
				t.Errorf("ran %q", ran)
			}
		})
	}
}

// Another container of the same size may have taken its place, before it is
// opened or right after: what comes is all of that one, and never what the old
// key makes of it.
func TestKnownContainerThatWasReplaced(t *testing.T) {
	was, is := string(makePattern(3<<20, 1)), string(makePattern(3<<20, 2))
	for _, when := range []string{"before", "after", "before a restore"} {
		for _, daemon := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, daemon=%t", when, daemon), func(t *testing.T) {
				archive.OnRenewPause(t, func() {})
				p := newProvider(t, false, "ep1.mkv", was)
				if daemon {
					useDaemon(t)
				}
				idx, err := archive.Peek(t.Context(), p.target, archive.PeekOptions{Password: partsPass, RcloneBin: p.bin})
				if err != nil {
					t.Fatal(err)
				}
				known := archive.PlaybackOptions{Index: idx, KnownSize: idx.CipherSize}
				var pb *archive.Playback
				if when == "after" {
					pb = p.open(known)
				}
				size := p.size()
				p.replace("ep1.mkv", is)
				if p.size() != size {
					t.Fatal("the other has another size")
				}
				switch when {
				case "before":
					pb = p.open(known)
				case "before a restore":
					dest := t.TempDir()
					p.mustRestore(dest, func(o *archive.RestoreOptions) { o.Index = idx })
					if readTree(t, dest)["Show/ep1.mkv"] != is {
						t.Error("restored something else")
					}
					return
				}
				if got := readAll(t, pb, "ep1.mkv"); got != is {
					t.Errorf("read %d bytes, not what is there", len(got))
				}
			})
		}
	}
}

// A whole restore opens the container while it still looks for its parts, and
// leaves no rclone behind if there are any.
func TestWholeRestoreOpensWhileListing(t *testing.T) {
	ep1 := string(makePattern(3<<20, 1))
	for _, parts := range []bool{false, true} {
		t.Run(fmt.Sprintf("parts=%t", parts), func(t *testing.T) {
			p := newProvider(t, true, "ep1.mkv", ep1)
			want := map[string]string{"Show/ep1.mkv": ep1}
			if parts {
				writeContainer(t, filepath.Join(p.dir, "Letra S", "Show.part2.tar.enc"), "ep2.mkv", "two")
				want["Show/ep2.mkv"] = "two"
			}
			opened, late := filepath.Join(t.TempDir(), "opened"), filepath.Join(t.TempDir(), "late")
			p.answers(func(http.ResponseWriter, int64, int64) bool {
				_ = os.WriteFile(opened, nil, 0o644)
				return false
			})
			p.bin = fakeRclone(t, fmt.Sprintf(`echo "$$ $all" >> %q
if [ "$1" = lsjson ]; then
  n=0
  while [ ! -e %q ]; do
    n=$((n+1)); [ $n -gt 100 ] && { echo late > %q; break; }
    sleep 0.05
  done
fi`, p.calls, opened, late))
			dest := t.TempDir()
			p.mustRestore(dest, func(o *archive.RestoreOptions) { o.KnownSize = 0 })
			if _, err := os.Stat(late); err == nil {
				t.Error("the container was only opened once the folder had been listed")
			}
			for name, data := range want {
				if readTree(t, dest)[name] != data {
					t.Errorf("%s isn't what was sent", name)
				}
			}
			p.noneRuns()
		})
	}
}

// To give up on a file says nothing about the rclone that all of them share.
func TestGivingUpKeepsTheSharedRclone(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(3<<20, 1)))
	usePool(t)
	asked, end := make(chan struct{}, 8), make(chan struct{})
	t.Cleanup(func() { close(end) })
	p.answers(func(http.ResponseWriter, int64, int64) bool {
		asked <- struct{}{}
		<-end
		return true
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		src, err := archive.OpenRemoteStreamSource(ctx, p.target, p.bin, nil, p.size())
		if err == nil {
			_ = src.Close()
		}
		done <- err
	}()
	<-asked
	cancel()
	<-done
	p.answers(nil)
	p.stream()
	if ran := p.ran("rcd", "serve", "cat"); len(ran) != 1 {
		t.Errorf("ran %q", ran)
	}
}

// What was opened to read an index is closed if it isn't kept.
func TestFilesThatAreNotKeptAreClosed(t *testing.T) {
	part2 := func(p *provider) string { return filepath.Join(p.dir, "Letra S", "Show.part2.tar.enc") }
	t.Run("left out", func(t *testing.T) {
		ep1 := string(makePattern(100_000, 1))
		p := newProvider(t, true, "ep1.mkv", ep1)
		whole, err := os.ReadFile(filepath.Join(p.dir, "Letra S", "Show.tar.enc"))
		if err != nil {
			t.Fatal(err)
		}
		// Cut where its end looks like that of a whole one, now and then.
		for cut := len(whole) / 2 / 16 * 16; ; cut -= 16 {
			if err := os.WriteFile(part2(p), whole[:cut], 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.Peek(t.Context(), part2(p), archive.PeekOptions{Password: partsPass}); err == nil {
				break
			}
		}
		pb := p.open(archive.PlaybackOptions{})
		if len(pb.Index.Warnings) != 1 || readAll(t, pb, "ep1.mkv") != ep1 {
			t.Errorf("opened with %q", pb.Index.Warnings)
		}
		_ = pb.Close()
		p.noneRuns()
	})
	t.Run("fails", func(t *testing.T) {
		p := newProvider(t, true, "ep1.mkv", "one")
		writeContainer(t, part2(p), "ep2.mkv", "two")
		writeContainer(t, filepath.Join(p.dir, "Letra S", "Show.part3.tar.enc"), "ep3.mkv", "three")
		p.refuse = "part2"
		if pb, err := archive.OpenPlayback(t.Context(), p.target, archive.PlaybackOptions{Password: partsPass, RcloneBin: p.bin}); err == nil {
			_ = pb.Close()
			t.Error("opened without one of its parts")
		}
		p.noneRuns()
	})
}

// A server that reads little ahead is good for an index, not for a film.
func TestFilmsAreNotReadThroughAPeeksServer(t *testing.T) {
	ep1 := string(makePattern(3<<20, 1))
	p := newProvider(t, true, "ep1.mkv", ep1)
	p.target = "web,no_slash=false:Letra S/Show.tar.enc" // which the shared rclone refuses
	pb := p.open(archive.PlaybackOptions{})
	if readAll(t, pb, "ep1.mkv") != ep1 {
		t.Error("read something else")
	}
	_ = pb.Close()
	p.noneRuns()
	ran := p.ran("rcd", "serve", "cat")
	if len(ran) != 2 || !strings.Contains(ran[0], "--vfs-read-chunk-size-limit 64K") || !strings.Contains(ran[1], "--vfs-read-chunk-size-limit off") {
		t.Errorf("ran %q", ran)
	}
}

// Showing a folder starts the rclone that its containers are then read with.
func TestFolderThatIsShownStartsTheSharedRclone(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", "one")
	useDaemon(t)
	archive.PrewarmServeDir(t.Context(), "web:Letra S", p.bin, nil)
	waitFor(t, func() bool { return len(p.ran("rcd", "serve")) > 0 })
	p.open(archive.PlaybackOptions{})
	if ran := p.ran("rcd", "serve", "cat", "lsjson"); len(ran) != 1 || !strings.Contains(ran[0], " rcd ") {
		t.Errorf("ran %q", ran)
	}
}
