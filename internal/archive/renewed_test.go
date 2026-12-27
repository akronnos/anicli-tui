package archive_test

import (
	"bytes"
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
	"anicli-tui/internal/transfer"
)

// Files that follow each other in one of the container's files are read with a
// single request, past an old copy of a file that isn't large.
func TestJoinReadsEachStretchOnce(t *testing.T) {
	const mb = 1 << 20
	eps := []string{string(makePattern(3*mb, 1)), string(makePattern(3*mb, 2)), string(makePattern(3*mb, 3)), string(makePattern(9*mb, 4)), string(makePattern(3*mb, 5))}
	p := newProvider(t, false, "ep1.mkv", eps[0], "ep2.mkv", "old"+eps[1], "ep3.mkv", eps[2], "ep4.mkv", eps[3], "ep5.mkv", eps[4])
	writeContainer(t, filepath.Join(p.dir, "Letra S", "Show.part2.tar.enc"), "ep2.mkv", eps[1], "ep4.mkv", eps[3][1:])
	here := t.TempDir()
	conf, _ := os.ReadFile(os.Getenv("RCLONE_CONFIG"))
	useConfig(t, string(conf)+"[here]\ntype = alias\nremote = "+here+"\n")
	archive.SetBackupRemotes([]string{"web:", "here:"})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	if _, err := archive.Peek(t.Context(), p.target, archive.PeekOptions{Password: partsPass, RcloneBin: p.bin}); err != nil { // so that the index isn't among what is asked for
		t.Fatal(err)
	}
	p.asked()

	bin := fakeRclone(t, `[ "$1" = deletefile ] && exit 0`) // a web server lets nobody delete
	err := archive.Join(t.Context(), p.target, archive.JoinOptions{DeleteOptions: archive.DeleteOptions{RcloneBin: bin}, Password: partsPass, To: "here:"})
	if err != nil {
		t.Fatal(err)
	}
	var long []int64
	for _, r := range p.asked() {
		var start, end int64
		if _, err := fmt.Sscanf(r, "%d-%d", &start, &end); err == nil && end-start > 100<<10 {
			long = append(long, (end-start)/mb)
		}
	}
	slices.Sort(long) // some are asked for at once
	// 1 to 3 with the old 2, the new 2 and 4, and the 5: the old 4 is too large to read past.
	if !slices.Equal(long, []int64{3, 9, 12}) {
		t.Errorf("read stretches of %d MiB", long)
	}
	dest := t.TempDir()
	if _, err := archive.Restore(t.Context(), "here:"+showRel, archive.RestoreOptions{DestDir: dest, Password: partsPass}); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dest); !sameTree(got, map[string]string{"ep1.mkv": eps[0], "ep2.mkv": eps[1], "ep3.mkv": eps[2], "ep4.mkv": eps[3][1:], "ep5.mkv": eps[4]}) {
		t.Errorf("restored %d files, not what was sent", len(got))
	}
}

