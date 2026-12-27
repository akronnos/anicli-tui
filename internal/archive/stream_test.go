package archive_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// provider is where a backup is kept, a web server that rclone reads as the
// remote "web:". It knows what it was asked for.
type provider struct {
	t      *testing.T
	dir    string
	target string // of the container that is there
	calls  string // the commands that rclone was run with
	bin    string

	mu     sync.Mutex
	ranges []string                                           // of the container that were asked for
	answer func(w http.ResponseWriter, start, end int64) bool // what to answer instead, if it says so
	refuse string                                             // what is in the name of files that can't be read

	tracker *transfer.Tracker // of what it is asked to do; may be nil
}

// newProvider has a container with files, in their order, and an index of its
// own if indexed.
func newProvider(t *testing.T, indexed bool, files ...string) *provider {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	p := &provider{t: t, dir: t.TempDir(), target: "web:Letra S/Show.tar.enc"}
	path := filepath.Join(p.dir, "Letra S", "Show.tar.enc")
	if indexed {
		tree := map[string]string{}
		for i := 0; i < len(files); i += 2 {
			tree[files[i]] = files[i+1]
		}
		opts := transfer.StreamOptions{RemoteDir: ":local:" + p.dir, Password: partsPass, DriveChunkSize: "8M"}
		if _, err := archive.Upload(t.Context(), nil, planOf(t, tree), opts, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
	} else {
		writeContainer(t, path, files...)
	}

	disk := http.FileServer(http.Dir(p.dir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, ".tar.enc") {
			disk.ServeHTTP(w, r)
			return
		}
		spec := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		p.mu.Lock()
		p.ranges = append(p.ranges, spec)
		answer := p.answer
		p.mu.Unlock()
		if p.refuse != "" && strings.Contains(r.URL.Path, p.refuse) {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if a, b, ok := strings.Cut(spec, "-"); ok && a != "" && answer != nil {
			start, _ := strconv.ParseInt(a, 10, 64)
			end, _ := strconv.ParseInt(b, 10, 64)
			if answer(w, start, end) {
				return
			}
		}
		disk.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	useConfig(t, "[web]\ntype = http\nurl = "+srv.URL+"/\n")
	p.calls = filepath.Join(t.TempDir(), "calls")
	p.bin = fakeRclone(t, fmt.Sprintf(`echo "$$ $all" >> %q`, p.calls))
	return p
}

// writeContainer writes one without an index of its own. files may have the
// same name twice.
func writeContainer(t *testing.T, path string, files ...string) {
	t.Helper()
	var plain, enc bytes.Buffer
	tw := tar.NewWriter(&plain)
	for i := 0; i < len(files); i += 2 {
		if err := tw.WriteHeader(&tar.Header{Name: "Show/" + files[i], Mode: 0o644, Size: int64(len(files[i+1])), ModTime: time.Unix(1700000000, 0)}); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(tw, files[i+1])
	}
	ew, err := crypto.NewEncryptWriter(&enc, partsPass)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tw.Close(), second(ew.Write(plain.Bytes())), ew.Close(), os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, enc.Bytes(), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func second(_ int, err error) error { return err }

func (p *provider) size() int64 {
	p.t.Helper()
	st, err := os.Stat(filepath.Join(p.dir, "Letra S", "Show.tar.enc"))
	if err != nil {
		p.t.Fatal(err)
	}
	return st.Size()
}

// asked returns the ranges asked for since the last time.
func (p *provider) asked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.ranges
	p.ranges = nil
	return out
}

func (p *provider) answers(f func(w http.ResponseWriter, start, end int64) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = f
}

// ran returns the lines of p.calls whose command is one of these: "PID command args".
func (p *provider) ran(commands ...string) (out []string) {
	raw, _ := os.ReadFile(p.calls)
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) > 1 && slices.Contains(commands, f[1]) {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

func (p *provider) restore(dest string, change func(*archive.RestoreOptions)) (archive.RestoreResult, error) {
	opts := archive.RestoreOptions{DestDir: dest, Password: partsPass, RcloneBin: p.bin, KnownSize: p.size()}
	if change != nil {
		change(&opts)
	}
	return archive.Restore(p.t.Context(), p.target, opts)
}

func (p *provider) mustRestore(dest string, change func(*archive.RestoreOptions)) archive.RestoreResult {
	p.t.Helper()
	res, err := p.restore(dest, change)
	if err != nil {
		p.t.Fatal(err)
	}
	return res
}

func (p *provider) stream() *archive.RemoteSource {
	p.t.Helper()
	src, err := archive.OpenRemoteStreamSource(p.t.Context(), p.target, p.bin, nil, p.size())
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = src.Close() })
	return src
}

func usePool(t *testing.T) {
	archive.EnableWarmServePool(true)
	t.Cleanup(func() { archive.EnableWarmServePool(false) })
}

// A whole container comes in a single request, for exactly it, and so does
// what a player reads from where it is on: on Drive the wait for each answer
// is what takes long.
func TestLongReadsAreASingleRequest(t *testing.T) {
	ep1, ep2 := string(makePattern(9<<20, 3)), string(makePattern(6<<20, 4))
	p := newProvider(t, true, "ep1.mkv", ep1, "ep2.mkv", ep2, "note.txt", "hi")
	dest := t.TempDir()
	if res := p.mustRestore(dest, nil); res.Files != 3 || res.Partial {
		t.Errorf("restored %+v", res)
	}
	if got := readTree(t, dest); got["Show/ep1.mkv"] != ep1 || got["Show/ep2.mkv"] != ep2 || got["Show/note.txt"] != "hi" {
		t.Errorf("restored %d files, not what was sent", len(got))
	}
	// The start and the end at once for the index, then the files.
	asked := p.asked()
	if len(asked) != 3 {
		t.Fatalf("asked for %q, want three requests", asked)
	}
	var start, end int64
	if _, err := fmt.Sscanf(asked[2], "%d-%d", &start, &end); err != nil || start > 8<<10 || end-start < 15<<20 {
		t.Errorf("the files were asked for as %q", asked[2])
	}
	if servers := p.ran("rcd", "serve", "cat"); len(servers) != 1 || !strings.Contains(servers[0], " rcd ") {
		t.Errorf("ran %q", servers)
	}

	pb, err := archive.OpenPlayback(t.Context(), p.target, archive.PlaybackOptions{Password: partsPass, RcloneBin: p.bin})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	p.asked()
	e := pb.Entries("Show/ep1.mkv")[0]
	rc, err := pb.OpenEntryAt(t.Context(), e, 5<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || string(got) != ep1[5<<20:] {
		t.Errorf("read %d bytes, %v", len(got), err)
	}
	if asked := p.asked(); len(asked) != 1 {
		t.Errorf("the player asked for %q", asked)
	} else if _, err := fmt.Sscanf(asked[0], "%d-%d", &start, &end); err != nil || end > e.DataOffset+e.Size+64 {
		t.Errorf("the player asked for %q, past the end of the episode at %d", asked[0], e.DataOffset+e.Size)
	}
}

// What the provider cuts goes on from there, and the tracker says that it
// waits and why.
func TestStreamGoesOnWhereItWasCut(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(12<<20, 3)))
	whole, _ := os.ReadFile(filepath.Join(p.dir, "Letra S", "Show.tar.enc"))
	long := 0
	p.answers(func(w http.ResponseWriter, start, end int64) bool {
		if end-start < 1<<20 {
			return false
		}
		if long++; long > 1 && long < 5 {
			http.Error(w, "daily limit", http.StatusForbidden)
			return true
		} else if long > 5 {
			return false
		}
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(whole)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(whole[start : start+3<<20])
		panic(http.ErrAbortHandler)
	})
	src := p.stream()
	var mu sync.Mutex
	var said []string
	tracker := transfer.NewTracker("test", func(s transfer.Snapshot) {
		mu.Lock()
		said = append(said, s.Activity)
		mu.Unlock()
	})
	p.asked()
	rc, err := src.OpenRangeStream(t.Context(), 100, src.Size()-100, tracker)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, whole[100:]) {
		t.Fatalf("read %d of %d bytes, %v", len(got), len(whole)-100, err)
	}
	asked := p.asked()
	starts := make([]int64, len(asked))
	for i, a := range asked {
		_, _ = fmt.Sscanf(a, "%d-", &starts[i])
	}
	// Cut, refused while it asks again, and cut once more.
	if n := len(starts); n != 6 || starts[0] != 100 || starts[1] <= 100 || starts[1] != starts[4] || starts[5] <= starts[4] {
		t.Errorf("asked for %q", asked)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, "rclone: ") && strings.Contains(s, "403") }) {
		t.Errorf("said %q, not why it waits", said)
	}
	if s := tracker.Snapshot().Activity; strings.HasPrefix(s, "↻") {
		t.Errorf("still says %q", s)
	}
}

