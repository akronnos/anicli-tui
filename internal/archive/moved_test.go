package archive_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/archive"
)

// What is open when a container moves is read on from where it went, and what
// was kept with its old path still opens.
func TestReadsFollowAMove(t *testing.T) {
	ep := makePattern(20<<20, 5)
	for _, how := range []string{"rcd", "pool", "serve", "cat"} {
		t.Run(how, func(t *testing.T) {
			s := newAccounts(t, 3)
			s.upload(map[string]string{"ep1.mkv": string(ep), "ep2.mkv": "two"}, archive.IfExistsAdd)
			pids := filepath.Join(t.TempDir(), "pids")
			switch how {
			case "rcd":
				s.opts.RcloneBin = fakeRclone(t, fmt.Sprintf(`[ "$1" = rcd ] && echo $$ >> %q`, pids))
			case "pool":
				archive.EnableWarmServePool(true)
				t.Cleanup(func() { archive.EnableWarmServePool(false) })
			case "serve":
				s.opts.RcloneBin = fakeRclone(t, `[ "$1" = rcd ] && exit 1`)
			case "cat":
				s.opts.RcloneBin = fakeRclone(t, `case "$1" in serve|rcd) exit 1;; esac`)
			}
			old, ctx := s.at(0, "Letra S/Show.tar.enc"), t.Context()
			open := func(target string, idx *archive.ArchiveIndex) *archive.Playback {
				t.Helper()
				pb, err := archive.OpenPlayback(ctx, target, archive.PlaybackOptions{Password: partsPass, RcloneBin: s.opts.RcloneBin, Index: idx})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = pb.Close() })
				return pb
			}
			read := func(pb *archive.Playback, off int64) {
				t.Helper()
				start := time.Now()
				rc, err := pb.OpenEntryAt(ctx, pb.Entries("Show/ep1.mkv")[0], off)
				if err != nil {
					t.Fatal(err)
				}
				defer rc.Close()
				if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, ep[off:]) {
					t.Errorf("read %d bytes from %d on, %v", len(got), off, err)
				}
				if d := time.Since(start); d > 20*time.Second { // giving up on a file takes longer
					t.Errorf("took %s", d)
				}
				t.Logf("read from %d on in %s", off, time.Since(start).Round(time.Millisecond))
			}

			pb := open(old, nil)
			src, err := archive.OpenRemoteStreamSource(ctx, old, s.opts.RcloneBin, nil, pb.Index.CipherSize)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			whole, _ := os.ReadFile(filepath.Join(s.dirs[0], "Letra S", "Show.tar.enc"))
			stream, err := src.OpenRangeStream(ctx, 0, src.Size(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			got := make([]byte, len(whole))
			if _, err := io.ReadFull(stream, got[:1<<20]); err != nil {
				t.Fatal(err)
			}
			read(pb, 1000)

			s.mustMove(old, 1)
			// What has the file open goes on reading it, until it has to ask
			// for it again, as when its rclone is gone.
			followed := how == "rcd"
			if how == "rcd" {
				raw, _ := os.ReadFile(pids)
				for _, f := range strings.Fields(string(raw)) {
					pid, _ := strconv.Atoi(f)
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			if n, err := io.ReadFull(stream, got[1<<20:]); err != nil || !bytes.Equal(got, whole) {
				t.Errorf("a stream that was open: %d bytes, %v", n, err)
			}
			if want := s.at(1, "Letra S/Show.tar.enc"); followed && src.Target() != want {
				t.Errorf("reads %s", src.Target())
			}
			read(pb, 5<<20)
			s.mustMove(old, 2) // and again, with the same things open
			read(pb, 7<<20)

			start := time.Now()
			idx := pb.Index
			pb = open(old, idx)
			t.Logf("opened by the old path in %s", time.Since(start).Round(time.Millisecond))
			if want := s.at(2, "Letra S/Show.tar.enc"); pb.Index.Target != want {
				t.Errorf("says that it is %s", pb.Index.Target)
			}
			read(pb, 9<<20)
			if got := s.restored(old); got["Show/ep2.mkv"] != "two" || len(got) != 2 {
				t.Errorf("restored %d files by the old path", len(got))
			}
			res, err := archive.Restore(ctx, old, archive.RestoreOptions{DestDir: t.TempDir(), Password: partsPass, RcloneBin: s.opts.RcloneBin, Index: idx})
			if want := s.at(2, "Letra S/Show.tar.enc"); err != nil || res.Files != 2 || res.Target != want {
				t.Errorf("restored %+v, %v", res, err)
			}
		})
	}
}

// Another container with the same name and size isn't the one that was open.
func TestReadsDontFollowAnother(t *testing.T) {
	s := newAccounts(t, 2)
	files := map[string][]byte{"Show/ep.mkv": makePattern(3<<20, 1)}
	path := func(i int) string { return filepath.Join(s.dirs[i], "Letra S", "Show.tar.enc") }
	for i := range 2 {
		buildTestArchiveFile(t, path(i), partsPass, files, []string{"Show/ep.mkv"}) // with another salt
	}
	st, err := os.Stat(path(0))
	if err != nil {
		t.Fatal(err)
	}
	var srcs []*archive.RemoteSource
	for _, size := range []int64{0, st.Size()} { // known or not, which changes what is read first
		src, err := archive.OpenRemoteSource(t.Context(), s.at(0, "Letra S/Show.tar.enc"), "", nil, size)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		srcs = append(srcs, src)
	}
	if err := os.Remove(path(0)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Go(func() {
			if n, err := src.ReadAtContext(ctx, make([]byte, 1<<20), 1<<20); err == nil {
				t.Errorf("%d: read %d bytes of another", i, n)
			}
			if src.Target() != s.at(0, "Letra S/Show.tar.enc") {
				t.Errorf("%d: reads %s", i, src.Target())
			}
		})
	}
	wg.Wait()
}

func TestStatFollowsAMove(t *testing.T) {
	s := newAccounts(t, 2)
	s.put(1, "Letra S/Loose/ep.mkv", "video")
	for _, rel := range []string{"Letra S/Loose/ep.mkv", "Letra S/Loose"} {
		e, err := archive.StatRemotePath(t.Context(), "", nil, s.at(0, rel))
		if err != nil || e.RemotePath != s.at(1, rel) || e.IsDir == strings.HasSuffix(rel, ".mkv") {
			t.Errorf("%s: %+v, %v", rel, e, err)
		}
	}
	if _, err := archive.StatRemotePath(t.Context(), "", nil, s.at(0, "Letra S/nothing")); !archive.IsRemoteNotFound(err) {
		t.Errorf("what is nowhere: %v", err)
	}
	if _, err := archive.StatRemotePath(t.Context(), "", nil, "account1:outside/ep.mkv"); !archive.IsRemoteNotFound(err) {
		t.Errorf("outside the backup: %v", err)
	}
}
