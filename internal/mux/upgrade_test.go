package mux

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// inTheBackup is a container with files of dir, the folder "Show", and how to
// send to it.
func inTheBackup(t *testing.T, dir string) (container string, to StreamOptions) {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	plan, err := transfer.BuildLocalPlan([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	to = StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: t.TempDir(), Password: "pw", DriveChunkSize: "8M"}, IfExists: archive.IfExistsUpgrade}
	res, err := archive.Upload(t.Context(), nil, plan, to.StreamOptions, archive.IfExistsAdd)
	if err != nil {
		t.Fatal(err)
	}
	return res.RemoteTarget, to
}

func sizesIn(t *testing.T, container string) map[string]int64 {
	t.Helper()
	idx, err := archive.Peek(t.Context(), container, archive.PeekOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]int64)
	for _, e := range idx.Entries {
		if !e.IsDir {
			out[e.Path] = e.Size
		}
	}
	return out
}

func namesIn(t *testing.T, container string) []string {
	return slices.Sorted(maps.Keys(sizesIn(t, container)))
}

// A better picture with the audio of the backup's own episode takes the place
// of that episode, and of nothing else.
func TestStreamInPlaceOfTheSources(t *testing.T) {
	dir := t.TempDir()
	one := makeVideo(t, filepath.Join(dir, "Show", "[Old] Show S1", "[Old] Show - S01E01.mkv"), "30", "jpn", "por")
	data, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"[Old] Show S1/[Old] Show - S01E02.mkv", "[Old] Show S1/[Old] Show - NCOP1.mkv", "Show S2/Show - S02E01.mkv", "TV/Show - S01E01 (TV).mkv"} {
		write(t, filepath.Join(dir, "Show", p), string(data))
	}
	container, to := inTheBackup(t, filepath.Join(dir, "Show"))
	better := t.TempDir()
	for _, n := range []string{"01", "02"} {
		write(t, filepath.Join(better, "Show", "[New] Show S1", "[New] Show - S01E"+n+".mkv"), string(data))
	}
	var asked []string
	opts := Options{
		Video:   []string{filepath.Join(better, "Show")},
		Audio:   TrackSource{Targets: []string{"remote:" + container + "|Show/[Old] Show S1"}, Langs: []string{"por"}},
		Tag:     "Me",
		Resolve: player.ResolveOptions{TempDir: t.TempDir(), Password: "pw"},
		Older: func(_ context.Context, idx *archive.ArchiveIndex, made []string) ([][]crypto.TarEntryMeta, string) {
			asked = append(asked, made...)
			old := make([][]crypto.TarEntryMeta, len(made))
			for _, e := range idx.Entries { // what they are made from, other versions and earlier results
				for i := range made {
					if ep := made[i][strings.Index(made[i], "S01E"):][:len("S01E01")]; !e.IsDir && strings.Contains(e.Path, ep) {
						old[i] = append(old[i], e)
					}
				}
			}
			return old, "it may not be all"
		},
	}

	// As the check tells it, also of a part of the episodes.
	p := prepared(t, t.Context(), opts)
	found, err := p.FindUploaded(t.Context(), to.StreamOptions)
	if err != nil || found == nil {
		t.Fatal(found, err)
	}
	c, err := p.CompareUploaded(t.Context(), *found, to.StreamOptions)
	if err != nil {
		t.Fatal(err)
	}
	old, warning := p.Outdated(t.Context(), c.Index)
	var told []string
	for i, j := range p.Jobs {
		for _, e := range old[j] {
			told = append(told, fmt.Sprint(i+1, " ", e.Path))
		}
	}
	if want := []string{"1 Show/[Old] Show S1/[Old] Show - S01E01.mkv", "1 Show/TV/Show - S01E01 (TV).mkv", "2 Show/[Old] Show S1/[Old] Show - S01E02.mkv"}; !slices.Equal(told, want) || warning != "it may not be all" {
		t.Errorf("takes the place of %q, %q", told, warning)
	}
	if want := []string{"Show/[New] Show S1/[Me] [New] Show - S01E01.mkv", "Show/[New] Show S1/[Me] [New] Show - S01E02.mkv"}; !slices.Equal(asked, want) {
		t.Errorf("asked about %q", asked)
	}
	// A copy of the container has the same source, unless that is another file.
	elsewhere := &archive.ArchiveIndex{Target: "elsewhere:Show.tar.enc", Entries: slices.Clone(c.Index.Entries)}
	if got := p.Jobs[0].sourcesIn(elsewhere); len(got) != 1 || got[0].Path != "Show/[Old] Show S1/[Old] Show - S01E01.mkv" {
		t.Errorf("in a copy, it is made from %v", got)
	}
	for i := range elsewhere.Entries {
		elsewhere.Entries[i].Size++
	}
	if got := p.Jobs[0].sourcesIn(elsewhere); len(got) > 0 {
		t.Errorf("made from what is only called the same: %v", got)
	}
	all := p.Jobs
	p.Jobs = all[:1]
	to.Tracker = transfer.NewTracker("t", nil)
	res, err := p.Stream(t.Context(), to)
	if err != nil || res.TakenOut != 2 || res.FilesCount != 1 || res.AddedTo != container {
		t.Fatalf("%+v, %v", res, err)
	}
	if len(asked) != 2 {
		t.Errorf("looked again for what the check had told: %q", asked)
	}
	if snap := to.Tracker.Snapshot(); !strings.HasPrefix(snap.Message, "1 file(s) added to Show.tar.enc; 2 older version(s) taken out, and joining it frees ") || !slices.Contains(snap.Warnings, "it may not be all") {
		t.Errorf("said %q, %q", snap.Message, snap.Warnings)
	}
	want := []string{"Show/Show S2/Show - S02E01.mkv", "Show/[New] Show S1/[Me] [New] Show - S01E01.mkv", "Show/[Old] Show S1/[Old] Show - NCOP1.mkv", "Show/[Old] Show S1/[Old] Show - S01E02.mkv"}
	if got := namesIn(t, container); !slices.Equal(got, want) {
		t.Errorf("it has %q", got)
	}

	// Without taking the place of anything, both are there.
	opts.Audio.Targets = []string{"remote:" + container + "|Show/[Old] Show S1/[Old] Show - S01E02.mkv"}
	opts.Video = []string{filepath.Join(better, "Show", "[New] Show S1", "[New] Show - S01E02.mkv")}
	to.IfExists, to.Tracker, asked = archive.IfExistsAdd, nil, nil
	if res, err = prepared(t, t.Context(), opts).Stream(t.Context(), to); err != nil || res.TakenOut != 0 || res.FilesCount != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := namesIn(t, container); len(got) != len(want)+1 || len(asked) > 0 {
		t.Errorf("added to, it has %q", got)
	}
	// It is there now, and what is left to do is taking the old one out.
	to.IfExists = archive.IfExistsUpgrade
	if res, err = prepared(t, t.Context(), opts).Stream(t.Context(), to); err != nil || !res.Skipped || res.FilesPresent != 1 || res.TakenOut != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := namesIn(t, container); len(got) != len(want) || slices.Contains(got, want[3]) {
		t.Errorf("in the end it has %q", got)
	}
}

