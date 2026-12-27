package archive_test

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// album has a container with pictures that are too far from each other for one
// request, as there are songs between them.
func album(t *testing.T, pictures int) (p *provider, files []string, want map[string]string) {
	song := string(makePattern(4<<20+1000, 99))
	want = map[string]string{}
	for i := range pictures {
		name := fmt.Sprintf("%02d.jpg", i)
		want[name] = string(makePattern(40<<10+i, byte(i+1)))
		files = append(files, name, want[name], fmt.Sprintf("%02d.mp3", i), song)
	}
	return newProvider(t, false, files...), files, want
}

// isPicture tells a request for one of them from those for the index.
func isPicture(start, end int64) bool { return end-start > 39<<10 && end-start < 42<<10 }

// sendPictures makes a container with the pictures of p's, and returns what is in it.
func (p *provider) sendPictures() (map[string]string, error) {
	res, err := archive.StreamMixed(p.t.Context(), nil, []string{paths.FormatRemotePartialTarget(p.target, "Show/*.jpg")}, archive.MixedStreamOptions{SourcePassword: partsPass,
		StreamOptions: transfer.StreamOptions{RemoteDir: ":local:" + p.t.TempDir(), Password: partsPass, RcloneBin: p.bin, DriveChunkSize: "8M", Tracker: p.tracker}})
	if err != nil {
		return nil, err
	}
	out := p.t.TempDir()
	if _, err := archive.Restore(p.t.Context(), res.RemoteTarget, archive.RestoreOptions{DestDir: out, Password: partsPass}); err != nil {
		return nil, err
	}
	return readTree(p.t, out), nil
}

func (p *provider) restorePictures() (map[string]string, error) {
	out := p.t.TempDir()
	_, err := p.restore(out, func(o *archive.RestoreOptions) {
		o.SelectPaths, o.Tracker = []string{"*.jpg"}, p.tracker
	})
	return readTree(p.t, out), err
}

// Files that are far from each other don't wait for each other's answers, and
// each is asked for once.
func TestFarApartFilesAreAskedForTogether(t *testing.T) {
	for name, get := range map[string]func(*provider) (map[string]string, error){"restored": (*provider).restorePictures, "sent on": (*provider).sendPictures} {
		t.Run(name, func(t *testing.T) {
			p, _, want := album(t, 12)
			var (
				mu               sync.Mutex
				asked, now, most int
			)
			p.answers(func(_ http.ResponseWriter, start, end int64) bool {
				if isPicture(start, end) {
					mu.Lock()
					asked, now = asked+1, now+1
					most = max(most, now)
					mu.Unlock()
					time.Sleep(150 * time.Millisecond)
					mu.Lock()
					now--
					mu.Unlock()
				}
				return false
			})
			got, err := get(p)
			if err != nil {
				t.Fatal(err)
			}
			if !sameTree(got, want) {
				t.Errorf("got %q, not what was there", keysOf(got))
			}
			if asked != len(want) || most < 4 || most > 9 {
				t.Errorf("asked %d times for %d files, at most %d at once", asked, len(want), most)
			}
			p.noneRuns()
		})
	}
}

// What was asked for ahead is of no use once another container took the place
// of the first, and the rest comes from that one.
func TestFarApartFilesOfAReplacedContainer(t *testing.T) {
	for name, get := range map[string]func(*provider) (map[string]string, error){"restored": (*provider).restorePictures, "sent on": (*provider).sendPictures} {
		t.Run(name, func(t *testing.T) {
			archive.OnRenewPause(t, func() {})
			p, files, want := album(t, 14)
			size := p.size()
			replaced, before := false, 0
			p.tracker = transfer.NewTracker("", func(s transfer.Snapshot) {
				if s.DoneFiles == 0 || replaced {
					return
				}
				replaced = true
				time.Sleep(300 * time.Millisecond) // until what was asked for is there
				before = len(p.asked())
				p.replace(files...)
			})
			got, err := get(p)
			if err != nil || !replaced || before == 0 {
				t.Fatalf("replaced %v, after %d requests, %v", replaced, before, err)
			}
			if p.size() != size {
				t.Error("the other has another size")
			}
			if !sameTree(got, want) {
				t.Errorf("got %q, not what was there", keysOf(got))
			}
		})
	}
}
