package anitsu_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/config"
)

// keptShow is a made-up OST whose list is kept.
type keptShow struct {
	*testing.T
	cloud *anitsutest.Server
	takes func(anitsu.FileInfo) bool
}

func newKeptShow(t *testing.T) *keptShow {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	return &keptShow{T: t, cloud: anitsutest.Serve(t, albums(3))}
}

// list has the list again, and wants that many files and those folders asked for.
func (k *keptShow) list(files int, asked ...string) []anitsu.RemoteFile {
	k.Helper()
	before := len(k.cloud.Listed())
	got, err := k.cloud.Client.ResolveKept(k.Context(), "OSTs/Show", k.takes, nil)
	if err != nil || len(got) != files {
		k.Errorf("%d files, %v, want %d", len(got), err, files)
	}
	now := k.cloud.Listed()[before:]
	for i := range now {
		now[i] = strings.TrimPrefix(now[i], "OSTs/Show")
	}
	if slices.Sort(now); !slices.Equal(now, asked) {
		k.Errorf("asked for %q, want %q", now, asked)
	}
	return got
}

func (k *keptShow) files() []string {
	k.Helper()
	lists, err := filepath.Glob(filepath.Join(config.OSTListsCacheDir(), "*"))
	if err != nil {
		k.Fatal(err)
	}
	return lists
}

// later makes what is kept of the folders that older tells that much older.
func (k *keptShow) later(d time.Duration, older func(dir string) bool) {
	k.Helper()
	for _, p := range k.files() {
		var list struct {
			Version int                       `json:"version"`
			Folders map[string]map[string]any `json:"folders"`
		}
		raw, err := os.ReadFile(p)
		if err == nil {
			err = json.Unmarshal(raw, &list)
		}
		if err != nil {
			k.Fatal(err)
		}
		for dir, f := range list.Folders {
			asked, err := time.Parse(time.RFC3339Nano, f["asked"].(string))
			if err != nil {
				k.Fatal(err)
			}
			if older(dir) {
				f["asked"] = asked.Add(-d)
			}
		}
		if raw, err = json.Marshal(list); err == nil {
			err = os.WriteFile(p, raw, 0o600)
		}
		if err != nil {
			k.Fatal(err)
		}
	}
}

func all(string) bool { return true }

func TestTheListOfAnOSTIsKept(t *testing.T) {
	k := newKeptShow(t)
	first := k.list(6, "", "/Album 00", "/Album 00/Scans", "/Album 01", "/Album 01/Scans", "/Album 02", "/Album 02/Scans")
	second := k.list(6)
	byPath := func(a, b anitsu.RemoteFile) int { return strings.Compare(a.RemotePath, b.RemotePath) }
	slices.SortFunc(first, byPath)
	if slices.SortFunc(second, byPath); !slices.Equal(first, second) {
		t.Errorf("kept as %+v\nit was  %+v", second, first)
	}

	// After a while the first is asked for, which tells what changed in it.
	k.later(3*time.Hour, all)
	k.list(6, "")
	k.cloud.Put("OSTs/Show/Album 01/02.mp3", []byte("new"))
	k.list(6) // not yet
	k.later(3*time.Hour, all)
	k.list(7, "", "/Album 01")
	k.cloud.Put("OSTs/Show/Album 03/01.mp3", []byte("new"))
	k.cloud.Put("OSTs/Show/Album 00/01.mp3", nil)
	k.later(3*time.Hour, all)
	k.list(7, "", "/Album 00", "/Album 03")

	// A change further down doesn't show there, so nothing stays for long.
	k.cloud.Put("OSTs/Show/Album 02/Scans/02.jpg", []byte("new"))
	k.later(3*time.Hour, all)
	k.list(7, "")
	k.later(8*24*time.Hour, func(dir string) bool { return strings.HasSuffix(dir, "/Scans") })
	k.list(8, "/Album 00/Scans", "/Album 01/Scans", "/Album 02/Scans")
}

// What was listed before the cloud refused, or the user stopped, isn't asked
// for again.
func TestAPartOfAListIsKept(t *testing.T) {
	k := newKeptShow(t)
	k.cloud.Refuse(func(p string) (string, bool) { return "3600", p == "OSTs/Show/Album 01/Scans" })
	if _, err := k.cloud.Client.ResolveKept(t.Context(), "OSTs/Show", nil, nil); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("refused: %v", err)
	}
	k.cloud.Refuse(nil)
	before := len(k.cloud.Listed())
	files, err := k.cloud.Client.ResolveKept(t.Context(), "OSTs/Show", nil, nil)
	if now := k.cloud.Listed()[before:]; err != nil || len(files) != 6 || slices.Contains(now, "OSTs/Show") || slices.Contains(now, "OSTs/Show/Album 01") || !slices.Contains(now, "OSTs/Show/Album 01/Scans") {
		t.Errorf("then %d files, %v, and asked for %q", len(files), err, now)
	}

	k = newKeptShow(t)
	k.cloud.Refuse(func(p string) (string, bool) { return "2", strings.HasSuffix(p, "/Scans") })
	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, stop)
	if _, err := k.cloud.Client.ResolveKept(ctx, "OSTs/Show", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: %v", err)
	}
	k.cloud.Refuse(nil)
	before = len(k.cloud.Listed())
	files, err = k.cloud.Client.ResolveKept(t.Context(), "OSTs/Show", nil, nil)
	if now := k.cloud.Listed()[before:]; err != nil || len(files) != 6 || slices.Contains(now, "OSTs/Show") {
		t.Errorf("after stopping %d files, %v, and asked for %q", len(files), err, now)
	}
}