// The user's case, "Elfen Lied": the backup has a container on two remotes, and
// the merge is made from one and goes to the other. An OVA that is "10.5" there
// and "S00E01" in the better release still takes its place, also when the merge
// is made again because the first time it didn't.
func TestStreamInPlaceOfACopy(t *testing.T) {
	dir := t.TempDir()
	const folder, old, name = "Show + OVA [Old] [BD 1080p]", "Show + OVA [Old] [BD 1080p]/Show - 10.5 [Old].mkv", "Show.S00E01.1080p.BluRay.x265-New.mkv"
	data, err := os.ReadFile(makeVideo(t, filepath.Join(dir, "Show", filepath.FromSlash(old)), "30", "jpn", "por"))
	if err != nil {
		t.Fatal(err)
	}
	container, to := inTheBackup(t, filepath.Join(dir, "Show"))
	raw, err := os.ReadFile(container)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := write(t, filepath.Join(t.TempDir(), "Another_Name.tar.enc"), string(raw))
	opts := Options{
		Video:   []string{filepath.Dir(write(t, filepath.Join(t.TempDir(), "Show", name), string(data)))},
		Audio:   TrackSource{Targets: []string{"remote:" + elsewhere + "|Show/" + old}, Langs: []string{"por"}},
		Tag:     "Me",
		Resolve: player.ResolveOptions{TempDir: t.TempDir(), Password: "pw"},
	}
	to.IfExists = archive.IfExistsAdd
	if res, err := prepared(t, t.Context(), opts).Stream(t.Context(), to); err != nil || res.AddedTo != container || res.TakenOut != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := namesIn(t, container); len(got) != 2 {
		t.Fatalf("added to, it has %q", got)
	}
	to.IfExists, to.Tracker = archive.IfExistsUpgrade, transfer.NewTracker("t", nil)
	res, err := prepared(t, t.Context(), opts).Stream(t.Context(), to)
	if err != nil || !res.Skipped || res.FilesPresent != 1 || res.TakenOut != 1 {
		t.Fatalf("again: %+v, %v", res, err)
	}
	if got := namesIn(t, container); len(got) != 1 || strings.Contains(got[0], folder) {
		t.Errorf("in the end it has %q", got)
	}
	if got := namesIn(t, elsewhere); len(got) != 1 || got[0] != "Show/"+old {
		t.Errorf("the copy that it is made from has %q", got)
	}
}

// An episode of the container that gets subtitles is no earlier result of that
// merge, even under the same name.
func TestStreamOverASource(t *testing.T) {
	dir := t.TempDir()
	one := makeVideo(t, filepath.Join(dir, "Show", "Show - 01.mkv"), "30", "jpn")
	data, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "Show", "Show - 02.mkv"), string(data))
	container, to := inTheBackup(t, filepath.Join(dir, "Show"))
	before := sizesIn(t, container)
	opts := Options{
		Video:   []string{"remote:" + container + "|Show/Show - 01.mkv"},
		Subs:    TrackSource{Targets: []string{write(t, filepath.Join(dir, "subs", "Show - 01.por.srt"), strings.ReplaceAll(srt, "%", "olá"))}, Keep: true},
		Resolve: player.ResolveOptions{TempDir: t.TempDir(), Password: "pw"},
	}
	for _, how := range []archive.IfExists{archive.IfExistsUpgrade, archive.IfExistsAdd} {
		to.IfExists = how
		res, err := prepared(t, t.Context(), opts).Stream(t.Context(), to)
		if err != nil || res.Skipped || res.FilesCount != 1 || res.TakenOut != 0 { // the new one hides it by itself
			t.Fatalf("%s: %+v, %v", how, res, err)
		}
		after := sizesIn(t, container)
		if len(after) != 2 || after["Show/Show - 01.mkv"] <= before["Show/Show - 01.mkv"] || after["Show/Show - 02.mkv"] != before["Show/Show - 02.mkv"] {
			t.Errorf("%s: it had %v, and has %v", how, before, after)
		}
		before = after
	}
}