// A stream outlives the rclone that serves it, and one that no server can
// open is left to `rclone cat`.
func TestStreamWithoutItsServer(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(24<<20, 3)))
	whole, _ := os.ReadFile(filepath.Join(p.dir, "Letra S", "Show.tar.enc"))
	read := func(src *archive.RemoteSource, after func()) {
		t.Helper()
		rc, err := src.OpenRangeStream(t.Context(), 0, src.Size(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		got := make([]byte, len(whole))
		if _, err := io.ReadFull(rc, got[:1<<20]); err != nil {
			t.Fatal(err)
		}
		after()
		if n, err := io.ReadFull(rc, got[1<<20:]); err != nil || !bytes.Equal(got, whole) {
			t.Fatalf("read %d more bytes, %v", n, err)
		}
	}
	src := p.stream()
	read(src, func() {
		pid, _ := strconv.Atoi(strings.Fields(p.ran("rcd")[0])[0])
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	})
	if len(p.ran("cat")) == 0 {
		t.Error("read without the server and without cat")
	}

	// This one runs, but doesn't get the file.
	src = p.stream()
	refused := 0
	p.answers(func(w http.ResponseWriter, start, end int64) bool {
		if end-start < 1<<20 || refused == 2 {
			return false
		}
		refused++
		http.Error(w, "no", http.StatusForbidden)
		return true
	})
	cats := len(p.ran("cat"))
	read(src, func() {})
	if n := len(p.ran("cat")) - cats; n != 1 {
		t.Errorf("ran cat %d times after %d refusals", n, refused)
	}
}

// One rclone lists the folders and serves the files of all of them. When it
// forgets the folders, or is replaced, what is being read goes on.
func TestOneRcloneForAllFolders(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(30<<20, 3)))
	whole, _ := os.ReadFile(filepath.Join(p.dir, "Letra S", "Show.tar.enc"))
	other := []byte("of another folder")
	if err := os.MkdirAll(filepath.Join(p.dir, "0-9", "a [b] 100%"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "0-9", "a [b] 100%", "#1? é.mkv"), other, 0o644); err != nil {
		t.Fatal(err)
	}
	usePool(t)
	archive.EnableRemoteListDaemon(true)
	t.Cleanup(func() { archive.EnableRemoteListDaemon(false) })
	list := func(dir string) {
		t.Helper()
		entries, err := archive.ListRemote(t.Context(), archive.ListOptions{RemoteDir: dir, IncludeAll: true, RcloneBin: p.bin})
		if err != nil || len(entries) == 0 {
			t.Fatalf("listed %d entries, %v", len(entries), err)
		}
	}
	list("web:")
	src := p.stream()
	rc, err := src.OpenRangeStream(t.Context(), 0, src.Size(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got := make([]byte, len(whole))
	if _, err := io.ReadFull(rc, got[:1<<20]); err != nil {
		t.Fatal(err)
	}
	o, err := archive.OpenRemoteStreamSource(t.Context(), "web:0-9/a [b] 100%/#1? é.mkv", p.bin, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	orc, err := o.OpenRangeStream(t.Context(), 3, o.Size()-3, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer orc.Close()
	if b, err := io.ReadAll(orc); err != nil || !bytes.Equal(b, other[3:]) {
		t.Errorf("read %q, %v", b, err)
	}
	if calls := p.ran("rcd", "serve", "lsjson", "cat"); len(calls) != 1 {
		t.Errorf("ran %q", calls)
	}

	archive.RefreshRemoteListings(t.Context())
	list("web:Letra S")
	if _, err := io.ReadFull(rc, got[1<<20:8<<20]); err != nil {
		t.Fatal(err)
	}
	// A file that isn't there has the daemon replaced, in case it is what it
	// knows that is old. The other goes on through the one it has.
	if _, err := archive.OpenRemoteStreamSource(t.Context(), "web:Letra S/nothing.tar.enc", p.bin, nil, 0); err == nil {
		t.Error("opened a file that isn't there")
	}
	list("web:Letra S")
	if n, err := io.ReadFull(rc, got[8<<20:]); err != nil || !bytes.Equal(got, whole) {
		t.Errorf("read %d more bytes, %v", n, err)
	}
	if asked := p.asked(); len(asked) != 2 { // when it was opened, and the stream
		t.Errorf("asked for %q", asked)
	}
	if calls := p.ran("serve", "cat"); len(calls) != 0 {
		t.Errorf("ran %q", calls)
	}
	for _, line := range p.ran("rcd") {
		if !strings.Contains(line, "--rc-server-write-timeout 0") {
			t.Errorf("%q cuts what takes longer than an hour", line)
		}
	}
}

// A remote with parameters in its name isn't served by the shared rclone.
func TestRemoteWithParametersInItsName(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(12<<20, 3)))
	size := p.size()
	p.target = "web,no_slash=false:Letra S/Show.tar.enc"
	dest := t.TempDir()
	p.mustRestore(dest, func(o *archive.RestoreOptions) { o.KnownSize = size })
	if got := readTree(t, dest); got["Show/ep1.mkv"] != string(makePattern(12<<20, 3)) {
		t.Errorf("restored %d files", len(got))
	}
	calls := p.ran("rcd", "serve", "cat")
	if len(calls) != 1 || !strings.Contains(calls[0], "--vfs-read-chunk-size-limit off") || !strings.Contains(calls[0], "--server-write-timeout 0") {
		t.Errorf("ran %q", calls)
	}
}

// An rclone that can't run the shared server isn't asked to each time.
func TestSharedServerThatDoesntStart(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", "one")
	p.bin = fakeRclone(t, fmt.Sprintf("echo \"$$ $all\" >> %q\n[ \"$1\" = rcd ] && exit 1", p.calls))
	usePool(t)
	archive.EnableRemoteListDaemon(true)
	t.Cleanup(func() { archive.EnableRemoteListDaemon(false) })
	for range 3 {
		if _, err := archive.ListRemote(t.Context(), archive.ListOptions{RemoteDir: "web:Letra S", RcloneBin: p.bin}); err != nil {
			t.Fatal(err)
		}
		if got := readTree(t, func() string { d := t.TempDir(); p.mustRestore(d, nil); return d }()); got["Show/ep1.mkv"] != "one" {
			t.Errorf("restored %q", got)
		}
	}
	if n := len(p.ran("rcd")); n != 1 {
		t.Errorf("tried to start it %d times", n)
	}
}

// Restoring all of a container leaves what the destination has, as the
// window says, and goes on after an interruption instead of starting over.
func TestWholeRestoreSkipsWhatIsThere(t *testing.T) {
	ep := func(seed byte) string { return string(makePattern(6<<20, seed)) }
	for _, indexed := range []bool{true, false} {
		t.Run(fmt.Sprintf("indexed=%t", indexed), func(t *testing.T) {
			p := newProvider(t, indexed, "ep1.mkv", ep(1), "ep2.mkv", ep(2), "ep3.mkv", ep(3))
			dest := t.TempDir()

			// Stopped in the second episode.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p.answers(func(w http.ResponseWriter, start, end int64) bool {
				if end-start < 1<<20 {
					return false
				}
				whole, _ := os.ReadFile(filepath.Join(p.dir, "Letra S", "Show.tar.enc"))
				w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(whole)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(whole[start : 9<<20])
				_ = http.NewResponseController(w).Flush()
				var tree map[string]string
				for range 200 { // until what was sent has been written
					if tree = readTree(t, dest); len(tree["Show/ep1.mkv"]) == 6<<20 && len(tree["Show/ep2.mkv.part"]) > 1<<20 {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if ep2, ok := tree["Show/ep2.mkv"]; ok {
					t.Errorf("with %d bytes, the second episode has its name", len(ep2))
				}
				cancel()
				panic(http.ErrAbortHandler)
			})
			_, err := archive.Restore(ctx, p.target, archive.RestoreOptions{DestDir: dest, Password: partsPass, RcloneBin: p.bin, KnownSize: p.size()})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("stopped with %v", err)
			}
			if got := readTree(t, dest); len(got) != 1 || got["Show/ep1.mkv"] != ep(1) {
				t.Errorf("left %d files, want only the one that is whole", len(got))
			}

			p.answers(nil)
			p.asked()
			res := p.mustRestore(dest, nil)
			if res.Files != 2 || res.Bytes != 12<<20 || res.Skipped != 1 {
				t.Errorf("restored %+v", res)
			}
			want := map[string]string{"Show/ep1.mkv": ep(1), "Show/ep2.mkv": ep(2), "Show/ep3.mkv": ep(3)}
			same := func() {
				t.Helper()
				got := readTree(t, dest)
				if len(got) != len(want) {
					t.Errorf("%d files", len(got))
				}
				for name, data := range want {
					if got[name] != data {
						t.Errorf("%s has %d bytes, not its own", name, len(got[name]))
					}
				}
			}
			same()
			var most int64
			for _, a := range p.asked() {
				var start, end int64
				if _, err := fmt.Sscanf(a, "%d-%d", &start, &end); err == nil && end-start > most {
					most = end - start
				}
			}
			if most < 12<<20 || most > 13<<20 {
				t.Errorf("asked for %d bytes at once, want the two episodes that were missing", most)
			}

			// Nothing to do, then all of it again when told to.
			if res := p.mustRestore(dest, nil); res.Files != 0 || res.Bytes != 0 || res.Skipped != 3 {
				t.Errorf("restored again %+v", res)
			}
			if err := os.WriteFile(filepath.Join(dest, "Show", "ep3.mkv"), makePattern(6<<20, 9), 0o644); err != nil {
				t.Fatal(err)
			}
			if res := p.mustRestore(dest, func(o *archive.RestoreOptions) { o.Force = true }); res.Files != 3 {
				t.Errorf("restored by force %+v", res)
			}
			same()
		})
	}
}

