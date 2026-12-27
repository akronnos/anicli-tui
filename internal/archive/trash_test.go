package archive_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
)

// bin is a Google Drive whose trash has what put says. calls has what rclone
// was told to do with it.
type trashTest struct {
	t         *testing.T
	bin       string
	flags     []string
	list, log string
}

func newTrashTest(t *testing.T) *trashTest {
	t.Helper()
	dir := t.TempDir()
	b := &trashTest{t: t, flags: []string{"--config", filepath.Join(dir, "rclone.conf")}, list: filepath.Join(dir, "list"), log: filepath.Join(dir, "log")}
	if err := os.WriteFile(b.flags[1], []byte("[gd]\ntype = drive\n[team]\ntype = drive\nteam_drive = X\n[solo]\ntype = drive\nteam_drive =\n[enc]\ntype = crypt\nremote = gd:x\n[ap]\ntype = alias\nremote = team:y\n[disc]\ntype = local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.bin = fakeRclone(t, `case "$1" in
lsjson) echo "$all" >> '`+b.log+`'; cat '`+b.list+`'; exit;;
cleanup) echo "$all" >> '`+b.log+`'; case "$all" in *failing*) echo 'NOTICE: Failed to cleanup: googleapi: Error 403: rate limit' >&2; exit 1;; esac; exit;;
esac`)
	return b
}

type trashed struct {
	Path, Name string
	Size       int64
	ModTime    time.Time
	IsDir      bool
}

func file(p string, size int64, day int) trashed {
	return trashed{Path: p, Name: path.Base(p), Size: size, ModTime: time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC)}
}

func (b *trashTest) put(files ...trashed) {
	b.t.Helper()
	raw, err := json.Marshal(files)
	if err == nil {
		err = os.WriteFile(b.list, raw, 0o600)
	}
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *trashTest) calls(cmd string) (out []string) {
	raw, _ := os.ReadFile(b.log)
	for l := range strings.Lines(string(raw)) {
		if strings.HasPrefix(l, cmd) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

func TestListTrash(t *testing.T) {
	b := newTrashTest(t)
	b.put(file("Animes/86.tar.enc", 700, 3), file("Animes/86.tar.enc", 500, 1), file("Animes/Letra S/Show.part2.tar.enc", 90, 2), file("Uploads/a.7z.001", 10, 1), file("Spreadsheet", -1, 1), file("Animes/.anicli/sync.tar.enc", 1, 1))
	for _, tc := range []struct {
		remote       string
		root         string
		whole, crypt bool
	}{
		// The trash of an account is one, whatever the folder of the backup.
		{"gd:Animes", "gd:", true, false},
		{"gd,chunk_size=8M:Animes", "gd,chunk_size=8M:", true, false},
		{"solo:", "solo:", true, false},
		{"enc:Animes", "gd:", true, true},
		// That of a shared drive is emptied from a folder down.
		{"team:Animes", "team:Animes", false, false},
		{"gd,team_drive=Y:Animes", "gd,team_drive=Y:Animes", false, false},
		{"ap:Animes", "team:y", false, false},
	} {
		tr, err := archive.ListTrash(context.Background(), tc.remote, b.bin, b.flags)
		if err != nil || tr.Root != tc.root || tr.Whole != tc.whole || tr.Crypt != tc.crypt {
			t.Errorf("%s: %+v, %v", tc.remote, tr, err)
			continue
		}
		if len(tr.Files) != 6 || tr.Size() != 700+500+90+10+1 {
			t.Errorf("%s: %d files, %d bytes: %+v", tc.remote, len(tr.Files), tr.Size(), tr.Files)
		}
		calls := b.calls("lsjson")
		if last := calls[len(calls)-1]; !strings.HasSuffix(last, " "+tc.root) || !strings.Contains(last, "--drive-trashed-only") || !strings.Contains(last, "--files-only") || !strings.Contains(last, "--recursive") {
			t.Errorf("%s was listed with %q", tc.remote, last)
		}
	}
	n := len(b.calls("lsjson"))
	for _, remote := range []string{"disk:/x", "nothing:x", "/x", ":local:/x"} {
		if _, err := archive.ListTrash(context.Background(), remote, b.bin, b.flags); !errors.Is(err, archive.ErrNoTrash) {
			t.Errorf("%s: %v", remote, err)
		}
	}
	if got := b.calls("lsjson"); len(got) != n {
		t.Errorf("listed without a trash: %q", got[n:])
	}
}

func TestEmptyTrash(t *testing.T) {
	b := newTrashTest(t)
	a1, a2, up := file("Animes/A.tar.enc", 700, 3), file("Animes/A.tar.enc", 500, 1), file("Uploads/x", 9, 1)
	b.put(a1, a2, up)
	list := func(remote string) archive.Trash {
		t.Helper()
		tr, err := archive.ListTrash(context.Background(), remote, b.bin, b.flags)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	empty := func(tr archive.Trash) error { return archive.EmptyTrash(context.Background(), tr, b.bin, b.flags) }
	tr := list("gd:Animes")

	// Something got there since: the user hasn't seen it.
	for name, now := range map[string][]trashed{
		"another":                   {a1, a2, up, file("Animes/B.tar.enc", 5, 4)},
		"the same place":            {a1, a2, up, file("Animes/A.tar.enc", 5, 4)},
		"a second of the very same": {a1, a1, a2, up},
		"in the place of one":       {a1, a2, file("Uploads/x", 9, 2)},
	} {
		b.put(now...)
		if err := empty(tr); !errors.Is(err, archive.ErrChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := b.calls("cleanup"); len(got) > 0 {
		t.Fatalf("emptied what wasn't seen: %q", got)
	}

	// What isn't there any more doesn't matter.
	b.put(a2, up)
	if err := empty(tr); err != nil {
		t.Error(err)
	}
	b.put(a1)
	if err := empty(list("team:Animes")); err != nil {
		t.Error(err)
	}
	flags := " " + strings.Join(b.flags, " ")
	want := []string{"cleanup gd:" + flags, "cleanup team:Animes" + flags}
	if got := b.calls("cleanup"); !slices.Equal(got, want) {
		t.Errorf("rclone ran\n%q, want\n%q", got, want)
	}

	b.flags = append(b.flags, "--user-agent=failing")
	if err := empty(list("gd:")); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("err = %v, want the reason", err)
	}
	if err := os.Remove(b.list); err != nil {
		t.Fatal(err)
	}
	n := len(b.calls("cleanup"))
	if err := empty(tr); err == nil || len(b.calls("cleanup")) != n {
		t.Errorf("emptied without seeing what is there: %v", err)
	}
}

// Two files in the trash may have the same path: rclone would open any.
func TestReadFlags(t *testing.T) {
	at := func(p string, size int64) archive.RemoteEntry {
		return archive.RemoteEntry{Name: path.Base(p), RemotePath: p, Size: size}
	}
	tr := archive.Trash{Files: []archive.RemoteEntry{at("gd:A/86.tar.enc", 700), at("gd:A/86.tar.enc", 500), at("gd:B/86.tar.enc", 700), at(`gd:A/[x] {y} *z? \.tar.enc`, 1), at(`gd:A/[x] {y} *z? \.tar.enc`, 2)}}
	mine := []string{"--fast-list"}
	for i, want := range []string{
		"--fast-list --drive-trashed-only --include /86.tar.enc --min-size 700B --max-size 700B",
		"--fast-list --drive-trashed-only --include /86.tar.enc --min-size 500B --max-size 500B",
		"--fast-list --drive-trashed-only",
		`--fast-list --drive-trashed-only --include /\[x\] \{y\} \*z\? \\.tar.enc --min-size 1B --max-size 1B`,
	} {
		if got := strings.Join(tr.ReadFlags(tr.Files[i], mine), " "); got != want {
			t.Errorf("%s: %s\nwant %s", tr.Files[i].RemotePath, got, want)
		}
	}
	if len(mine) != 1 {
		t.Error("the user's flags changed")
	}
}

// A file of the trash is read alone, by its size when there are two, whatever
// is in its name.
func TestPeekAlone(t *testing.T) {
	s := newSpread(t, 1)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.part2.tar.enc", "1:Letra S/Show.tar.enc")
	const odd = "[Group] {Show} *1? & 100%.tar.enc"
	dir := filepath.Join(s.dirs[0], "Letra S")
	if err := os.Rename(filepath.Join(dir, "Show.tar.enc"), filepath.Join(dir, odd)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "Show.part2.tar.enc"), filepath.Join(dir, strings.TrimSuffix(odd, ".tar.enc")+".part2.tar.enc")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, odd))
	if err != nil {
		t.Fatal(err)
	}
	f := archive.RemoteEntry{Name: odd, RemotePath: s.at(0, "Letra S/"+odd), Size: info.Size()}
	twin := f
	twin.Size++
	for name, tc := range map[string]struct {
		alone bool
		tr    archive.Trash
		want  int
	}{
		"with its part": {false, archive.Trash{}, 2},
		"alone":         {true, archive.Trash{Files: []archive.RemoteEntry{f}}, 1},
		"one of two":    {true, archive.Trash{Files: []archive.RemoteEntry{twin, f}}, 1},
	} {
		opts := archive.PeekOptions{Password: partsPass, KnownSize: f.Size, Once: true, Alone: tc.alone}
		if tc.alone {
			opts.RcloneFlags = tc.tr.ReadFlags(f, nil)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		idx, err := archive.Peek(ctx, f.RemotePath, opts)
		cancel()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		videos := 0
		for _, e := range idx.Entries {
			if strings.HasSuffix(e.Path, ".mkv") {
				videos++
			}
		}
		if videos != tc.want {
			t.Errorf("%s: %d videos, want %d", name, videos, tc.want)
		}
	}
}
