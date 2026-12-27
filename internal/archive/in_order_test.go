package archive_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// What an upload takes from containers is read with one request for all files
// that follow each other there, and is what was in them.
func TestUploadReadsEachStretchOnce(t *testing.T) {
	const mb = 1 << 20
	in := map[string]string{}
	var files []string
	for i, f := range []struct {
		name string
		mb   int
	}{{"ep1.mkv", 2}, {"ep2.mkv", 2}, {"OST/01.mp3", 1}, {"OST/02.mp3", 1}, {"OST/03.mp3", 1}, {"OST/04.flac", 6}, {"OST/05.mp3", 1}, {"OST/empty.txt", 0}, {"OST/06.mp3", 1}} {
		in[f.name] = string(makePattern(f.mb*mb, byte(i+1)))
		files = append(files, f.name, in[f.name])
	}
	const show, other = "web:Letra S/Show.tar.enc", "web:Letra O/Other.tar.enc"
	of := func(container, inner, dest string) string {
		s := paths.FormatRemotePartialTarget(container, inner)
		if dest != "" {
			s += " => " + dest
		}
		return s
	}
	for name, tc := range map[string]struct {
		targets []string
		there   []string // is at the destination already
		want    map[string]string
		reads   []int64 // of so many MiB
	}{
		"all of it": {targets: []string{of(show, "", "")}, want: in, reads: []int64{15}},
		"some songs, past one that isn't wanted": {
			targets: []string{of(show, "Show/OST/01.mp3", ""), of(show, "Show/OST/03.mp3", "")},
			want:    map[string]string{"OST/01.mp3": in["OST/01.mp3"], "OST/03.mp3": in["OST/03.mp3"]},
			reads:   []int64{3},
		},
		"songs that are far from each other": {
			targets: []string{of(show, "Show/OST/03.mp3", ""), of(show, "Show/OST/05.mp3", "")},
			want:    map[string]string{"OST/03.mp3": in["OST/03.mp3"], "OST/05.mp3": in["OST/05.mp3"]},
			reads:   []int64{1, 1},
		},
		"what isn't there yet": {
			targets: []string{of(show, "Show/OST", "")},
			there:   []string{"OST/02.mp3"},
			want:    map[string]string{"OST/01.mp3": in["OST/01.mp3"], "OST/02.mp3": in["OST/02.mp3"], "OST/03.mp3": in["OST/03.mp3"], "OST/04.flac": in["OST/04.flac"], "OST/05.mp3": in["OST/05.mp3"], "OST/empty.txt": "", "OST/06.mp3": in["OST/06.mp3"]},
			reads:   []int64{11},
		},
		"another order": {
			targets: []string{of(show, "Show/OST/01.mp3", "Show/c.mp3"), of(show, "Show/OST/02.mp3", "Show/d.mp3"), of(show, "Show/ep1.mkv", "Show/e.mkv"), of(show, "Show/OST/03.mp3", "Show/a.mp3")},
			want:    map[string]string{"a.mp3": in["OST/03.mp3"], "c.mp3": in["OST/01.mp3"], "d.mp3": in["OST/02.mp3"], "e.mkv": in["ep1.mkv"]},
			reads:   []int64{1, 2, 2},
		},
		"two containers and a part, in turns": {
			targets: []string{of(show, "Show/OST/01.mp3", "Show/1.mp3"), of(show, "Show/OST/02.mp3", "Show/4.mp3"), of(other, "Show/x.mp3", "Show/2.mp3"), of(other, "Show/y.mp3", "Show/5.mp3"), of(other, "Show/p.mp3", "Show/3.mp3"), of(other, "Show/q.mp3", "Show/6.mp3")},
			want:    map[string]string{"1.mp3": in["OST/01.mp3"], "2.mp3": in["ep1.mkv"], "3.mp3": in["OST/05.mp3"], "4.mp3": in["OST/02.mp3"], "5.mp3": in["ep2.mkv"], "6.mp3": in["OST/06.mp3"]},
			reads:   []int64{2, 2, 4},
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t, false, files...)
			writeContainer(t, filepath.Join(p.dir, "Letra O", "Other.tar.enc"), "x.mp3", in["ep1.mkv"], "y.mp3", in["ep2.mkv"])
			writeContainer(t, filepath.Join(p.dir, "Letra O", "Other.part2.tar.enc"), "p.mp3", in["OST/05.mp3"], "q.mp3", in["OST/06.mp3"])
			for _, c := range []string{show, other} { // so that no index is among what is asked for
				if _, err := archive.Peek(t.Context(), c, archive.PeekOptions{Password: partsPass, RcloneBin: p.bin}); err != nil {
					t.Fatal(err)
				}
			}
			dest := t.TempDir()
			opts := archive.MixedStreamOptions{SourcePassword: partsPass, StreamOptions: transfer.StreamOptions{RemoteDir: ":local:" + dest, ContainerName: "New", Password: partsPass, RcloneBin: p.bin, DriveChunkSize: "8M"}}
			if tc.there != nil {
				tree := map[string]string{}
				for _, f := range tc.there {
					tree[f] = in[f]
				}
				if _, err := archive.Upload(t.Context(), nil, planOf(t, tree), opts.StreamOptions, archive.IfExistsAdd); err != nil {
					t.Fatal(err)
				}
			}
			p.asked()
			res, err := archive.StreamMixed(t.Context(), nil, tc.targets, opts)
			if err != nil {
				t.Fatal(err)
			}
			var reads []int64
			for _, r := range p.asked() {
				var start, end int64
				if _, err := fmt.Sscanf(r, "%d-%d", &start, &end); err == nil && end-start > 200<<10 {
					reads = append(reads, (end-start)/mb)
				}
			}
			slices.Sort(reads)
			if !slices.Equal(reads, tc.reads) {
				t.Errorf("asked for %d MiB, want %d", reads, tc.reads)
			}
			out := t.TempDir()
			target := res.RemoteTarget
			if res.AddedTo != "" {
				target = res.AddedTo
			}
			if _, err := archive.Restore(t.Context(), target, archive.RestoreOptions{DestDir: out, Password: partsPass}); err != nil {
				t.Fatal(err)
			}
			if got := readTree(t, out); !sameTree(got, tc.want) {
				t.Errorf("sent %q of %d, not what was chosen", keysOf(got), len(tc.want))
			}
		})
	}
}