// What is open when the parts of a container are joined is read on from the new file.
func TestReadsGoOnAcrossAJoin(t *testing.T) {
	ep := makePattern(20<<20, 5)
	for _, how := range []string{"rcd", "pool", "serve", "cat"} {
		t.Run(how, func(t *testing.T) {
			s := newAccounts(t, 2)
			s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
			s.upload(map[string]string{"ep2.mkv": string(ep)}, archive.IfExistsAdd)
			pids, calls := filepath.Join(t.TempDir(), "pids"), filepath.Join(t.TempDir(), "calls")
			listings := func() (n int) {
				raw, _ := os.ReadFile(calls)
				for line := range strings.Lines(string(raw)) {
					if strings.HasPrefix(line, "lsjson") && !strings.Contains(line, "--stat") {
						n++
					}
				}
				return n
			}
			switch how {
			case "rcd":
				s.opts.RcloneBin = fakeRclone(t, fmt.Sprintf(`[ "$1" = rcd ] && echo $$ >> %q`, pids))
			case "pool":
				archive.EnableWarmServePool(true)
				t.Cleanup(func() { archive.EnableWarmServePool(false) })
			case "serve":
				s.opts.RcloneBin = fakeRclone(t, `[ "$1" = rcd ] && exit 1`)
			case "cat":
				s.opts.RcloneBin = fakeRclone(t, fmt.Sprintf(`echo "$all" >> %q; case "$1" in serve|rcd) exit 1;; cat) echo $$ >> %q;; esac`, calls, pids))
			}
			show, ctx := s.at(0, showRel), t.Context()
			pb, err := archive.OpenPlayback(ctx, show, archive.PlaybackOptions{Password: partsPass, RcloneBin: s.opts.RcloneBin})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pb.Close() })
			e := pb.Entries("Show/ep2.mkv")[0]
			open := func(off int64) io.ReadCloser {
				t.Helper()
				rc, err := pb.OpenEntryAt(ctx, e, off)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = rc.Close() })
				return rc
			}
			read := func(off int64) {
				t.Helper()
				start := time.Now()
				if got, err := io.ReadAll(open(off)); err != nil || !bytes.Equal(got, ep[off:]) {
					t.Errorf("read %d bytes from %d on, %v", len(got), off, err)
				}
				t.Logf("read from %d on in %s", off, time.Since(start).Round(time.Millisecond))
			}
			streams, got := []io.ReadCloser{open(0), open(0)}, make([]byte, len(ep))
			for _, stream := range streams {
				if _, err := io.ReadFull(stream, got[:1<<20]); err != nil {
					t.Fatal(err)
				}
			}

			s.mustJoin(show, func(o *archive.JoinOptions) { o.RcloneBin = "" })
			s.want("1:" + showRel)
			raw, _ := os.ReadFile(pids) // or they go on with the file that they have open
			for _, f := range strings.Fields(string(raw)) {
				pid, _ := strconv.Atoi(f)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			for i, stream := range streams {
				before := listings()
				if n, err := io.ReadFull(stream, got[1<<20:]); err != nil || !bytes.Equal(got, ep) {
					t.Errorf("a stream that was open: %d bytes, %v", n, err)
				}
				if i > 0 && listings() != before {
					t.Error("the second one looks for the new file again")
				}
				clear(got[1<<20:])
			}
			read(5 << 20)
			// And again, on the other remote.
			writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep3.mkv", "three")
			s.mustJoin(show, func(o *archive.JoinOptions) { o.RcloneBin, o.To = "", s.remotes[1] })
			s.want("2:" + showRel)
			read(7 << 20)
			// Another aniCLI makes it anew, and it isn't there for a moment.
			if err := os.Remove(s.onDisk(1, showRel)); err != nil {
				t.Fatal(err)
			}
			archive.OnRenewPause(t, func() {
				writeContainer(t, s.onDisk(1, showRel), "ep0.mkv", "zero", "ep2.mkv", string(ep))
			})
			read(9 << 20)
			archive.OnRenewPause(t, func() { t.Error("it is there") })
			writeContainer(t, s.onDisk(1, showRel), "ep0.mkv", string(makePattern(len(ep), 6)), "ep2.mkv", string(ep))
			read(11 << 20)
		})
	}
}

// So does a restore, which skips what it has.
func TestRestoreGoesOnAcrossAJoin(t *testing.T) {
	archive.NothingAhead(t) // or the second is there before
	s := newAccounts(t, 1)
	eps := map[string]string{"ep1.mkv": string(makePattern(6<<20, 1)), "ep2.mkv": string(makePattern(6<<20, 2))}
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", eps["ep1.mkv"])
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep2.mkv", eps["ep2.mkv"])
	show, dest := s.at(0, showRel), t.TempDir()
	tr, done := transfer.NewTracker("", nil), make(chan error, 1)
	var res archive.RestoreResult
	go func() {
		var err error
		res, err = archive.Restore(t.Context(), show, archive.RestoreOptions{DestDir: dest, Password: partsPass, Tracker: tr, RcloneFlags: []string{"--bwlimit", "4M"}})
		done <- err
	}()
	waitFor(t, func() bool { return tr.Snapshot().DoneBytes > 0 })
	tr.Pause()
	s.mustJoin(show, nil)
	tr.Resume()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dest); !sameTree(got, eps) {
		t.Errorf("restored %d files, not what was sent", len(got))
	}
	if snap := tr.Snapshot(); snap.Stage != transfer.StageDone || snap.Err != nil || snap.DoneFiles != 2 || snap.TotalFiles != 2 || res.Files != 1 || res.Skipped != 1 {
		t.Errorf("told %+v (%+v)", snap, res)
	}
}

