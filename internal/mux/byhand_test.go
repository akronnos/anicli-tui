package mux

import (
	"slices"
	"strings"
	"testing"
)

// planOf is a plan of these files, matched but not read.
func planOf(videos []string, audio, subs role) *Plan {
	p := &Plan{videos: testFiles(videos...), audio: audio, subs: subs}
	p.SetMatches(nil)
	return p
}

// pairsOf renders what a plan matches: "video > file + file", and "- file".
func pairsOf(p *Plan) []string {
	var out []string
	for _, j := range p.Jobs {
		var with []string
		for _, f := range j.files()[1:] {
			with = append(with, f.name())
		}
		out = append(out, j.pair.video.name()+" > "+strings.Join(with, " + "))
	}
	for _, u := range p.Unpaired {
		out = append(out, "- "+u.Name[strings.LastIndex(u.Name, "/")+1:])
	}
	return out
}

func wantPairs(t *testing.T, p *Plan, want ...string) {
	t.Helper()
	if got := pairsOf(p); !slices.Equal(got, want) {
		t.Errorf("matched\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// id is that of the only file whose path ends so.
func id(t *testing.T, files []*file, end string) string {
	t.Helper()
	i := slices.IndexFunc(files, func(f *file) bool { return strings.HasSuffix(f.item.Path, end) })
	if i < 0 {
		t.Fatalf("no file ends in %q", end)
	}
	return files[i].id()
}

func give(t *testing.T, p *Plan, video, name string) Match {
	t.Helper()
	return Match{id(t, p.videos, video), id(t, p.sourceFiles(), name)}
}

// The folder of an anime may have each episode in several releases, and numbers
// that say nothing: 91 Days has "91 Daze", shorts that begin again with 1.
func ninetyOne() *Plan {
	both := testRole("audio", []string{
		"91 Days/91 Days/[Erai]/[Erai] 91 Days - 01 [1080p].mkv", "91 Days/91 Days/[Erai]/[Erai] 91 Days - 02 [1080p].mkv", "91 Days/91 Days/[Erai]/[Erai] 91 Days - 07.5 [1080p].mkv",
		"91 Days/91 Days/[VF] [BD]/[VF] 91Days 01 [4861D05E].mkv", "91 Days/91 Days/[VF] [BD]/[VF] 91Days 02  [47AC04B3].mkv",
		"91 Days/91 Days - Especial/[A] 91 Days - 13 Especial [BDRip].mkv", "91 Days/91 Days - Especial/[Erai] 91 Days - 13 Sp [1080p].mkv",
		"91 Days/91 Daze Special/[M] 91 Daze Ep 1 [1080p].mkv", "91 Days/91 Daze Special/[M] 91 Daze Ep 2 [1080p].mkv",
	})
	subs := both
	subs.name = "subtitle"
	return planOf([]string{"R/[R] 91 Days - E01 [x265].mkv", "R/[R] 91 Days - E02 [x265].mkv", "R/[R] 91 Days - E13 - Special [x265].mkv", "R/Extra/[R] 91 Days NCOP [x265].mkv"}, both, subs)
}

func TestMatchByHand(t *testing.T) {
	p := ninetyOne()
	if len(p.Jobs) != 0 {
		t.Fatalf("matched %q", pairsOf(p))
	}
	if r := p.Unpaired[0]; !r.Video || r.ID != p.videos[0].id() || !strings.Contains(r.Reason, "2 files of audio for the same episode") {
		t.Fatalf("%+v", r) // 91 Daze isn't one of them
	}

	// The first of one release, and with it the rest of that folder.
	one := give(t, p, "E01 [x265].mkv", "[VF] 91Days 01 [4861D05E].mkv")
	rest := p.Alike(one)
	if len(rest) != 1 || rest[0] != give(t, p, "E02 [x265].mkv", "02  [47AC04B3].mkv") {
		t.Fatalf("the others: %q", rest)
	}
	p.Match(one)
	if j := p.Jobs[0]; len(p.Jobs) != 1 || len(j.pair.audio) != 1 || len(j.pair.subs) != 1 || j.Checked() || j.Err != nil || j.Rel != "" && !strings.HasSuffix(j.Rel, ".mkv") || !p.ByHand(one.Video) || !p.ByHand(one.File) || p.ByHand(rest[0].File) {
		t.Fatalf("%+v", p.Jobs)
	}
	p.Match(rest...)
	p.Match(give(t, p, "Special [x265].mkv", "13 Sp [1080p].mkv"))
	want := []string{
		"[R] 91 Days - E01 [x265].mkv > [VF] 91Days 01 [4861D05E].mkv", "[R] 91 Days - E02 [x265].mkv > [VF] 91Days 02  [47AC04B3].mkv",
		"[R] 91 Days - E13 - Special [x265].mkv > [Erai] 91 Days - 13 Sp [1080p].mkv", "- [R] 91 Days NCOP [x265].mkv",
		"- [Erai] 91 Days - 01 [1080p].mkv", "- [Erai] 91 Days - 02 [1080p].mkv", "- [Erai] 91 Days - 07.5 [1080p].mkv", "- [A] 91 Days - 13 Especial [BDRip].mkv", "- [M] 91 Daze Ep 1 [1080p].mkv", "- [M] 91 Daze Ep 2 [1080p].mkv",
	}
	wantPairs(t, p, want...)
	if len(p.Alike(one)) != 0 {
		t.Error("what is matched already is offered again")
	}

	// Another plan of the same files takes them, without those that it lacks.
	q := ninetyOne()
	q.SetMatches(append(p.Matches(), Match{q.videos[3].id(), "gone"}, Match{"gone", q.sourceFiles()[0].id()}))
	wantPairs(t, q, want...)
	if len(q.Matches()) != 3 {
		t.Errorf("%d matches", len(q.Matches()))
	}

	// Another file takes the place of the one before, and a file goes to one video.
	job := p.Jobs[1]
	p.Match(give(t, p, "E01 [x265].mkv", "[Erai] 91 Days - 01 [1080p].mkv"))
	if got := pairsOf(p)[0]; !strings.HasSuffix(got, "> [Erai] 91 Days - 01 [1080p].mkv") || p.Jobs[1] != job {
		t.Errorf("%q, and what didn't change is another job: %v", got, p.Jobs[1] != job)
	}
	p.Match(give(t, p, "NCOP [x265].mkv", "[Erai] 91 Days - 01 [1080p].mkv"))
	if got := pairsOf(p); len(p.Jobs) != 4 || got[3] != "[R] 91 Days NCOP [x265].mkv > [Erai] 91 Days - 01 [1080p].mkv" || !strings.HasSuffix(got[0], "> [VF] 91Days 01 [4861D05E].mkv") { // the only one left for it
		t.Errorf("%q", got)
	}
	for _, j := range slices.Clone(p.Jobs) {
		p.Unmatch(j.ID())
	}
	if len(p.Jobs)+len(p.Matches()) != 0 {
		t.Errorf("%q still matched", pairsOf(p))
	}
}

// What was given by hand isn't matched by its name with another.
func TestMatchByHandTakesFromTheNames(t *testing.T) {
	p := planOf([]string{"V/A - 01.mkv", "V/A - 02.mkv", "V/A - 03.mkv", "V/A - 7.5.mkv"}, testRole("audio", []string{"D/B 01.mkv", "D/B 02.mkv", "D/B 03.mkv", "D/B 04.mkv", "D/B Recap.mkv"}), role{name: "subtitle"})
	wantPairs(t, p, "A - 01.mkv > B 01.mkv", "A - 02.mkv > B 02.mkv", "A - 03.mkv > B 03.mkv", "- A - 7.5.mkv", "- B 04.mkv", "- B Recap.mkv")
	third := p.Jobs[2]
	m := give(t, p, "A - 01.mkv", "B 02.mkv")
	p.Match(m)
	wantPairs(t, p, "A - 01.mkv > B 02.mkv", "A - 03.mkv > B 03.mkv", "- A - 02.mkv", "- A - 7.5.mkv", "- B 01.mkv", "- B 04.mkv", "- B Recap.mkv")
	if p.Jobs[1] != third {
		t.Error("an episode that is as before has to be read again")
	}
	p.Match(p.Alike(m)...) // one episode later, all of them
	p.Match(give(t, p, "7.5.mkv", "Recap.mkv"))
	wantPairs(t, p, "A - 01.mkv > B 02.mkv", "A - 02.mkv > B 03.mkv", "A - 03.mkv > B 04.mkv", "A - 7.5.mkv > B Recap.mkv", "- B 01.mkv")
	p.Unmatch(id(t, p.sourceFiles(), "B 04.mkv"))
	wantPairs(t, p, "A - 01.mkv > B 02.mkv", "A - 02.mkv > B 03.mkv", "A - 7.5.mkv > B Recap.mkv", "- A - 03.mkv", "- B 01.mkv", "- B 04.mkv")
	// What was matched by hand stays, but for what is done again.
	p.Match(give(t, p, "A - 02.mkv", "Recap.mkv"))
	if got := p.Alike(give(t, p, "A - 03.mkv", "B 04.mkv")); len(got) != 0 {
		t.Errorf("%q would change what was matched by hand", got)
	}
	p.Match(give(t, p, "A - 03.mkv", "B 04.mkv"))
	if got := p.Alike(give(t, p, "A - 01.mkv", "B 01.mkv")); len(got) != 2 {
		t.Errorf("done again: %q", got)
	}
	if got := p.Alike(give(t, p, "7.5.mkv", "Recap.mkv")); len(got) != 0 {
		t.Errorf("%q follow from an episode without a number", got)
	}
}

// Shorts in the same folder don't follow from an episode, and a special that was
// given to another video isn't matched by its title.
func TestMatchByHandNextToOthers(t *testing.T) {
	p := planOf([]string{"V/Show - 01.mkv", "V/Show - 02.mkv", "V/Mini - 02.mkv"}, testRole("audio", []string{"D/Dub - 11.mkv", "D/Dub - 12.mkv", "D/Short - 12.mkv"}), role{name: "subtitle"})
	if got := p.Alike(give(t, p, "Show - 01.mkv", "Dub - 11.mkv")); !slices.Equal(got, []Match{give(t, p, "Show - 02.mkv", "Dub - 12.mkv")}) {
		t.Errorf("%q", got)
	}
	p = planOf([]string{"V/Show - Sunny Day.mkv", "V/Show - 02.mkv"}, testRole("audio", []string{"D/Dub - Sunny Day.mkv", "D/Dub - 04.mkv"}), role{name: "subtitle"})
	wantPairs(t, p, "Show - Sunny Day.mkv > Dub - Sunny Day.mkv", "- Show - 02.mkv", "- Dub - 04.mkv")
	p.Match(give(t, p, "Show - 02.mkv", "Sunny Day.mkv"))
	wantPairs(t, p, "Show - 02.mkv > Dub - Sunny Day.mkv", "- Show - Sunny Day.mkv", "- Dub - 04.mkv")
}

// Audio and subtitles of different sources are given each on its own, and an
// episode does without the one that isn't there.
func TestMatchByHandOneRole(t *testing.T) {
	audio := testRole("audio", []string{"D/Dub x.mkv", "D/Dub y.mkv", "|", "E/En 01.mkv"})
	subs := testRole("subtitle", []string{"S/a.por.ass", "S/a.eng.ass", "S/b.por.ass"})
	p := planOf([]string{"V/A - 01.mkv", "V/Night.mkv"}, audio, subs)
	p.Match(give(t, p, "Night.mkv", "x.mkv"))
	j := p.Jobs[slices.IndexFunc(p.Jobs, func(j *Job) bool { return j.pair.video.name() == "Night.mkv" })]
	if len(j.pair.audio) != 1 || j.pair.audio[0].src != 1 || len(j.pair.subs) != 0 || len(j.notes) != 1 || !strings.Contains(j.notes[0], "no source of subtitle") {
		t.Fatalf("%+v %q", j.pair, j.notes)
	}
	p.Match(give(t, p, "Night.mkv", "a.por.ass"), give(t, p, "Night.mkv", "a.eng.ass"), give(t, p, "Night.mkv", "En 01.mkv"))
	if got := pairsOf(p); !slices.Contains(got, "Night.mkv > Dub x.mkv + En 01.mkv + a.por.ass + a.eng.ass") {
		t.Fatalf("%q", got) // one of each source, and one subtitle of each language
	}
	p.Match(give(t, p, "Night.mkv", "b.por.ass"), give(t, p, "Night.mkv", "y.mkv"))
	if got := pairsOf(p); !slices.Contains(got, "Night.mkv > Dub y.mkv + En 01.mkv + a.eng.ass + b.por.ass") {
		t.Fatalf("%q", got)
	}
}

func TestCandidates(t *testing.T) {
	p := ninetyOne()
	find := func(id string) (c []Candidate, likely string) {
		c, at := p.Candidates(id)
		if len(c) == 0 {
			t.Fatalf("nothing for %q", id)
		}
		return c, c[at].Name[strings.LastIndex(c[at].Name, "/")+1:]
	}
	c, likely := find(id(t, p.videos, "E13 - Special [x265].mkv"))
	if len(c) != 9 || likely != "[A] 91 Days - 13 Especial [BDRip].mkv" || c[0].Folder != "[Erai]" || c[3].Folder != "[VF] [BD]" || c[0].Kinds != [2]bool{true, true} || c[0].Episode != "E01" || c[8].On || c[8].With != "" {
		t.Errorf("%q, %+v", likely, c)
	}
	first := give(t, p, "E01 [x265].mkv", "[Erai] 91 Days - 01 [1080p].mkv")
	p.Match(first)
	if c, likely = find(first.Video); !c[0].On || likely != "[Erai] 91 Days - 01 [1080p].mkv" || c[0].Match != first {
		t.Errorf("%q, %+v", likely, c[0])
	}
	if c, likely = find(id(t, p.videos, "E02 [x265].mkv")); c[0].On || c[0].With != "E01" || likely != "[Erai] 91 Days - 02 [1080p].mkv" {
		t.Errorf("%q, %+v", likely, c[0])
	}
	if _, likely = find(id(t, p.videos, "NCOP [x265].mkv")); likely != "[Erai] 91 Days - 02 [1080p].mkv" { // one that is free
		t.Errorf("%q", likely)
	}
	// A file is given to one of the videos.
	recap := id(t, p.sourceFiles(), "07.5 [1080p].mkv")
	if c, likely = find(recap); len(c) != 4 || c[0].Match != (Match{p.videos[0].id(), recap}) || c[0].With != "E01" || c[0].Kinds != [2]bool{} || c[3].Folder != "Extra" || likely != "[R] 91 Days - E02 [x265].mkv" {
		t.Errorf("%q, %+v", likely, c)
	}
	// Rather what is of the same kind, and of the same anime.
	p = planOf([]string{"V/Show OVA 1.mkv", "V/Show NCED.mkv", "V/Show - 02.mkv"}, testRole("audio", []string{"D/Mini - 01.mkv", "D/Mini - 02.mkv", "D/Show - 01.mkv", "D/Show - 02v1.mkv", "D/Show - 02v2.mkv", "D/Show OVA 4.mkv", "D/Show ED.mkv"}), role{name: "subtitle"})
	if _, likely = find(p.videos[0].id()); likely != "Show OVA 4.mkv" {
		t.Errorf("for the OVA: %q", likely)
	}
	p = planOf([]string{"V/Show - 02.mkv", "V/Show - 09.mkv"}, testRole("audio", []string{"D/Mini - 04.mkv", "D/Show - 04.mkv"}), role{name: "subtitle"})
	if _, likely = find(p.videos[0].id()); likely != "Show - 04.mkv" {
		t.Errorf("for the episode: %q", likely)
	}
	if c, _ := p.Candidates("gone"); c != nil {
		t.Errorf("%+v", c)
	}
	// Folders of one name have the one above, too.
	p = planOf([]string{"V/A 01.mkv"}, testRole("audio", []string{"X/S1/[BD]/a 1.mkv", "X/S2/[BD]/a 1.mkv", "X/S2/Extra/a 2.mkv", "b 1.mkv"}), role{name: "subtitle"})
	var in []string
	c, _ = p.Candidates(p.videos[0].id())
	for _, one := range c {
		in = append(in, one.Folder)
	}
	if want := []string{"S1/[BD]", "S2/[BD]", "Extra", ""}; !slices.Equal(in, want) {
		t.Errorf("folders %q", in)
	}
}

func TestMatchNamed(t *testing.T) {
	p := ninetyOne()
	for _, m := range []string{"E01 => [vf] 91days 01", "ncop=>07.5", "[R] 91 Days - E13 - Special [x265].mkv => Especial/[A]"} {
		if err := p.MatchNamed(m); err != nil {
			t.Fatal(err)
		}
	}
	if got := pairsOf(p)[:3]; !slices.Equal(got, []string{"[R] 91 Days - E01 [x265].mkv > [VF] 91Days 01 [4861D05E].mkv", "[R] 91 Days - E13 - Special [x265].mkv > [A] 91 Days - 13 Especial [BDRip].mkv", "[R] 91 Days NCOP [x265].mkv > [Erai] 91 Days - 07.5 [1080p].mkv"}) {
		t.Errorf("%q", got)
	}
	for m, want := range map[string]string{
		"E01":              `a match is "video => file": "E01"`,
		"=> E01":           `a match is`,
		"E44 => E01":       `"E44" fits none of the videos`,
		"E01 => Dub":       `"Dub" fits no file of the sources`,
		"E02 => E02":       `"E02" fits 3 files of the sources (`,
		"[R] => 07.5":      `"[R]" fits 4 of the videos (`,
		"E02 => 91 Days -": `give more of the name`,
	} {
		if err := p.MatchNamed(m); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", m, err)
		}
	}
}

// Shorts called otherwise that begin again with 1 aren't the episodes, on either
// side.
func TestMatchTellsShortsFromEpisodes(t *testing.T) {
	cbm := []string{"[CBM]_91_Days_-_01_-_Night_of_the_Murder_[x265]_[9EEBC365].mkv", "[CBM]_91_Days_-_02_-_Phantom_[x265].mkv", "[CBM]_91_Daze_1_-_[x265_10bit]_[B490BF0C].mkv", "[CBM]_91_Daze_2_-_[x265_10bit].mkv"}
	vf := []string{"[VF] 91Days 01 [BD 10bits 1920x1080] [4861D05E].mkv", "[VF] 91Days 02  [BD 10bits 1920x1080].mkv"}
	p := planOf(vf, testRole("audio", cbm), role{name: "subtitle"})
	wantPairs(t, p, vf[0]+" > "+cbm[0], vf[1]+" > "+cbm[1], "- "+cbm[2], "- "+cbm[3])
	p = planOf(cbm, testRole("audio", vf), role{name: "subtitle"})
	wantPairs(t, p, cbm[0]+" > "+vf[0], cbm[1]+" > "+vf[1], "- "+cbm[2], "- "+cbm[3])
	// Names that differ on each side say nothing.
	p = planOf([]string{"[A] Kage no Jitsuryokusha - 01.mkv"}, testRole("audio", []string{"The Eminence in Shadow S01E01.mkv", "Shadow 1.mkv"}), role{name: "subtitle"})
	if len(p.Jobs) != 0 || !strings.Contains(p.Unpaired[0].Reason, "2 files of audio") {
		t.Errorf("%q", pairsOf(p))
	}
}

func TestShowIn(t *testing.T) {
	for name, want := range map[string]string{
		"[VF] 91Days 01  [BD 10bits 1920x1080] [C7CA04D1].mkv":                   "91days",
		"[CBM]_91_Daze_1_-_[x265_10bit]_[B490BF0C].mkv":                          "91daze",
		"91.Days.S01E03.Where.the.Footfalls.Lead.1080p.BluRay.AAC2.0.x264-y.mkv": "91days",
		"[UDF] 91 Days - 04v2 (BDRip 1080p x264 FLACx2) [dual-audio].mkv":        "91days",
		"[M] 91 Daze Ep 1 [1080p H.264 AAC].mkv":                                 "91daze",
		"[R] 91 Days NCOP [1080p].mkv":                                           "91days",
		"Show 2nd Season - 05.mkv":                                               "show",
		"Show 1x05.mkv":                                                          "show",
		"01.mkv":                                                                 "",
		"Show - 05.pt-BR.srt":                                                    "show",
		"Episódio 05.ass":                                                        "",
	} {
		if got := showIn(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
