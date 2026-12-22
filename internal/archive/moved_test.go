package archive_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/archive"
)

// What is open when a container moves is read on from where it went, and what
// was kept with its old path still opens.
func TestReadsFollowAMove(t *testing.T) {
	ep := makePattern(20<<20, 5)
	for _, how := range []string{"serve", "pool", "cat"} {
		t.Run(how, func(t *testing.T) {
			s := newAccounts(t, 3)
			s.upload(map[string]string{"ep1.mkv": string(ep), "ep2.mkv": "dois"}, archive.IfExistsAdd)
			switch how {
			case "pool":
				archive.EnableWarmServePool(true)
				t.Cleanup(func() { archive.EnableWarmServePool(false) })
			case "cat":
				s.opts.RcloneBin = fakeRclone(t, `[ "$1" = serve ] && exit 1`)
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
			stream, err := src.OpenBufferedFullStream(ctx, archive.RemoteStreamOptions{ChunkSizeBytes: 256 << 10, RAMBufferBytes: 1 << 20})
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
			if n, err := io.ReadFull(stream, got[1<<20:]); err != nil || !bytes.Equal(got, whole) {
				t.Errorf("a stream in many requests: %d bytes, %v", n, err)
			}
			// A single `rclone cat` has the file open, wherever it is.
			if want := s.at(1, "Letra S/Show.tar.enc"); src.Target() != want && how != "cat" {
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
			if got := s.restored(old); got["Show/ep2.mkv"] != "dois" || len(got) != 2 {
				t.Errorf("restored %d files by the old path", len(got))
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
	s.put(1, "Letra S/Solto/ep.mkv", "video")
	for _, rel := range []string{"Letra S/Solto/ep.mkv", "Letra S/Solto"} {
		e, err := archive.StatRemotePath(t.Context(), "", nil, s.at(0, rel))
		if err != nil || e.RemotePath != s.at(1, rel) || e.IsDir == strings.HasSuffix(rel, ".mkv") {
			t.Errorf("%s: %+v, %v", rel, e, err)
		}
	}
	if _, err := archive.StatRemotePath(t.Context(), "", nil, s.at(0, "Letra S/nada")); !archive.IsRemoteNotFound(err) {
		t.Errorf("what is nowhere: %v", err)
	}
	if _, err := archive.StatRemotePath(t.Context(), "", nil, "conta1:fora/ep.mkv"); !archive.IsRemoteNotFound(err) {
		t.Errorf("outside the backup: %v", err)
	}
}