// A container that takes the name of another while that is read has other bytes
// in the same places.
func TestReadsNoticeAReplacement(t *testing.T) {
	ep1, ep2 := string(makePattern(8<<20, 3)), string(makePattern(4<<20, 4))
	for name, now := range map[string][]string{
		"of the same size":  {"ep1.mkv", ep1, "ep2.mkv", ep2},
		"longer":            {"ep0.mkv", ep2, "ep1.mkv", ep1, "ep2.mkv", ep2},
		"with another file": {"ep1.mkv", ep2, "ep2.mkv", ep2},
	} {
		for _, how := range []string{"restore", "restore it all", "play", "play without servers", "stream"} {
			t.Run(how+" "+name, func(t *testing.T) {
				p := newProvider(t, how == "restore", "ep1.mkv", ep1, "ep2.mkv", ep2) // the other way is without an index
				path := filepath.Join(p.dir, "Letra S", "Show.tar.enc")
				whole, _ := os.ReadFile(path)
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				at := st.ModTime() // the size tells
				if name == "of the same size" {
					at = at.Add(time.Minute)
				}
				p.answers(func(w http.ResponseWriter, start, end int64) bool {
					if end-start < 1<<20 {
						return false
					}
					p.answers(nil)
					w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(whole)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(whole[start : start+3<<20])
					if how == "restore" { // the same way, which has the same size
						if err := os.Remove(path); err != nil {
							t.Error(err)
						}
						tree := map[string]string{}
						for i := 0; i < len(now); i += 2 {
							tree[now[i]] = now[i+1]
						}
						if _, err := archive.Upload(t.Context(), nil, planOf(t, tree), transfer.StreamOptions{RemoteDir: ":local:" + p.dir, Password: partsPass, DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
							t.Error(err)
						}
					} else {
						writeContainer(t, path, now...)
					}
					if st, err := os.Stat(path); err != nil || name == "of the same size" != (st.Size() == int64(len(whole))) {
						t.Errorf("%+v, %v", st, err)
					}
					_ = os.Chtimes(path, at, at)
					panic(http.ErrAbortHandler)
				})
				switch how {
				case "restore", "restore it all":
					dest := t.TempDir()
					p.mustRestore(dest, nil)
					got, want := readTree(t, dest), map[string]string{"ep1.mkv": ep1, "ep2.mkv": ep2}
					delete(got, "Show/ep0.mkv")
					if name == "with another file" {
						want["ep1.mkv"] = ep2
					}
					if !sameTree(got, want) {
						t.Error("restored something else")
					}
				case "play", "play without servers":
					if how != "play" {
						// Without a second try of its own, which would ask for the path again.
						p.bin = fakeRclone(t, `case "$1" in serve|rcd) exit 1;; cat) exec rclone "$@" --low-level-retries 1;; esac`)
					}
					pb, err := archive.OpenPlayback(t.Context(), p.target, archive.PlaybackOptions{Password: partsPass, RcloneBin: p.bin})
					if err != nil {
						t.Fatal(err)
					}
					defer pb.Close()
					rc, err := pb.OpenEntryAt(t.Context(), pb.Entries("Show/ep1.mkv")[0], 1000)
					if err != nil {
						t.Fatal(err)
					}
					defer rc.Close()
					got, err := io.ReadAll(rc)
					if name == "with another file" {
						if err == nil || !strings.Contains(err.Error(), "replaced by another") || !strings.HasPrefix(ep1[1000:], string(got)) {
							t.Errorf("read %d bytes of another file, %v", len(got), err)
						}
					} else if err != nil || string(got) != ep1[1000:] {
						t.Errorf("read %d bytes, %v", len(got), err)
					}
				case "stream": // of what isn't a container for this
					src := p.stream()
					rc, err := src.OpenRangeStream(t.Context(), 0, src.Size(), nil)
					if err != nil {
						t.Fatal(err)
					}
					defer rc.Close()
					if got, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "replaced by another") || !bytes.HasPrefix(whole, got) {
						t.Errorf("read %d bytes, %v", len(got), err)
					}
					if _, err := src.ReadAt(make([]byte, 1000), 5<<20); err == nil || !strings.Contains(err.Error(), "replaced by another") {
						t.Errorf("read a block of it: %v", err)
					}
				}
			})
		}
	}
}

// A restore says so when what it reads is gone and nothing takes its place.
func TestRestoreOfWhatIsDeleted(t *testing.T) {
	archive.NothingAhead(t) // or the second is there before
	archive.OnRenewPause(t, func() {})
	s := newAccounts(t, 1)
	// Longer than what rclone lets through at once in spite of the limit.
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", string(makePattern(8<<20, 1)))
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep2.mkv", "two")
	show, tr, done := s.at(0, showRel), transfer.NewTracker("", nil), make(chan error, 1)
	go func() {
		_, err := archive.Restore(t.Context(), show, archive.RestoreOptions{DestDir: t.TempDir(), Password: partsPass, Tracker: tr, RcloneFlags: []string{"--bwlimit", "2M"}})
		done <- err
	}()
	waitFor(t, func() bool { return tr.Snapshot().DoneBytes > 0 })
	tr.Pause()
	if err := os.RemoveAll(filepath.Join(s.dirs[0], "Letra S")); err != nil {
		t.Fatal(err)
	}
	tr.Resume()
	waitFor(t, func() bool { return tr.Snapshot().Activity == "The container changed: opening it again…" })
	select {
	case err := <-done:
		if snap := tr.Snapshot(); err == nil || snap.Stage != transfer.StageError || snap.Err == nil || snap.Activity != "" {
			t.Errorf("%v: told %+v", err, snap)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("still tries")
	}
}