// Without an index, a container isn't gone through file by file only to be
// read whole after that.
func TestWholeRestoreWithoutIndexIsStreamed(t *testing.T) {
	files := []string{}
	for i := range 40 {
		files = append(files, fmt.Sprintf("ep%02d.mkv", i), string(makePattern(200<<10, byte(i))))
	}
	p := newProvider(t, false, files...)
	dest := t.TempDir()
	res := p.mustRestore(dest, nil)
	if res.Files != 40 || res.Skipped != 0 || len(res.ExtractedPaths) != 40 || res.ExtractedRoots[0] != "Show" {
		t.Errorf("restored %+v", res)
	}
	if asked := p.asked(); len(asked) != 3 { // the start, the end, all of it
		t.Errorf("asked for %q", asked)
	}
	if got := readTree(t, dest); len(got) != 40 || got["Show/ep39.mkv"] != files[79] {
		t.Errorf("restored %d files", len(got))
	}
	if _, err := p.restore(t.TempDir(), func(o *archive.RestoreOptions) { o.Password = "another" }); err == nil {
		t.Error("restored with another password")
	}
}

// Of a file that a container has twice, the last counts, also when the
// destination has it already.
func TestWholeRestoreOfAFileThatIsThereTwice(t *testing.T) {
	p := newProvider(t, false, "ep1.mkv", "old", "ep2.mkv", "two", "ep1.mkv", "new")
	dest := t.TempDir()
	for _, there := range []int{0, 2} {
		res := p.mustRestore(dest, nil)
		if got := readTree(t, dest); got["Show/ep1.mkv"] != "new" || res.Skipped != there {
			t.Errorf("restored %q, %+v", got, res)
		}
	}
}

// Files that have little between them come together, and it is thrown away.
func TestLittleBetweenTwoFilesIsReadThrough(t *testing.T) {
	big := func(seed byte) string { return string(makePattern(5<<20, seed)) }
	p := newProvider(t, true, "a1.mkv", big(1), "a2.ass", string(makePattern(1<<20, 9)), "a3.mkv", big(3), "a4.avi", big(4), "a5.mkv", big(5))
	dest := t.TempDir()
	res := p.mustRestore(dest, func(o *archive.RestoreOptions) { o.SelectPaths = []string{"*.mkv"} })
	if got := readTree(t, dest); res.Files != 3 || !res.Partial || got["Show/a1.mkv"] != big(1) || got["Show/a3.mkv"] != big(3) || got["Show/a5.mkv"] != big(5) || len(got) != 3 {
		t.Errorf("restored %+v", res)
	}
	long := 0
	for _, a := range p.asked() {
		var start, end int64
		if _, err := fmt.Sscanf(a, "%d-%d", &start, &end); err == nil && end-start > 1<<20 {
			long++
		}
	}
	if long != 2 {
		t.Errorf("%d streams, want one for the first two episodes and one for the last", long)
	}
}
