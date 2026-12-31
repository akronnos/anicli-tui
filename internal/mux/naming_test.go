package mux

import (
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

func TestMergedName(t *testing.T) {
	const ozr = "[OZR] The Eminence in Shadow - S01E01 (v2) (BD 1080p HEVC Opus) [Dual-Audio] [DF94E169]"
	for _, tc := range []struct {
		name, tag string
		langs     int
		want      string
	}{
		{ozr, "Akron", 1, "[Akron] The Eminence in Shadow - S01E01 (BD 1080p HEVC Opus) [CRC32]"},
		{ozr, "Akron", 2, "[Akron] The Eminence in Shadow - S01E01 (BD 1080p HEVC Opus) [Dual-Audio] [CRC32]"},
		{ozr, "[Akron]", 3, "[Akron] The Eminence in Shadow - S01E01 (BD 1080p HEVC Opus) [Multi-Audio] [CRC32]"},
		{ozr, "", 1, "The Eminence in Shadow - S01E01 (BD 1080p HEVC Opus) [CRC32]"},
		// The tag comes when it was missing, and stays as it was written.
		{"[SubsPlease] Sousou no Frieren - 01 (1080p) [F02B9CEE]", "X", 2, "[X] Sousou no Frieren - 01 (1080p) [Dual-Audio] [CRC32]"},
		{"[SubsPlease] Sousou no Frieren - 01v2 (1080p) [f02b9cee]", "X", 1, "[X] Sousou no Frieren - 01 (1080p) [CRC32]"},
		{"[G] Show - 01 (BD 1080p Dual Audio HEVC)", "", 2, "Show - 01 (BD 1080p Dual Audio HEVC)"},
		{"[G] Show - 01 (BD 1080p, Dual Áudio, HEVC)", "", 1, "Show - 01 (BD 1080p, HEVC)"},
		{"[G] Show - 01 [Dual Audio][1080p]", "", 3, "Show - 01 [Multi-Audio][1080p]"},
		{"[G] Show - 01 [1080p][Multi-Subs][ABCDEF12]", "X", 2, "[X] Show - 01 [1080p][Multi-Subs][Dual-Audio][CRC32]"},
		{"[EA]Kage_no_Jitsuryokusha!_01v3_[1280x720][Hi10p][48E9286C]", "X", 1, "[X]_Kage_no_Jitsuryokusha!_01_[1280x720][Hi10p][CRC32]"},
		// Scene names have the group last.
		{"Frieren.S01E05v2.1080p.CR.WEB-DL.DUAL.AAC2.0.H.264-VARYG", "X", 1, "Frieren.S01E05.1080p.CR.WEB-DL.AAC2.0.H.264-X"},
		{"Frieren.S01E05.1080p.CR.WEB-DL.AAC2.0.H.264-VARYG", "", 2, "Frieren.S01E05.1080p.CR.WEB-DL.AAC2.0.H.264.Dual-Audio"},
		{"Frieren S01E05 1080p CR WEB-DL AAC2.0 H 264-VARYG", "My Tag", 1, "Frieren S01E05 1080p CR WEB-DL AAC2.0 H 264-My Tag"},
		// Nothing here is a group, a version, a checksum or a count.
		{"Frieren - 01", "", 1, "Frieren - 01"},
		{"Frieren - 01", "X", 2, "[X] Frieren - 01 [Dual-Audio]"},
		{"[01] Spider-Man 1080p WEB-DL", "", 1, "[01] Spider-Man 1080p WEB-DL"},
		{"Dual! Parallel Trouble Adventure - 01 [20190405]", "", 1, "Dual! Parallel Trouble Adventure - 01 [20190405]"},
		{"[G]", "", 1, "[G]"},
		{"[BD] Yahari... Zoku - 01... (v2)", "X", 1, "[X] [BD] Yahari... Zoku - 01..."},
		{"[Oshi no Ko] - 01 (1080p)", "X", 1, "[X] [Oshi no Ko] - 01 (1080p)"},
		{"[SubsPlease] [Oshi no Ko] - 01 (1080p)", "X", 1, "[X] [Oshi no Ko] - 01 (1080p)"},
		{"[SubsPlease] 01 (1080p)", "X", 1, "[X] 01 (1080p)"},
		// The group may come last too.
		{"Show - 01 (BD 1080p)[OZR][ABCDEF12]", "X", 2, "Show - 01 (BD 1080p)[Dual-Audio][X][CRC32]"},
		{"Show - 01 [1080p] [OZR] [ABCDEF12]", "", 1, "Show - 01 [1080p] [CRC32]"},
		{"Show - 01 [BD 1080p] [Multi-Subs]", "X", 1, "[X] Show - 01 [BD 1080p] [Multi-Subs]"},
	} {
		if got := mergedName(tc.name+".mkv", tc.tag, tc.langs, false); got != tc.want+".mkv" {
			t.Errorf("%s, tag %q, %d language(s):\n%s\nwant\n%s", tc.name, tc.tag, tc.langs, got, tc.want)
		}
	}
}

func TestMergedFolder(t *testing.T) {
	const ozr = "The Eminence in Shadow S01 (v2) (BD 1080p HEVC Opus) [Dual-Audio] [OZR]"
	for _, tc := range []struct {
		name, tag string
		langs     int
		want      string
	}{
		{ozr, "Me", 1, "The Eminence in Shadow S01 (BD 1080p HEVC Opus) [Me]"},
		{ozr, "Me", 2, "The Eminence in Shadow S01 (BD 1080p HEVC Opus) [Dual-Audio] [Me]"},
		{ozr, "", 1, "The Eminence in Shadow S01 (BD 1080p HEVC Opus)"},
		{"The Eminence in Shadow S01 (BD 1080p HEVC Opus) [OZR]", "Me", 2, "The Eminence in Shadow S01 (BD 1080p HEVC Opus) [Dual-Audio] [Me]"},
		{"[SubsPlease] Sousou no Frieren (01-28) (1080p) [Batch]", "Me", 1, "[Me] Sousou no Frieren (01-28) (1080p) [Batch]"},
		{"[Anitsu] NGNL [ABCDEF12]", "Me", 1, "[Me] NGNL"},
		{"Frieren.S01.1080p.CR.WEB-DL.DUAL.AAC2.0.H.264-VARYG", "Me", 1, "Frieren.S01.1080p.CR.WEB-DL.AAC2.0.H.264-Me"},
		{"Show S01v2 [Dual Audio][1080p]", "Me", 1, "Show S01 [1080p]"},
	} {
		if got := mergedName(tc.name, tc.tag, tc.langs, true); got != tc.want {
			t.Errorf("%s, tag %q, %d language(s):\n%s\nwant\n%s", tc.name, tc.tag, tc.langs, got, tc.want)
		}
	}
	for _, name := range []string{
		"Kage no Jitsuryokusha ni Naritakute!", "Season 1", "S01", "2nd Season (2019)", "Extras", "[2014] No Game No Life", "[BD] 1080p",
		"[Oshi no Ko]", "[Oshi no Ko] 2nd Season", "Yahari Ore no... Zoku", "Fate stay night (2014) [UBW]", "Dual! Parallel Trouble Adventure",
		"Show (TV)", "Show S01 (BD 1080p)", "Show S01 1080p [Multi-Subs]", "Letra K", "-", "Spider-Man 1080p WEB-DL",
	} {
		for languages := range 4 {
			if got := mergedName(name, "Me", languages, true); got != name {
				t.Errorf("%q became %q", name, got)
			}
		}
	}
}

// Every folder of a release is renamed, for all the episodes in it alike.
func TestRenameFolders(t *testing.T) {
	const release = "Show S01 (v2) (BD 1080p) [Dual-Audio] [OZR]"
	job := func(rel string, keep int, langs ...string) *Job {
		j := &Job{pair: pair{video: &file{rel: rel, keep: keep}}}
		for _, l := range langs {
			j.tracks = append(j.tracks, foundTrack{kind: transfer.MuxAudio, lang: l})
		}
		return j
	}
	for _, tc := range []struct {
		name    string
		jobs    []*Job
		want    []string
		pending bool
	}{
		{"one language", []*Job{job("Anime/"+release+"/Season 1/[OZR] 01.mkv", 0, "jpn"), job("Anime/"+release+"/Season 2/[OZR] 01.mkv", 0, "jpn", "jpn")},
			[]string{"Anime/Show S01 (BD 1080p) [Me]/Season 1/[Me] 01.mkv", "Anime/Show S01 (BD 1080p) [Me]/Season 2/[Me] 01.mkv"}, false},
		{"not all with two", []*Job{job("Anime/"+release+"/[OZR] 01.mkv", 1, "jpn"), job("Anime/"+release+"/[OZR] 02.mkv", 1, "jpn", "por")},
			[]string{"Anime/Show S01 (BD 1080p) [Dual-Audio] [Me]/[Me] 01.mkv", "Anime/Show S01 (BD 1080p) [Dual-Audio] [Me]/[Me] 02 [Dual-Audio].mkv"}, false},
		{"release folder first", []*Job{job(release+"/[OZR] 01.mkv", 0, "jpn")}, []string{"Show S01 (BD 1080p) [Me]/[Me] 01.mkv"}, true},
		{"a folder without a group", []*Job{job("Show S01 (BD 1080p)/01.mkv", 0, "jpn")}, []string{"Show S01 (BD 1080p)/[Me] 01.mkv"}, false},
		{"one that tells its audio", []*Job{job("Show S01 (BD 1080p FLAC)/01.mkv", 0, "jpn")}, []string{"Show S01 (BD 1080p FLAC)/[Me] 01.mkv"}, true},
		{"chosen folder", []*Job{job(release+"/[G] Extras/[OZR] 01.mkv", 1, "jpn")}, []string{release + "/[Me] Extras/[Me] 01.mkv"}, false},
		{"chosen file", []*Job{job("Show/[OZR] 01v2.mkv", 2, "jpn")}, []string{"Show/[OZR] 01v2.mkv"}, false},
	} {
		p := &Plan{Jobs: tc.jobs, opts: Options{Tag: "Me"}}
		if got := p.ContainerPending(); got != tc.pending {
			t.Errorf("%s: ContainerPending = %v", tc.name, got)
		}
		p.rename()
		for i, j := range p.Jobs {
			if j.Rel != tc.want[i] {
				t.Errorf("%s:\n%s\nwant\n%s", tc.name, j.Rel, tc.want[i])
			}
		}
	}
}

// A name too long to be kept whole loses the end of the title, not the
// checksum.
func TestMergedNameKeepsTheChecksumOfLongNames(t *testing.T) {
	for _, title := range []string{strings.Repeat("Title ", 19), strings.Repeat("Title ", 40)} {
		got := mergedName("[G] "+title+"- 01 [ABCDEF12].mkv", "Some lengthy tag", 1, false)
		if !strings.HasPrefix(got, "[Some lengthy tag] Title") || !strings.HasSuffix(got, crcMark+".mkv") || paths.SafeName(got) != got {
			t.Errorf("%q", got)
		}
		if sealed := strings.Replace(got, crcMark, "[12345678]", 1); paths.SafeName(sealed) != sealed {
			t.Errorf("too long once finished: %q", sealed)
		}
	}
}

func TestOwnOutputs(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		files map[string]bool
	}{
		{"Me", map[string]bool{
			"d/[G] Show - 01v2 [Dual-Audio] [AAAAAAAA].mkv": false, "d/[Me] Show - 01 [BBBBBBBB].mkv": true, "d/[Me] Show - 01 [Dual-Audio] [CCCCCCCC].mkv": true,
			"d/Show - 01 [DDDDDDDD].mkv":      true, // from before there was a tag
			"d/[Me] Show - 02 [BBBBBBBB].mkv": false, "e/[Me] Show - 01 [BBBBBBBB].mkv": false,
		}},
		{"", map[string]bool{"Show - 01.mkv": false, "Show - 01 [mux].mkv": true, "Show - 01 [mux 2].mkv": true, "Show - 02 [mux].mkv": false}},
		{"", map[string]bool{"Show - 01.mp4": false, "Show - 01 [Dual-Audio].mkv": true}},
		// Two that may each come from the other.
		{"", map[string]bool{"Show - 01.mkv": false, "Show - 01 [Dual-Audio].mkv": false}},
		// The release's folder has another name then, wherever it is.
		{"Me", map[string]bool{
			"/d/[X] y/Anime/Show (v2) (1080p) [OZR]/S1/[OZR] 01 [AAAAAAAA].mkv":             false,
			"/d/[X] y/Anime/Show (1080p) [Me]/S1/[Me] 01 [BBBBBBBB].mkv":                    true,
			"/d/[X] y/Anime/Show (1080p) [Dual-Audio] [Me]/S1/[Me] 01 [BBBBBBBB].mkv":       true,
			"/d/[X] y/Anime/Show (1080p) [Dual-Audio] [Me]/S1/[Me] 02 [BBBBBBBB].mkv":       false,
			"/d/[X] y/Anime/Show (v2) (1080p) [OZR]/S1/[Me] 01 [Dual-Audio] [CCCCCCCC].mkv": true,
			"/d/[X] y/Anime 2/Show (1080p) [Me]/S1/[Me] 01 [BBBBBBBB].mkv":                  false,
		}},
		// The audio of a merge may be another than its video's.
		{"Me", map[string]bool{
			"[G] Show (1080p FLACx2) [Dual-Audio]/[G] Show - 01 (1080p FLACx2) [AAAAAAAA].mkv": false,
			"[Me] Show (1080p FLAC)/[Me] Show - 01 (1080p FLAC) [BBBBBBBB].mkv":                true,
			"[Me] Show (1080p FLACx2)/[Me] Show - 01 (1080p FLACx2) [BBBBBBBB].mkv":            true,
			"[Me] Show (1080p FLAC AAC)/[Me] Show - 01 (1080p AAC) [CCCCCCCC].mkv":             true,
			"[Me] Show (1080p AAC)/[Me] Show - 02 (1080p AAC) [CCCCCCCC].mkv":                  false,
			"[Me] Show (720p AAC)/[Me] Show - 01 (720p AAC) [CCCCCCCC].mkv":                    false,
			"[H] Show (1080p Opus)/[H] Show - 01 (1080p Opus) [DDDDDDDD].mkv":                  false,
			// No merge without a tag said another audio, while there is a tag.
			"Show (1080p AAC)/Show - 01 (1080p AAC) [EEEEEEEE].mkv": false,
		}},
		{"", map[string]bool{"[G] Show - 01 (FLACx2).mkv": false, "Show - 01 (AAC).mkv": true, "Show - 02 (AAC).mkv": false}},
		{"Me", map[string]bool{"[G] Show - 01 [BD FLAC].mp4": false, "[G] Show - 01 [BD AAC].mkv": false, "[Me] Show - 01 [BD AAC].mkv": true, "[Me] Show - 01 [BD Opus].mkv": true}},
		{"G", map[string]bool{"[G] Show - 01 [BD FLAC].mkv": false, "[G] Show - 01 [BD AAC].mkv": false}},
		// Only the checksum tells these apart: neither is taken for the other's result.
		{"G", map[string]bool{"[G] Show - 01 [AAAAAAAA].mkv": false, "[G] Show - 01 [BBBBBBBB].mkv": false, "[G] Show - 01 [CCCCCCCC] [mux].mkv": true}},
	} {
		var files []string
		for f := range tc.files {
			files = append(files, f)
		}
		own := ownOutputs(files, tc.tag)
		for f, want := range tc.files {
			if own[f] != want {
				t.Errorf("tag %q: %s: own result = %v", tc.tag, f, own[f])
			}
		}
	}
}