// Only the folders that are of interest are looked into, and others later.
func TestAPartOfAnOSTIsTaken(t *testing.T) {
	k := newKeptShow(t)
	k.cloud.Put("OSTs/Show/Read me.txt", []byte("t"))
	k.takes = func(f anitsu.FileInfo) bool { return f.IsDirectory && f.Name != "Album 01" }
	k.list(4, "", "/Album 00", "/Album 00/Scans", "/Album 02", "/Album 02/Scans")
	k.takes = nil
	k.list(7, "/Album 01", "/Album 01/Scans")
}

// A song that was replaced or taken away doesn't come as the wrong one, and the
// next one who asks is told of what is there.
func TestASongThatIsNoLongerAsListed(t *testing.T) {
	const song = "OSTs/Show/Album 01/01.mp3"
	for name, c := range map[string]struct {
		data  []byte
		songs int
	}{"replaced": {[]byte("longer"), 6}, "gone": {nil, 5}} {
		t.Run(name, func(t *testing.T) {
			k := newKeptShow(t)
			k.list(6, "", "/Album 00", "/Album 00/Scans", "/Album 01", "/Album 01/Scans", "/Album 02", "/Album 02/Scans")
			read := func(p string) error {
				body, err := k.cloud.Client.OpenDownloadFrom(t.Context(), p, 0)
				if err != nil {
					return err
				}
				defer body.Close()
				_, err = io.Copy(io.Discard, body)
				return err
			}
			if err := read(song); err != nil {
				t.Errorf("as it was: %v", err)
			}
			// Right after it was listed what the cloud sends counts: to have it
			// listed again and again would lead nowhere.
			k.cloud.Put(song, []byte("another"))
			if err := read(song); err != nil {
				t.Errorf("just listed: %v", err)
			}
			k.cloud.Put(song, []byte("a"))
			k.list(6)
			k.cloud.Put(song, c.data)
			if err := read(song); !errors.Is(err, anitsu.ErrChanged) || !strings.HasPrefix(err.Error(), "01.mp3: ") {
				t.Errorf("reading it: %v", err)
			}
			if err := read("OSTs/Show/Album 02/01.mp3"); err != nil {
				t.Errorf("another: %v", err)
			}
			if lists := k.files(); len(lists) != 0 {
				t.Errorf("still kept: %q", lists)
			}
			k.list(c.songs, "", "/Album 00", "/Album 00/Scans", "/Album 01", "/Album 01/Scans", "/Album 02", "/Album 02/Scans")
			if err := read(song); (err != nil) != (c.data == nil) {
				t.Errorf("listed again: %v", err)
			}
		})
	}
}

// Some "OST" is a file, and a list that can't be read is none.
func TestWhatIsNoKeptList(t *testing.T) {
	k := newKeptShow(t)
	k.cloud.Put("OSTs/Song.mp3", []byte("song"))
	if files, err := k.cloud.Client.ResolveKept(t.Context(), "OSTs/Song.mp3", nil, nil); err != nil || len(files) != 1 || files[0].Size != 4 {
		t.Errorf("a file: %+v, %v", files, err)
	}
	k.list(6, "", "/Album 00", "/Album 00/Scans", "/Album 01", "/Album 01/Scans", "/Album 02", "/Album 02/Scans")
	now := time.Now().Format(time.RFC3339)
	for _, junk := range []string{"{", `{"version":0,"folders":{"OSTs/Show":{"asked":"` + now + `"}}}`, `{"version":1,"folders":{"OSTs/Show":{"asked":"2999-01-01T00:00:00Z"}}}`} {
		for _, p := range k.files() {
			if err := os.WriteFile(p, []byte(junk), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		k.list(6, "", "/Album 00", "/Album 00/Scans", "/Album 01", "/Album 01/Scans", "/Album 02", "/Album 02/Scans")
	}

	// Those that weren't used for long go, and nothing else in there does.
	old := filepath.Join(config.OSTListsCacheDir(), "old.json")
	other := filepath.Join(config.OSTListsCacheDir(), "old.txt")
	for _, p := range []string{old, other} {
		if err := errors.Join(os.WriteFile(p, []byte("{}"), 0o600), os.Chtimes(p, time.Time{}, time.Now().Add(-9*24*time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	k.takes = func(anitsu.FileInfo) bool { return false }
	if _, err := k.cloud.Client.ResolveKept(t.Context(), "OSTs", k.takes, nil); err != nil {
		t.Fatal(err)
	}
	if lists := k.files(); slices.Contains(lists, old) || !slices.Contains(lists, other) || len(lists) != 3 {
		t.Errorf("there are %q", lists)
	}
}
