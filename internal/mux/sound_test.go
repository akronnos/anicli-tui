package mux

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// made is audio for a test: "FLAC 2", "+AAC 6" for a track of another file, and
// "+AAC → Opus 2" for one that is encoded again.
func made(tracks ...string) []foundTrack {
	var out []foundTrack
	for _, t := range tracks {
		t, added := strings.CutPrefix(t, "+")
		at := strings.LastIndex(t, " ")
		f := foundTrack{kind: transfer.MuxAudio}
		f.codec, f.channel = t[:at], int(t[at+1]-'0')
		_, f.made, _ = strings.Cut(f.codec, " → ")
		if added {
			f.from = &file{}
		}
		out = append(out, f)
	}
	return out
}

func TestNameSaysTheAudio(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		has        []string
	}{
		// What the user's own releases say. One of two tracks was left out.
		{"[UDF] 91 Days - 10v2 (BDRip 1080p x264 FLACx2) [dual-audio] [A0865391]", "[UDF] 91 Days - 10v2 (BDRip 1080p x264 FLAC) [dual-audio] [A0865391]", []string{"FLAC 2"}},
		{"(BDRip 1080p x264 FLACx2)", "(BDRip 1080p x264 FLACx2)", []string{"FLAC 2", "FLAC 2"}},
		{"(BDRip 1080p x264 FLACx2)", "(BDRip 1080p x264 FLACx3)", []string{"FLAC 2", "FLAC 2", "+FLAC 2"}},
		{"(BDRip 1080p x264 FLACx2)", "(BDRip 1080p x264 FLAC AAC)", []string{"FLAC 2", "+AAC 2"}},
		{"Vinland Saga - 15 [BD 1080p x265 OPUS-AAC] [DUAL]", "Vinland Saga - 15 [BD 1080p x265 OPUS] [DUAL]", []string{"Opus 2"}},
		{"Vinland Saga - 15 [BD 1080p x265 OPUS-AAC] [DUAL]", "Vinland Saga - 15 [BD 1080p x265 AAC] [DUAL]", []string{"AAC 2"}},
		{"Vinland Saga - 15 [BD 1080p x265 OPUS-AAC] [DUAL]", "Vinland Saga - 15 [BD 1080p x265 OPUS-FLAC] [DUAL]", []string{"Opus 2", "+FLAC 2"}},
		{"(WEB 1080p x265 10-bit AAC Opus)", "(WEB 1080p x265 10-bit AAC)", []string{"AAC 2"}},
		{"(BD Remux 1080p AVC FLAC AAC) [Dual Audio]", "(BD Remux 1080p AVC FLAC AAC) [Dual Audio]", []string{"AAC 2", "FLAC 2"}},
		{"(WEB 1080p HEVC E-AC-3 AAC)", "(WEB 1080p HEVC E-AC-3)", []string{"EAC3 6"}},
		{"(WEB 1080p HEVC E-AC-3 AAC)", "(WEB 1080p HEVC AAC)", []string{"AAC 2"}},
		{"Gleipnir - 08 [BD 1080p x265 AAC-TrueHD] [DUAL]", "Gleipnir - 08 [BD 1080p x265 TrueHD] [DUAL]", []string{"TrueHD 2"}},
		{"(BDRip 1920x1080 HEVC FLAC DTS)", "(BDRip 1920x1080 HEVC DTS)", []string{"DTS-HD MA 6"}},
		{"[BD 2160p HDR x265 DTS-HDMA]", "[BD 2160p HDR x265 DTS-HDMA]", []string{"DTS 6"}},
		{"[BD 2160p HDR x265 DTS-HDMA]", "[BD 2160p HDR x265 Opus]", []string{"Opus 6"}},
		// From another source, with the channels where the release told them.
		{"Show - S01E01 (1080p BluRay FLAC2.0 x265)", "Show - S01E01 (1080p BluRay FLAC2.0 Opus2.0 x265)", []string{"FLAC 2", "+AAC → Opus 2"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay Opus2.0 FLAC5.1 x265)", []string{"Opus 2", "+TrueHD → FLAC 6"}},
		{"Show - S01E01 (1080p BluRay FLAC2.0 x265)", "Show - S01E01 (1080p BluRay FLAC2.0 Opus5.1 x265)", []string{"FLAC 2", "+DTS → Opus 6"}},
		{"Show - S01E01 (1080p BluRay FLAC2.0 x265)", "Show - S01E01 (1080p BluRay Opus5.1 x265)", []string{"Opus 6", "Opus 2"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay AAC2.0 x265)", []string{"+AAC 2"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay Opus2.0 AAC5.1 x265)", []string{"Opus 2", "+AAC 6"}},
		{"Show - S01E01 (1080p BluRay Opus5.1 x265)", "Show - S01E01 (1080p BluRay Opus2.0 x265)", []string{"+Opus 2"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay DDP5.1 x265)", []string{"+EAC3 6"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay DD2.0 x265)", []string{"+AC3 2"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay DTS-HD MA 5.1 x265)", []string{"+DTS-HD MA 6"}},
		{"Show - S01E01 (1080p BluRay Opus2.0 x265)", "Show - S01E01 (1080p BluRay MP3 2.0 x265)", []string{"+MP3 2"}},
		{"When They Cry S03 (BD 1080p AVC Opus 2.0)", "When They Cry S03 (BD 1080p AVC AAC 2.0)", []string{"+AAC 2"}},
		{"When They Cry S03 (BD 1080p AVC Opus 2.0)", "When They Cry S03 (BD 1080p AVC EAC3 5.1)", []string{"+EAC3 6"}},
		{"Elfen Lied - 10.5 [BD 1080p x265 AAC 5.1][Matt]", "Elfen Lied - 10.5 [BD 1080p x265 AAC 2.0][Matt]", []string{"AAC 2"}},
		{"Show (1080p DDP5.1 Atmos H.264)", "Show (1080p DDP5.1 Atmos H.264)", []string{"EAC3 6"}},
		{"Show (1080p DDP5.1 Atmos H.264)", "Show (1080p AAC2.0 H.264)", []string{"+AAC 2"}},
		{"Show (1080p TrueHD Atmos 7.1 x265)", "Show (1080p Opus 7.1 x265)", []string{"Opus 8"}},
		// A name with dots, or lines, that stayed as it was.
		{"Show.2019.1080p.BluRay.FLAC.2.0.x264-G", "Show.2019.1080p.BluRay.FLAC.2.0.DTS-HD.MA.5.1.x264-G", []string{"FLAC 2", "+DTS-HD MA 6"}},
		{"Show.1080p.BluRay.DD+5.1.x265-G", "Show.1080p.BluRay.FLAC2.0.x265-G", []string{"FLAC 2"}},
		{"Show.1080p.AVC.FLAC.2.0-NAN0", "Show.1080p.AVC.PCM.2.0-NAN0", []string{"PCM 2"}},
		{"[S]_Show_[BDRip_1080p_HEVC_FLAC]_[Dual-Audio]", "[S]_Show_[BDRip_1080p_HEVC_FLAC_AAC]_[Dual-Audio]", []string{"FLAC 2", "+AAC 2"}},
		{"[A]_Show_[1920x1080][hi10p-FLAC][Dua]", "[A]_Show_[1920x1080][hi10p-AAC][Dua]", []string{"AAC 2"}},
		{"Show - 13 [BDRip][AV1][Opus][B34F14DF]", "Show - 13 [BDRip][AV1][FLAC][B34F14DF]", []string{"FLAC 2"}},
		{"Show - 13 [BDRip][FLAC][AAC]", "Show - 13 [BDRip][AAC]", []string{"AAC 2"}},
		{"Show - 13 [BDRip][FLAC][AAC]", "Show - 13 [BDRip][Opus]", []string{"Opus 2"}},
		{"Show S01E05 1080p WEB-DL AAC2.0 H 264", "Show S01E05 1080p WEB-DL Opus2.0 H 264", []string{"+Opus 2"}},
		// What the release has besides what it says stays unsaid, unless it is all.
		{"[BD 1080p FLAC]", "[BD 1080p FLAC]", []string{"FLAC 2", "AC3 2"}},
		{"[BD 1080p FLAC]", "[BD 1080p FLAC Opus]", []string{"FLAC 2", "AC3 2", "+Opus 2"}},
		{"[BD 1080p FLAC]", "[BD 1080p FLAC AC3]", []string{"FLAC 2", "AC3 2", "+AC3 2"}},
		{"[BD 1080p FLAC]", "[BD 1080p AC3]", []string{"AC3 2"}},
		{"(1080p FLAC5.1 FLAC2.0)", "(1080p FLAC5.1 FLAC2.0)", []string{"FLAC 6", "FLAC 2"}},
		{"(1080p FLAC5.1 FLAC2.0)", "(1080p FLAC2.0)", []string{"FLAC 2"}},
		// Nothing to go by.
		{"[BD 1080p FLAC]", "[BD 1080p FLAC]", nil},
		{"[BD 1080p FLAC]", "[BD 1080p FLAC]", []string{"WMAV2 2"}},
		{"(1080p Opus2.0)", "(1080p AAC)", []string{"+AAC 0"}},
		{"(1080p Opus5.1)", "(1080p Opus5.1)", []string{"Opus 0"}},
		{"(1080p Opus5.1)", "(1080p Opus5.1)", []string{"Opus 2", "Opus 0"}},
		{"Show - 01 [BD 1080p]", "Show - 01 [BD 1080p]", []string{"+AAC 2"}},
		// These are no audio.
		{"[OPUS] Opus.COLORs - 05 (Magnum Opus) [DD13D1C0]", "[OPUS] Opus.COLORs - 05 (Magnum Opus) [DD13D1C0]", []string{"+AAC 2"}},
		{"Opus.COLORs.S01E01.1080p.Opus2.0.x265-G", "Opus.COLORs.S01E01.1080p.AAC2.0.x265-G", []string{"+AAC 2"}},
		{"Magnum Opus - 01 [AAC33825]", "Magnum Opus - 01 [AAC33825]", []string{"+FLAC 2"}},
		{"Show (Opus 2019) - 01 (1080p FLAC x264)", "Show (Opus 2019) - 01 (1080p AAC x264)", []string{"+AAC 2"}},
	} {
		has := soundsOf(made(tc.has...), nil)
		got := sounding(tc.name, has)
		if got != tc.want {
			t.Errorf("%s with %q:\n%s\nwant\n%s", tc.name, tc.has, got, tc.want)
		}
		if again := sounding(got, has); again != got {
			t.Errorf("%s: then %s", got, again)
		}
		if a, b := soundless(tc.name), soundless(got); a != b {
			t.Errorf("%q and %q are told apart: %q, %q", tc.name, got, a, b)
		}
	}
}

// Whatever a file has, its name says it in a way that is read back as that, and
// that doesn't change what else the name says.
func TestNamesOfAnyAudio(t *testing.T) {
	codecs := []string{"FLAC", "Opus", "AAC", "EAC3", "AC3", "DTS-HD MA", "DTS", "TrueHD", "PCM", "MP3", "Vorbis"}
	names := []string{
		"[G] Show - S01E02 (1080p BluRay Opus2.0 x265).mkv", "[G] Show - 02 [BD 1080p x265 OPUS-AAC] [DUAL][7D29ED48].mkv",
		"[G] Show - 02 (BDRip 1080p x264 FLACx2) [ABCDEF12].mkv", "[G]_Show_-_02_[BDRip_1080p_HEVC_FLAC]_[Dual-Audio].mkv",
		"Show (2019).S01E02.1080p.BluRay.DD+5.1.x265-G.mkv", "[G] Show - 02 [BDRip][1080p][FLAC][AAC].mkv", "Show S01E02 1080p WEB-DL AAC 2.0 H 264-G.mkv",
		"Show (2019).S01E02.1080p.AVC.FLAC.2.0-G.mkv",
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 1500 {
		name := names[r.IntN(len(names))]
		var tracks []string
		for range 1 + r.IntN(4) {
			tracks = append(tracks, "+"+codecs[r.IntN(len(codecs))]+" "+string("1268"[r.IntN(4)]))
		}
		has := soundsOf(made(tracks...), nil)
		got := sounding(name, has)
		var says []sound
		for _, told := range toldSounds(got) {
			says = append(says, told.sound)
			at := slices.IndexFunc(has, told.sound.like)
			if at < 0 || told.layout != "" && !has[at].has(told.layout) || told.tracks > 0 && told.tracks != has[at].tracks {
				t.Fatalf("%s with %q: %s says %q", name, tracks, got, got[told.at:told.end])
			}
		}
		for _, s := range has {
			if !slices.ContainsFunc(says, s.like) {
				t.Fatalf("%s with %q: %s lacks %s", name, tracks, got, s.codec)
			}
		}
		if again := sounding(got, has); again != got {
			t.Fatalf("%s with %q: %s, then %s", name, tracks, got, again)
		}
		if a, b := soundless(name), soundless(got); a != b {
			t.Fatalf("%s and %s are told apart: %q, %q", name, got, a, b)
		}
		if a, b := parseEpisode(name), parseEpisode(got); a != b {
			t.Fatalf("%s: %v became %v in %s", name, a, b, got)
		}
		if a, b := ReleaseGroup(strings.TrimSuffix(name, ".mkv")), ReleaseGroup(strings.TrimSuffix(got, ".mkv")); a != b {
			t.Fatalf("%s: %q became %q in %s", name, a, b, got)
		}
	}
}

// soundPlan merges the episodes at rels, each with its audio.
func soundPlan(tag string, rels []string, audio [][]string) *Plan {
	p := &Plan{opts: Options{Tag: tag}}
	for i, rel := range rels {
		f := &file{rel: rel}
		f.key = parseEpisode(rel)
		j := &Job{pair: pair{video: f}, tracks: made(audio[i]...)}
		for n := range j.tracks {
			if j.tracks[n].lang = "jpn"; j.tracks[n].from == nil {
				j.tracks[n].from = f
			}
		}
		p.Jobs = append(p.Jobs, j)
	}
	p.rename()
	return p
}

// A folder says the audio of all that is in it.
func TestFolderSaysTheAudio(t *testing.T) {
	const in = "Show/[G] Show S01 (BD 1080p FLACx2 5.1)/"
	const at = "Show/[G] Show S01 (BD 1080p FLACx2)/"
	for name, tc := range map[string]struct {
		dir         string
		first, last []string
		want        []string
	}{
		"both are left with one": {at, []string{"FLAC 2"}, []string{"FLAC 2"}, []string{"FLAC", "FLAC", "FLAC"}},
		"one has both":           {at, []string{"FLAC 2", "FLAC 2"}, []string{"FLAC 2"}, []string{"FLACx2", "FLACx2", "FLAC"}},
		"a dub is added to one":  {at, []string{"FLAC 2", "+AAC 2"}, []string{"FLAC 2"}, []string{"FLAC AAC", "FLAC AAC", "FLAC"}},
		"another for each":       {at, []string{"+Opus 2"}, []string{"+AAC 2"}, []string{"Opus AAC", "Opus", "AAC"}},
	} {
		p := soundPlan("Me", []string{tc.dir + "[G] Show - 01 (BD 1080p FLACx2).mkv", tc.dir + "[G] Show - 02 (BD 1080p FLACx2).mkv"}, [][]string{tc.first, tc.last})
		for i, j := range p.Jobs {
			want := "Show/[Me] Show S01 (BD 1080p " + tc.want[0] + ")/[Me] Show - 0" + string(rune('1'+i)) + " (BD 1080p " + tc.want[1+i] + ").mkv"
			if j.Rel != want {
				t.Errorf("%s:\n%s\nwant\n%s", name, j.Rel, want)
			}
		}
	}
	// Two that only their audio tells apart are still two.
	p := soundPlan("Me", []string{in + "[G] Show - 01 [FLAC].mkv", in + "[G] Show - 01 [AAC].mkv"}, [][]string{{"+Opus 2"}, {"+Opus 2"}})
	if a, b := p.Jobs[0].Rel, p.Jobs[1].Rel; !strings.HasSuffix(a, " - 01 [Opus].mkv") || !strings.HasSuffix(b, " - 01 [Opus] (2).mkv") {
		t.Errorf("%q, %q", a, b)
	}
}

// Episodes that were merged before names told the audio are found, and the rest of the
// season goes to them.
func TestMergeGoesOnUnderTheAudioAsItWas(t *testing.T) {
	const (
		was = "Show/[Me] Show S01 (BD 1080p FLACx2)/[Me] Show - 0N (BD 1080p FLACx2) [CRC32].mkv"
		now = "Show/[Me] Show S01 (BD 1080p FLAC)/[Me] Show - 0N (BD 1080p FLAC) [CRC32].mkv"
	)
	nth := func(rel string, n int) string {
		return strings.Replace(rel, "0N", "0"+string(rune('0'+n)), 1)
	}
	noted := strings.NewReplacer("FLACx2)/", "FLACx2) [Deband]/", "FLAC)/", "FLAC) [Deband]/").Replace
	for name, tc := range map[string]struct{ there, want string }{
		"nothing is there": {"", now}, "the first": {was, was}, "the first, named as now": {now, now},
		"noted, nothing is there": {"", noted(now)}, "noted, the first": {noted(was), noted(was)}, "noted, the first without the note": {was, was},
	} {
		var rels []string
		for n := 1; n <= 3; n++ {
			rels = append(rels, strings.Replace(nth("Show/[G] Show S01 (BD 1080p FLACx2)/[G] Show - 0N (BD 1080p FLACx2) [CRC32].mkv", n), "CRC32", "ABCDEF12", 1))
		}
		p := soundPlan("Me", rels, [][]string{{"FLAC 2"}, {"FLAC 2"}, {"FLAC 2"}})
		if strings.HasPrefix(name, "noted") {
			for _, j := range p.Jobs {
				j.pair.video.rel, j.pair.video.bare = noted(j.pair.video.rel), j.pair.video.rel
			}
			p.rename()
		}
		called := p.Jobs[0].names()
		sealed := strings.Replace(nth(tc.there, 1), crcMark, "[12345678]", 1)
		idx := &archive.ArchiveIndex{Entries: []crypto.TarEntryMeta{{Path: sealed, Size: 5}}}
		for range 2 { // the upload looks again
			if got := p.Jobs[0].UploadedAs(idx); got != sealed {
				t.Errorf("%s: found %q, want %q", name, got, sealed)
			}
			if got := p.Jobs[1].UploadedAs(idx); got != "" {
				t.Errorf("%s: the second was found as %q", name, got)
			}
			p.settle(func(rel string) bool {
				return slices.ContainsFunc(idx.Entries, func(e crypto.TarEntryMeta) bool { return isResult(e.Path, rel) })
			})
			for i, j := range p.Jobs {
				if want := nth(tc.want, i+1); j.Rel != want {
					t.Errorf("%s: goes to\n%s\nwant\n%s", name, j.Rel, want)
				}
			}
			for _, rel := range called {
				if names := p.Jobs[0].names(); !slices.Contains(names, rel) {
					t.Errorf("%s: it wouldn't be found as %s any more, only as %q", name, rel, names)
				}
			}
		}
	}
}

// A container that is called after the folder of the release, as it was, is found.
func TestContainerOfTheAudioAsItWas(t *testing.T) {
	p := soundPlan("Me", []string{"Show S01 (BD 1080p FLACx2) [G]/[G] 01.mkv", "Show S01 (BD 1080p FLACx2) [G]/[G] 02.mkv"}, [][]string{{"FLAC 2"}, {"FLAC 2"}})
	got := transfer.ContainerCandidates(transfer.StreamOptions{RemoteDir: "bk:A"}, p.layout())
	if got[0] != "bk:A/Letra S/Show.tar.enc" || !slices.Contains(got, "bk:A/Letra S/Show_S01_(BD_1080p_FLACx2)_[Me].tar.enc") {
		t.Errorf("looked for as %q", got)
	}
	if !p.ContainerPending() {
		t.Error("nothing says that its name waits for the check")
	}
}

// A merged file may be there under each of the names that it had since names with dots
// became like the others, and before.
func TestNamesOfAReleaseWithDotsAndANote(t *testing.T) {
	const folder, file = "Show/Show.S01.1080p.BluRay.FLAC2.0.x264-G", "/Show.S01E01.1080p.BluRay.FLAC2.0.x264-G.mkv"
	p := soundPlan("Me", []string{folder + " [Deband]" + file}, [][]string{{"+AAC 2"}})
	p.Jobs[0].pair.video.bare = folder + file
	p.rename()
	got := p.Jobs[0].names()
	want := []string{
		"Show/[Me] Show S01 (1080p BluRay AAC2.0 x264) [Deband]/[Me] Show - S01E01 (1080p BluRay AAC2.0 x264).mkv",
		"Show/[Me] Show S01 (1080p BluRay AAC2.0 x264)/[Me] Show - S01E01 (1080p BluRay AAC2.0 x264).mkv",
		"Show/[Me] Show S01 (1080p BluRay FLAC2.0 x264) [Deband]/[Me] Show - S01E01 (1080p BluRay FLAC2.0 x264).mkv",
		"Show/[Me] Show S01 (1080p BluRay FLAC2.0 x264)/[Me] Show - S01E01 (1080p BluRay FLAC2.0 x264).mkv",
		"Show/Show.S01.1080p.BluRay.FLAC2.0.x264-Me [Deband]/Show.S01E01.1080p.BluRay.FLAC2.0.x264-Me.mkv",
		"Show/Show.S01.1080p.BluRay.FLAC2.0.x264-Me/Show.S01E01.1080p.BluRay.FLAC2.0.x264-Me.mkv",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