// A container that is joined while files are taken from it is read on from the
// new one, also what the request that broke would have brought besides.
func TestUploadGoesOnAcrossAJoin(t *testing.T) {
	s := newAccounts(t, 1)
	one, two := map[string]string{}, map[string]string{}
	var files, more []string
	for i := range 4 {
		a, b := fmt.Sprintf("ep%d.mkv", i+1), fmt.Sprintf("ep%d.mkv", i+5)
		one[a], two[b] = string(makePattern(3<<20, byte(i+1))), string(makePattern(3<<20, byte(i+9)))
		files, more = append(files, a, one[a]), append(more, b, two[b])
	}
	writeContainer(t, s.onDisk(0, showRel), files...)
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), more...)
	show, tr, done, dest := s.at(0, showRel), transfer.NewTracker("", nil), make(chan error, 1), t.TempDir()
	go func() {
		_, err := archive.StreamMixed(t.Context(), nil, []string{paths.FormatRemotePartialTarget(show, "")}, archive.MixedStreamOptions{SourcePassword: partsPass, StreamOptions: transfer.StreamOptions{
			RemoteDir: ":local:" + dest, Flat: true, Password: partsPass, RcloneFlags: []string{"--bwlimit", "6M"}, DriveChunkSize: "8M", Tracker: tr}})
		done <- err
	}()
	waitFor(t, func() bool { return tr.Snapshot().DoneFiles > 0 })
	tr.Pause()
	s.mustJoin(show, nil)
	tr.Resume()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	found, _ := filepath.Glob(filepath.Join(dest, "*.tar.enc"))
	if len(found) != 1 {
		t.Fatalf("made %q", found)
	}
	out := t.TempDir()
	if _, err := archive.Restore(t.Context(), ":local:"+found[0], archive.RestoreOptions{DestDir: out, Password: partsPass}); err != nil {
		t.Fatal(err)
	}
	for f, data := range two {
		one[f] = data
	}
	if got := readTree(t, out); !sameTree(got, one) {
		t.Errorf("sent %q, not what was there", keysOf(got))
	}
}

// What takes the container's place meanwhile may be shorter than what was
// asked for of the other.
func TestUploadGoesOnInAShorterContainer(t *testing.T) {
	const mb = 1 << 20
	old, ep1, ep2 := string(makePattern(9*mb, 1)), string(makePattern(4*mb, 2)), string(makePattern(4*mb, 3))
	p := newProvider(t, false, "ep0.mkv", old, "ep1.mkv", ep1, "ep2.mkv", ep2)
	path := filepath.Join(p.dir, "Letra S", "Show.tar.enc")
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	replaced := false
	p.answers(func(w http.ResponseWriter, start, end int64) bool {
		if end-start < 2*mb {
			return false
		}
		p.answers(nil)
		replaced = true
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(whole)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(whole[start : start+mb])
		writeContainer(t, path, "ep1.mkv", ep1, "ep2.mkv", ep2)
		panic(http.ErrAbortHandler)
	})
	target := func(ep string) string { return paths.FormatRemotePartialTarget(p.target, "Show/"+ep) }
	res, err := archive.StreamMixed(t.Context(), nil, []string{target("ep1.mkv"), target("ep2.mkv")}, archive.MixedStreamOptions{SourcePassword: partsPass, StreamOptions: transfer.StreamOptions{
		RemoteDir: ":local:" + t.TempDir(), Password: partsPass, RcloneBin: p.bin, DriveChunkSize: "8M"}})
	if err != nil || !replaced {
		t.Fatalf("replaced %v, %v", replaced, err)
	}
	out := t.TempDir()
	if _, err := archive.Restore(t.Context(), res.RemoteTarget, archive.RestoreOptions{DestDir: out, Password: partsPass}); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, out); !sameTree(got, map[string]string{"ep1.mkv": ep1, "ep2.mkv": ep2}) {
		t.Errorf("sent %q, not what was there", keysOf(got))
	}
}

func keysOf(tree map[string]string) (names []string) {
	for name := range tree {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