// The checksum in a merged file's name is its own, and does not keep it from
// being found again. Neither does the audio, which is one of the two of its video.
func TestMergedNames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	shows, subs := filepath.Join(dir, "Show"), filepath.Join(dir, "subs")
	const original = "[OZR] Show - 01v2 (BD 1080p FLACx2) [Dual-Audio] [DF94E169].mkv"
	video := makeVideo(t, filepath.Join(shows, original), "30", "jpn", "eng")
	makeVideo(t, filepath.Join(shows, "[OZR] Show - 02 (BD 1080p FLACx2) [Dual-Audio] [0A1B2C3D].mkv"), "35", "jpn", "eng")
	for _, n := range []string{"1", "2"} {
		write(t, filepath.Join(subs, "ep0"+n+".por.srt"), strings.ReplaceAll(srt, "%", "hi"))
	}
	opts := Options{
		Video: []string{shows},
		Subs:  TrackSource{Targets: []string{subs}},
		Audio: TrackSource{Langs: []string{"jpn"}},
		Tag:   "Me", Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	}
	list := func(dir string) []string {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(dir, "*"))
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range found {
			found[i] = filepath.Base(f)
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			found[i] = strings.Replace(found[i], fmt.Sprintf("[%08X]", crc32.ChecksumIEEE(data)), "[right]", 1)
		}
		slices.Sort(found)
		return found
	}
	merge := func(force bool, tag string) Result {
		t.Helper()
		opts.Tag = tag
		p := prepared(t, ctx, opts)
		defer p.Close()
		if len(p.Jobs) != 2 {
			t.Fatalf("an earlier result was taken as a source: %+v", p.Pairs())
		}
		tracker := transfer.NewTracker("x", nil)
		res, err := p.Download(ctx, DownloadOptions{DestDir: dir, Force: force, Tracker: tracker})
		if err != nil || len(res.Failed) != 0 {
			t.Fatalf("Download = %+v, %v", res, err)
		}
		if w := tracker.Snapshot().Work; !w.IsZero() {
			t.Errorf("merging what is here counts as %+v", w)
		}
		for i, f := range append(res.Files, res.Skipped...) {
			if got := tracker.Snapshot().Files[i].Name; got != "Show/"+filepath.Base(f) {
				t.Errorf("listed as %q, want %q", got, filepath.Base(f))
			}
		}
		return res
	}
	sources := []string{"[OZR] Show - 01v2 (BD 1080p FLACx2) [Dual-Audio] [DF94E169].mkv", "[OZR] Show - 02 (BD 1080p FLACx2) [Dual-Audio] [0A1B2C3D].mkv"}
	want := append([]string{"[Me] Show - 01 (BD 1080p FLAC) [right].mkv", "[Me] Show - 02 (BD 1080p FLAC) [right].mkv"}, sources...)
	first := merge(false, "Me") // into the folder of the sources
	if got := list(shows); !slices.Equal(got, want) {
		t.Fatalf("after merging:\n%s", strings.Join(got, "\n"))
	}
	if res := merge(false, "Me"); !slices.Equal(res.Skipped, first.Files) {
		t.Errorf("not found again: %+v", res)
	}
	// Done again, it takes the place of the earlier one.
	if res := merge(true, "Me"); len(res.Files) != 2 || !slices.Equal(list(shows), want) {
		t.Errorf("after merging again: %+v\n%s", res, strings.Join(list(shows), "\n"))
	}

	// With the group's own tag only the checksum would tell them apart.
	opts.Audio = TrackSource{}
	mine, err := os.ReadDir(shows)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range mine {
		if strings.HasPrefix(e.Name(), "[Me]") {
			_ = os.Remove(filepath.Join(shows, e.Name()))
		}
	}
	for range 2 {
		merge(true, "OZR")
	}
	want = []string{"[OZR] Show - 01 (BD 1080p FLACx2) [Dual-Audio] [right].mkv", sources[0], sources[1], "[OZR] Show - 02 (BD 1080p FLACx2) [Dual-Audio] [right] [mux].mkv"}
	slices.Sort(want)
	if got := list(shows); !slices.Equal(got, want) {
		t.Errorf("with the group's own tag:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if info := probe(t, video); len(info.Audio) != 2 {
		t.Error("the source changed")
	}

	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	so := StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: t.TempDir(), Password: "pw", DriveChunkSize: "8M"}}
	p := prepared(t, ctx, opts)
	all := p.Jobs
	p.Jobs = all[:1]
	res, err := p.Stream(ctx, so)
	if err != nil {
		t.Fatal(err)
	}
	// Only the episode that is not there yet is merged, whatever the checksum
	// in the name of the other one.
	target := res.RemoteTarget
	p = prepared(t, ctx, opts)
	so.Tracker = transfer.NewTracker("x", nil)
	if res, err = p.Stream(ctx, so); err != nil || res.AddedTo != target || res.FilesCount != 1 || res.FilesPresent != 1 {
		t.Fatalf("adding an episode = %+v, %v", res, err)
	}
	if f := so.Tracker.Snapshot().Files; len(f) != 1 || !strings.Contains(f[0].Name, " - 02 ") {
		t.Errorf("sent %+v", f)
	}
	if w := so.Tracker.Snapshot().Work; w.Sent.Bytes != res.CipherBytes || w.Received.Bytes != 0 {
		t.Errorf("sending %d bytes counts as %+v", res.CipherBytes, w)
	}
	p = prepared(t, ctx, opts)
	if res, err = p.Stream(ctx, so); err != nil || !res.Skipped || res.FilesPresent != 2 {
		t.Fatalf("with nothing to add = %+v, %v", res, err)
	}
	lib, err := player.Resolve(ctx, []string{"remote:" + target}, player.ResolveOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	if len(lib.Items) != 2 {
		t.Fatalf("%d files uploaded", len(lib.Items))
	}
	for i, it := range lib.Items {
		rc, err := openItem(ctx, it)
		if err != nil {
			t.Fatal(err)
		}
		sum := crc32.NewIEEE()
		_, err = io.Copy(sum, rc)
		_ = rc.Close()
		if want := fmt.Sprintf("Show/[OZR] Show - 0%d (BD 1080p FLACx2) [Dual-Audio] [%08X].mkv", i+1, sum.Sum32()); err != nil || it.Path != want {
			t.Errorf("uploaded as %q, want %q (%v)", it.Path, want, err)
		}
	}
}

