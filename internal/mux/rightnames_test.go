package mux

import (
	"fmt"
	"math/rand/v2"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer/mkvtest"
)

// heard is the audio of a merged file, as reading it tells: "jpn FLAC 2".
func heard(tracks ...string) audio {
	var out []foundTrack
	for _, t := range tracks {
		lang, rest, _ := strings.Cut(t, " ")
		f := made(rest)[0]
		if f.lang = lang; lang == "?" {
			f.lang = ""
		}
		out = append(out, f)
	}
	return audioOf(out, nil)
}

func entries(names ...string) (out []crypto.TarEntryMeta) {
	for _, p := range names {
		p, dir := strings.CutSuffix(p, "/")
		out = append(out, crypto.TarEntryMeta{Path: p, IsDir: dir, Size: int64(len(p))})
	}
	return out
}

// what lists what r renames, and what it has to leave.
func (r *RightNames) what() (out []string) {
	for _, it := range r.List {
		out = append(out, it.Path+" -> "+it.To)
	}
	for _, p := range r.Taken {
		out = append(out, "taken: "+p)
	}
	return out
}

func TestRightNames(t *testing.T) {
	jpn, dub := heard("jpn Opus 2"), heard("jpn Opus 2", "por AAC 2", "por AAC 2")
	for _, tc := range []struct {
		what  string
		tag   string
		has   audio
		files []string
		want  []string
	}{
		{"a track that was left out", "akronnos", heard("jpn FLAC 2"), []string{
			"91 Days/[akronnos] 91 Days (BDRip 1080p x264 FLACx2)/[akronnos] 91 Days - 01 (BDRip 1080p x264 FLACx2) [DB77FED8].mkv",
			"91 Days/[akronnos] 91 Days (BDRip 1080p x264 FLACx2)/[akronnos] 91 Days - 02 (BDRip 1080p x264 FLACx2) [45CD3D0E].mkv",
			"91 Days/[akronnos] 91 Days (BDRip 1080p x264 FLACx2)/cover.jpg",
		}, []string{
			"91 Days/[akronnos] 91 Days (BDRip 1080p x264 FLACx2) -> [akronnos] 91 Days (BDRip 1080p x264 FLAC)",
			"91 Days/[akronnos] 91 Days (BDRip 1080p x264 FLACx2)/[akronnos] 91 Days - 01 (BDRip 1080p x264 FLACx2) [DB77FED8].mkv -> [akronnos] 91 Days - 01 (BDRip 1080p x264 FLAC) [DB77FED8].mkv",
			"91 Days/[akronnos] 91 Days (BDRip 1080p x264 FLACx2)/[akronnos] 91 Days - 02 (BDRip 1080p x264 FLACx2) [45CD3D0E].mkv -> [akronnos] 91 Days - 02 (BDRip 1080p x264 FLAC) [45CD3D0E].mkv",
		}},
		{"dots, next to a season that is right", "akronnos", jpn, []string{
			"Dr. Stone/", "Dr. Stone/[akronnos] Dr. STONE - Stone Wars [BD 1080p Opus]/[akronnos] Dr. STONE - Stone Wars - 01 [BD 1080p Opus] [3DA98E0A].mkv",
			"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos/Dr.STONE.S01E01.1080p.BluRay.Opus2.0.x265-akronnos.mkv",
			"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos/Extras/Dr.STONE.S01NCED1.1080p.BluRay.Opus2.0.x265-akronnos.mkv",
			"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos/OST/01 - LIFE.mp3",
		}, []string{
			"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos -> [akronnos] Dr. Stone S01 (1080p BluRay Opus2.0 x265)",
			"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos/Dr.STONE.S01E01.1080p.BluRay.Opus2.0.x265-akronnos.mkv -> [akronnos] Dr. Stone - S01E01 (1080p BluRay Opus2.0 x265).mkv",
			"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos/Extras/Dr.STONE.S01NCED1.1080p.BluRay.Opus2.0.x265-akronnos.mkv -> [akronnos] Dr. Stone - S01NCED1 (1080p BluRay Opus2.0 x265).mkv",
		}},
		{"dots in a folder that is right", "akronnos", jpn, []string{
			"When They Cry Higurashi S03/[akronnos] When They Cry Higurashi S03 (BD 1080p AVC Opus 2.0)/When.They.Cry.Higurashi.S03E01.BluRay.1080p.AVC.Opus2.0-akronnos.mkv",
		}, []string{
			"When They Cry Higurashi S03/[akronnos] When They Cry Higurashi S03 (BD 1080p AVC Opus 2.0)/When.They.Cry.Higurashi.S03E01.BluRay.1080p.AVC.Opus2.0-akronnos.mkv -> [akronnos] When They Cry Higurashi - S03E01 (BluRay 1080p AVC Opus2.0).mkv",
		}},
		{"dubs that nothing tells of", "akronnos", dub, []string{
			"C/Classroom of the Elite 3rd Season [BD 1080p x265 OPUS][DUAL][akronnos]/Classroom of the Elite 3rd Season - 01 [BD 1080p x265 OPUS][DUAL][akronnos].mkv",
			"C/Classroom.of.the.Elite.S04.1080p.BluRay.Opus2.0.x265.Dual-Audio-akronnos/Classroom.of.the.Elite.S04E01.1080p.BluRay.Opus2.0.x265.Dual-Audio-akronnos.mkv",
			"C/Classroom of the Elite 2nd Season [BD 1080p x265 OPUS][DUAL][Anipakku]/Classroom of the Elite 2nd Season - 01 [BD 1080p x265 OPUS][DUAL][Anipakku].mkv",
		}, []string{
			"C/Classroom of the Elite 3rd Season [BD 1080p x265 OPUS][DUAL][akronnos] -> Classroom of the Elite 3rd Season [BD 1080p x265 OPUS AAC][DUAL][akronnos]",
			"C/Classroom of the Elite 3rd Season [BD 1080p x265 OPUS][DUAL][akronnos]/Classroom of the Elite 3rd Season - 01 [BD 1080p x265 OPUS][DUAL][akronnos].mkv -> Classroom of the Elite 3rd Season - 01 [BD 1080p x265 OPUS AAC][DUAL][akronnos].mkv",
			"C/Classroom.of.the.Elite.S04.1080p.BluRay.Opus2.0.x265.Dual-Audio-akronnos -> [akronnos] Classroom of the Elite S04 (1080p BluRay Opus2.0 AAC2.0 x265) [Dual-Audio]",
			"C/Classroom.of.the.Elite.S04.1080p.BluRay.Opus2.0.x265.Dual-Audio-akronnos/Classroom.of.the.Elite.S04E01.1080p.BluRay.Opus2.0.x265.Dual-Audio-akronnos.mkv -> [akronnos] Classroom of the Elite - S04E01 (1080p BluRay Opus2.0 AAC2.0 x265) [Dual-Audio].mkv",
		}},
		{"names that others gave", "akronnos", dub, []string{
			"K/[EA] Kage (BDRip 1080p HEVC FLAC) [akronnos]/[EA] Kage - 01 (BDRip 1080p HEVC FLAC) [akronnos].mkv",
			"K/[akronnos] Kage [BDRip 1080p HEVC FLAC]/Extras/[Shadow Garden] Kage - NCED01a [A907F6A0] [BDRip 1080p HEVC FLAC].mkv",
			"K/Kage.S01.1080p.BluRay.FLACx2.x265-akronnosX/Kage.S01E01.1080p.BluRay.FLACx2.x265-akronnosX.mkv",
			"K/Spider-akronnos.mkv", "K/akronnos.mkv", "K/[akronnos].mkv", "K/Show.S01E01.1080p.FLACx2.x265-akronnos.mp4",
		}, nil},
		{"what goes with an episode", "Me", jpn, []string{
			"S/[Me] Show - 01 [1080p FLAC].mkv", "S/[Me] Show - 01 [1080p FLAC].por.srt", "S/[Me] Show - 01 [1080p FLAC].mp4",
			"S/[Me] Show - 02.mkv", "S/[Me] Show - 02.5.mkv", "S/[Me] Show - 02.5.srt", "S/[Me] Show - 01.txt",
			"S/Show.S01E03.1080p.FLAC.x265-Me.mkv", "S/Show.S01E03.1080p.FLAC.x265-Me.ass", "S/Show.S01E03.1080p.FLAC.x265-Mean.ass",
		}, []string{
			"S/Show.S01E03.1080p.FLAC.x265-Me.ass -> [Me] Show - S01E03 (1080p Opus x265).ass",
			"S/Show.S01E03.1080p.FLAC.x265-Me.mkv -> [Me] Show - S01E03 (1080p Opus x265).mkv",
			"S/[Me] Show - 01 [1080p FLAC].mkv -> [Me] Show - 01 [1080p Opus].mkv",
			"S/[Me] Show - 01 [1080p FLAC].por.srt -> [Me] Show - 01 [1080p Opus].por.srt",
		}},
		{"names that are taken", "Me", jpn, []string{
			"S/Show.S01.1080p.FLAC.x265-Me/Show.S01E01.1080p.FLAC.x265-Me.mkv", "S/[me] show s01 (1080p opus x265)/cover.jpg",
			"T/Show.S01E01.1080p.FLAC.x265-Me.mkv", "T/Show.S01E01.1080p.AAC.x265-Me.mkv", "T/[Me] Show - 02 [FLAC 1080p].mkv", "T/[Me] Show - 02 [Opus 1080p].mkv",
		}, []string{
			"S/Show.S01.1080p.FLAC.x265-Me/Show.S01E01.1080p.FLAC.x265-Me.mkv -> [Me] Show - S01E01 (1080p Opus x265).mkv",
			"T/Show.S01E01.1080p.FLAC.x265-Me.mkv -> [Me] Show - S01E01 (1080p Opus x265).mkv",
			"taken: S/Show.S01.1080p.FLAC.x265-Me", "taken: T/Show.S01E01.1080p.AAC.x265-Me.mkv", "taken: T/[Me] Show - 02 [FLAC 1080p].mkv",
		}},
		{"a tag of two words, and one that nothing tells apart from a title", "My Tag", jpn, []string{
			"A/Show.S01E01.1080p.FLAC.x265-My.Tag.mkv", "A/Show S01E02 1080p FLAC H 264-My Tag.mkv", "A/[My Tag] 03 (1080p FLAC).mkv", "A/Show - 04 (1080p FLAC) [My Tag].mkv",
		}, []string{
			"A/Show S01E02 1080p FLAC H 264-My Tag.mkv -> [My Tag] Show - S01E02 (1080p Opus H 264).mkv",
			"A/Show - 04 (1080p FLAC) [My Tag].mkv -> Show - 04 (1080p Opus) [My Tag].mkv",
			"A/Show.S01E01.1080p.FLAC.x265-My.Tag.mkv -> [My Tag] Show - S01E01 (1080p Opus x265).mkv",
			"A/[My Tag] 03 (1080p FLAC).mkv -> [My Tag] 03 (1080p Opus).mkv",
		}},
		{"a folder that is noted, and a count that is wrong", "Me", jpn, []string{
			"S/Show.S01.1080p.FLAC.x265-Me [Deband]/Show.S01E01.1080p.FLAC.x265.Multi-Audio-Me.mkv", "S/[Me] Show - 02 (1080p Opus) [Dual-Audio] [0A1B2C3D].mkv",
		}, []string{
			"S/Show.S01.1080p.FLAC.x265-Me [Deband] -> [Me] Show S01 (1080p Opus x265) [Deband]",
			"S/Show.S01.1080p.FLAC.x265-Me [Deband]/Show.S01E01.1080p.FLAC.x265.Multi-Audio-Me.mkv -> [Me] Show - S01E01 (1080p Opus x265).mkv",
			"S/[Me] Show - 02 (1080p Opus) [Dual-Audio] [0A1B2C3D].mkv -> [Me] Show - 02 (1080p Opus) [0A1B2C3D].mkv",
		}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			has := make(map[string]audio)
			for _, p := range tc.files {
				has[p] = tc.has
			}
			got := rightNames(entries(tc.files...), tc.tag, has).what()
			slices.Sort(got)
			want := slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(got, want) {
				t.Errorf("\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// They are shown in the order of the contents, each folder with its files, and done from
// the inside out: what is in a folder is found where it was.
func TestOrderOfRightNames(t *testing.T) {
	const x = "Show/Show.S01.1080p.FLAC.x265-Me"
	files := []string{x + " [Deband]/Show.S01E01.1080p.FLAC.x265-Me.mkv", x + "/NC/Show.S01NCED1.1080p.FLAC.x265-Me.mkv", x + "/Show.S01E10.1080p.FLAC.x265-Me.mkv", x + "/Show.S01E2.1080p.FLAC.x265-Me.mkv"}
	has := make(map[string]audio)
	for _, p := range files {
		has[p] = heard("jpn FLAC 2")
	}
	r := rightNames(entries(files...), "Me", has)
	var shown []string
	for _, it := range r.List {
		shown = append(shown, it.Path)
	}
	if want := []string{x, files[1], files[3], files[2], x + " [Deband]", files[0]}; !slices.Equal(shown, want) {
		t.Errorf("shown as\n%s\nwant\n%s", strings.Join(shown, "\n"), strings.Join(want, "\n"))
	}
	moves := r.Edit().Move
	for i, m := range moves {
		if path.Dir(m.From) != path.Dir(m.To) {
			t.Errorf("%s leaves its folder: %s", m.From, m.To)
		}
		for _, before := range moves[:i] {
			if strings.HasPrefix(m.From, before.From+"/") {
				t.Errorf("%s is renamed after its folder", m.From)
			}
		}
	}
	if len(moves) != 6 {
		t.Errorf("%d moves", len(moves))
	}
}

// A commentary isn't told of, as the merge didn't, and neither is what doesn't say its
// language.
func TestDubsAreTold(t *testing.T) {
	const is = "[Me] Show - 01 (1080p FLAC).mkv"
	for _, tc := range []struct {
		has  audio
		want string
	}{
		{heard("jpn FLAC 2", "jpn AC3 2"), is},
		{heard("jpn FLAC 2", "? AC3 2"), "[Me] Show - 01 (1080p FLAC) [Dual-Audio].mkv"}, // as merges count it
		{heard("jpn FLAC 2", "por AC3 2"), "[Me] Show - 01 (1080p FLAC AC3) [Dual-Audio].mkv"},
		{heard("por AC3 2", "jpn FLAC 2", "jpn Opus 2"), "[Me] Show - 01 (1080p FLAC AC3) [Dual-Audio].mkv"},
		{heard("jpn FLAC 2", "por FLAC 2"), "[Me] Show - 01 (1080p FLAC) [Dual-Audio].mkv"},
		{heard("jpn FLAC 2", "por FLAC 2", "por AC3 2"), "[Me] Show - 01 (1080p FLAC) [Dual-Audio].mkv"}, // a second one in Portuguese
		{heard("jpn AAC 2"), "[Me] Show - 01 (1080p AAC).mkv"},
		{heard("jpn WMAV2 2"), is},
		{heard(), is},
	} {
		if got := rightName(is, nil, "Me", tc.has, false); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.has, got, tc.want)
		}
	}
}

// What an earlier merge called a file is put right to what a merge calls it today, and
// that stays.
func TestRightNamesAreTodays(t *testing.T) {
	releases := []string{
		"Show/Show.S01.1080p.BluRay.Opus2.0.x265-FLE/Show.S01E05.1080p.BluRay.Opus2.0.x265-FLE",
		"Show/Show.S01.1080p.BluRay.Opus2.0.x265-FLE [Deband]/Show.S01E05v2.1080p.BluRay.Opus2.0.x265-FLE",
		"Another/Frieren.S01.1080p.CR.WEB-DL.DUAL.AAC2.0.H.264-VARYG/Frieren.S01E05.Title.of.It.1080p.CR.WEB-DL.DUAL.AAC2.0.H.264-VARYG",
		"Show (2019)/Show.2019.S02.1080p.BluRay.FLACx2.x264-G/Show.2019.S02E01.1080p.BluRay.FLACx2.x264-G",
		"Show S01E05 1080p CR WEB-DL AAC2.0 H 264-VARYG", "Show (2019).S01E02.1080p.BluRay.DD+5.1.x265-G",
		"[UDF] 91 Days (BDRip 1080p x264 FLACx2) [Dual-Audio]/[UDF] 91 Days - 10v2 (BDRip 1080p x264 FLACx2) [dual-audio] [A0865391]",
		"A/[OZR] Kage S01 (v2) (BD 1080p HEVC Opus) [Dual-Audio]/[OZR] Kage - S01E01 (v2) (BD 1080p HEVC Opus) [Dual-Audio] [DF94E169]",
		"A/Kage S01 (BD 1080p HEVC OPUS-AAC) [OZR]/Kage - S01E01 (BD 1080p HEVC OPUS-AAC) [OZR][DF94E169]",
		"[EA]Kage_01v3_[1280x720][Hi10p_FLAC][48E9286C]", "[G] Show - 02 [BDRip][1080p][FLAC][AAC]",
	}
	codecs := []string{"FLAC", "Opus", "AAC", "EAC3", "AC3", "DTS", "TrueHD", "PCM"}
	r := rand.New(rand.NewPCG(3, 4))
	changed := 0
	for range 4000 {
		rel := releases[r.IntN(len(releases))] + ".mkv"
		tag := []string{"Me", "akronnos", "My Tag", "T4g"}[r.IntN(4)]
		// The video's own Japanese track, or one instead of it, and maybe a dub.
		tracks := []foundTrack{{track: track{lang: "jpn", codec: toldSounds(path.Base(rel))[0].sound.codec, channel: 2}}}
		if r.IntN(3) == 0 {
			tracks[0].codec, tracks[0].from = codecs[r.IntN(len(codecs))], &file{}
		}
		if r.IntN(2) == 0 {
			tracks = append(tracks, foundTrack{track: track{lang: "por", codec: codecs[r.IntN(len(codecs))], channel: 2}, from: &file{}})
		}
		in := make([]foundTrack, len(tracks))
		for i := range tracks {
			tracks[i].kind = 0
			in[i] = foundTrack{track: tracks[i].track}
		}
		of := audioOf(tracks, nil)
		has := func(string) audio { return of }
		was := strings.Replace(mergedRel(rel, 0, tag, formerNaming[r.IntN(len(formerNaming))], has), crcMark, "[1A2B3C4D]", 1)
		want := strings.Replace(mergedRel(rel, 0, tag, naming{}, has), crcMark, "[1A2B3C4D]", 1)
		how := fmt.Sprintf("%s with %q, tag %s", rel, tracks[len(tracks)-1].codec, tag)

		for _, from := range []string{was, want} {
			got := from
			for range 5 { // a folder at a time, as they are renamed
				done := rightNames(entries(got), tag, map[string]audio{got: audioOf(in, nil)})
				if len(done.Taken) > 0 {
					t.Fatalf("%s: taken %q", how, done.Taken)
				}
				if len(done.List) == 0 {
					break
				}
				changed++
				segs := strings.Split(got, "/")
				for _, it := range done.List {
					segs[strings.Count(it.Path, "/")] = it.To
				}
				got = strings.Join(segs, "/")
			}
			if got != want {
				t.Fatalf("%s:\n%s\nis put right to\n%s\nand not to\n%s", how, from, got, want)
			}
		}
	}
	if changed < 1000 {
		t.Errorf("only %d names had to be changed", changed)
	}
}

// The names of what was merged into a container are put right in one change, by the audio
// that is read in it, and merges still know what is there: undone, done and joined.
func TestRightNamesInAContainer(t *testing.T) {
	const (
		was1, was2 = "Show/Show.S01.1080p.x265-Me/Show.S01E01.1080p.x265-Me.mkv", "Show/Show.S01.1080p.x265-Me/Show.S01E02.1080p.x265-Me.mkv"
		now1, now2 = "Show/[Me] Show S01 (1080p x265)/[Me] Show - S01E01 (1080p x265).mkv", "Show/[Me] Show S01 (1080p x265)/[Me] Show - S01E02 (1080p x265).mkv"
		wasF, nowF = "Show/[Me] Show - 05 (1080p FLACx2) [0A1B2C3D].mkv", "Show/[Me] Show - 05 (1080p FLAC AAC) [Dual-Audio] [0A1B2C3D].mkv"
		srt        = "Show/Show.S01.1080p.x265-Me/Show.S01E02.1080p.x265-Me.por.srt"
		others     = "Show/[G] Show - 06 (1080p FLACx2).mkv"
	)
	dir := t.TempDir()
	write(t, filepath.Join(dir, was1), string(mkvtest.Video(10, "jpn A_FLAC")))
	write(t, filepath.Join(dir, was2), string(mkvtest.Video(200<<10, "jpn A_FLAC"))) // read on for its tracks
	write(t, filepath.Join(dir, wasF), string(mkvtest.Video(30, "jpn A_FLAC", "por A_AAC")))
	write(t, filepath.Join(dir, srt), "1")
	write(t, filepath.Join(dir, others), string(mkvtest.Video(40, "jpn A_FLAC")))
	container, to := inTheBackup(t, filepath.Join(dir, "Show"))
	peek := func() *archive.ArchiveIndex {
		t.Helper()
		idx, err := archive.Peek(t.Context(), container, archive.PeekOptions{Password: "pw"})
		if err != nil {
			t.Fatal(err)
		}
		return idx
	}
	find := func() *RightNames {
		t.Helper()
		r, err := FindRightNames(t.Context(), peek(), "Me", archive.RemoteInspectOptions{Password: "pw"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	edit := func(e archive.Edit) {
		t.Helper()
		if _, err := archive.EditContainer(t.Context(), peek(), e, archive.EditOptions{Password: "pw"}); err != nil {
			t.Fatal(err)
		}
	}
	old := []string{others, srt, was1, was2, wasF}
	right := []string{now1, now2, strings.TrimSuffix(now2, ".mkv") + ".por.srt", others, nowF}
	is := func(want []string) {
		t.Helper()
		want = slices.Sorted(slices.Values(want))
		if got := namesIn(t, container); !slices.Equal(got, want) {
			t.Fatalf("has\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		at := func(p string) string { // of what is there
			if slices.Contains(want, p) {
				return p
			}
			return ""
		}
		p := dottedPlan()
		for i, names := range [][]string{{was1, now1}, {was2, now2}} {
			if got, want := p.Jobs[i].UploadedAs(peek()), at(names[0])+at(names[1]); got != want {
				t.Errorf("it would be merged again: found as %q, not as %q", got, want)
			}
		}
	}

	if files, dotted, err := Merged(peek(), "Me"); files != 3 || dotted != 2 || err != nil {
		t.Errorf("%d merged, %d with dots, %v", files, dotted, err)
	}
	r := find()
	if r.Files != 3 || len(r.List) != 5 || len(r.Taken) != 0 || !r.List[1].Folder {
		t.Fatalf("%d files: %q", r.Files, r.what())
	}
	edit(r.Edit())
	is(right)
	if r := find(); len(r.List)+len(r.Taken) != 0 {
		t.Errorf("then it finds %q", r.what())
	}
	edit(archive.Edit{Undo: true})
	is(old)
	edit(find().Edit())
	if err := archive.Join(t.Context(), container, archive.JoinOptions{Password: "pw", DriveChunkSize: to.DriveChunkSize}); err != nil {
		t.Fatal(err)
	}
	is(right)
}

// All or nothing: where one can't be read, it is said which.
func TestRightNamesThatCantBeTold(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Show/Show.S01E01.1080p.x265-Me.mkv"), string(mkvtest.Video(10, "jpn A_FLAC")))
	write(t, filepath.Join(dir, "Show/Show.S01E02.1080p.x265-Me.mkv"), "no video at all")
	write(t, filepath.Join(dir, "Show/Show.S01E01.1080p.x265-Else.mkv"), string(mkvtest.Video(10, "jpn A_FLAC", "eng S_TEXT/ASS 5000000", "por A_AAC"))) // its dub is too far
	container, _ := inTheBackup(t, filepath.Join(dir, "Show"))
	idx, err := archive.Peek(t.Context(), container, archive.PeekOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	for tag, want := range map[string]string{"Me": "read Show.S01E02.1080p.x265-Me.mkv: ", "": "merged files are known by your tag", "You": "nothing in Show.tar.enc has your tag: [You]", "Else": "read Show.S01E01.1080p.x265-Else.mkv: it doesn't say which tracks it has"} {
		r, err := FindRightNames(t.Context(), idx, tag, archive.RemoteInspectOptions{Password: "pw"})
		if r != nil || err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("with the tag %q: %v, %v", tag, r, err)
		}
	}
}