// The release's folder is renamed too, and what is merged there is found again
// when the anime's folder is the source.
func TestMergedIntoRenamedFolder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	const release, renamed = "Show S01 (v2) (BD 1080p) [Dual-Audio] [OZR]", "Show S01 (BD 1080p) [Me]"
	anime := filepath.Join(dir, "Kage no Jitsuryokusha")
	makeVideo(t, filepath.Join(anime, release, "[OZR] Show - S01E01 (v2) (BD 1080p) [Dual-Audio] [DF94E169].mkv"), "30", "jpn", "eng")
	subs := write(t, filepath.Join(dir, "subs", "ep01.por.srt"), strings.ReplaceAll(srt, "%", "hi"))
	opts := Options{
		Video: []string{anime},
		Subs:  TrackSource{Targets: []string{subs}},
		Audio: TrackSource{Langs: []string{"jpn"}},
		Tag:   "Me", Resolve: player.ResolveOptions{TempDir: t.TempDir()},
	}
	var merged string
	for run, force := range []bool{false, false, true} {
		p := prepared(t, ctx, opts)
		if len(p.Jobs) != 1 {
			t.Fatalf("run %d: an earlier result was taken as a source: %+v", run, p.Pairs())
		}
		res, err := p.Download(ctx, DownloadOptions{DestDir: dir, Force: force})
		p.Close()
		if err != nil || len(res.Failed) != 0 || len(res.Skipped) != run%2 {
			t.Fatalf("run %d: %+v, %v", run, res, err)
		}
		if run == 0 {
			merged = res.Files[0]
			if data, err := os.ReadFile(merged); err != nil || merged != filepath.Join(anime, renamed, fmt.Sprintf("[Me] Show - S01E01 (BD 1080p) [%08X].mkv", crc32.ChecksumIEEE(data))) {
				t.Fatalf("merged as %s (%v)", merged, err)
			}
		}
	}
	for folder, want := range map[string]int{release: 1, renamed: 1} {
		if files, err := os.ReadDir(filepath.Join(anime, folder)); err != nil || len(files) != want {
			t.Errorf("%s has %d files (%v)", folder, len(files), err)
		}
	}

	// Taken by itself, the release's folder names the container: after the anime.
	opts.Video = []string{filepath.Join(anime, release)}
	so := transfer.StreamOptions{RemoteDir: t.TempDir(), Password: "pw"}
	p := prepared(t, ctx, opts)
	defer p.Close()
	if got, want := p.UploadTarget(so), filepath.Join(so.RemoteDir, "Letra S", "Show.tar.enc"); got != want || !p.ContainerPending() {
		t.Errorf("would be uploaded to %s, want %s", got, want)
	}
	// The one of an earlier version has the whole name of the folder.
	if got := transfer.ContainerCandidates(so, p.layout()); !slices.Contains(got, filepath.Join(so.RemoteDir, "Letra S", "Show_S01_(BD_1080p)_[Me].tar.enc")) {
		t.Errorf("looked for as %q", got)
	}
}
