package mux

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/player"
)

// The user's case, "Dr. Stone": the subtitles are in a release of both seasons,
// and the best video of the second only says "Stone Wars".
var (
	judas = append(season("[Judas] Dr. Stone (Seasons 1-2) [BD 1080p]/[Judas] Dr. Stone S1/[Judas] Dr. Stone - S01E##.mkv", 1, 24),
		season("[Judas] Dr. Stone (Seasons 1-2) [BD 1080p]/[Judas] Dr. Stone S2/[Judas] Dr. Stone - S02E##.mkv", 1, 11)...)
	fle = append(season("Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-FLE/Dr.STONE.S01E##.1080p.BluRay.Opus2.0.x265-FLE.mkv", 1, 24),
		"Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-FLE/Extras/Dr.STONE.S01NCED1.1080p.BluRay.Opus2.0.x265-FLE.mkv")
	sam = append(season("[sam] Dr. STONE - Stone Wars [BD 1080p FLAC]/[sam] Dr. STONE - Stone Wars - ## [BD 1080p FLAC] [610F31C0].mkv", 1, 11),
		"[sam] Dr. STONE - Stone Wars [BD 1080p FLAC]/Extras/[sam] Dr. STONE - Stone Wars - NCOP [BD 1080p FLAC] [EFA11B88].mkv")
)

func TestTheSeasonThatOnlyTheOtherSideTells(t *testing.T) {
	names := func(files []string) (out Names) {
		var items []player.Item
		for _, f := range files {
			items = append(items, player.Item{Name: filepath.Base(f), Title: f, Path: f})
		}
		return NamesOf(items)
	}
	// seasonsIn tells which season each release of in, by the first word of its
	// path, was taken for: 0 is none.
	seasonsIn := func(in, by []string) string {
		got, _ := names(in).SeasonsBy(names(by))
		var out []string
		for i := range got {
			first, _, _ := strings.Cut(in[i], " ")
			if s := fmt.Sprintf("%s %d", first, got[i].key.season); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return strings.Join(out, ", ")
	}
	both := func(a ...[]string) []string { return slices.Concat(a...) }
	pack := both(season("[P] Show - S01E##.mkv", 1, 24), season("[P] Show - S02E##.mkv", 1, 11))
	twelve := both(season("[P] Show - S01E##.mkv", 1, 12), season("[P] Show - S02E##.mkv", 1, 12))
	named := both(season("[P] Show - S01E##.mkv", 1, 12), season("[P] Show - Stone Wars - S02E##.mkv", 1, 12))
	for _, c := range []struct {
		what   string
		in, by []string
		want   string
	}{
		{"the user's", sam, judas, "[sam] 2"},
		{"the user's, with the first season next to it", both(fle, sam), judas, "Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-FLE/Dr.STONE.S01E01.1080p.BluRay.Opus2.0.x265-FLE.mkv 1"},
		{"another name for the anime", season("[X] Ishi no Sensou - ##.mkv", 1, 11), pack, "[X] 2"},
		{"it goes on counting", season("[X] Show Stone Wars - ##.mkv", 25, 35), pack, "[X] 2"},
		{"the others go on counting", season("[X] Show Stone Wars - ##.mkv", 1, 11), both(season("[P] Show - S01E##.mkv", 1, 24), season("[P] Show - S02E##.mkv", 25, 35)), "[X] 2"},
		{"the first season isn't stated", season("[X] Show Stone Wars - ##.mkv", 1, 11), both(season("[P] Show - ##.mkv", 1, 24), season("[P] Show S2 - ##.mkv", 1, 11)), "[X] 2"},
		{"the plain name is the first", season("[X] Show - ##.mkv", 1, 24), pack, "[X] 1"},
		{"the plain name is the first of two that are as long", season("[X] Show - ##.mkv", 1, 12), twelve, "[X] 1"},
		{"by the title", season("[X] Show - Stone Wars - ##.mkv", 1, 12), named, "[X] 2"},
		{"by the title, some of it", season("[X] Show - Stone Wars - ##.mkv", 1, 3), named, "[X] 2"},
		{"by the title, the first", season("[X] Show - ##.mkv", 1, 3), named, "[X] 1"},

		{"both are as long", season("[X] Show Stone Wars - ##.mkv", 1, 12), twelve, "[X] 0"},
		{"some of it", season("[X] Show Stone Wars - ##.mkv", 1, 8), pack, "[X] 0"},
		{"the plain name, but as long as the second", season("[X] Show - ##.mkv", 1, 11), pack, "[X] 0"},
		{"all in one go", season("[X] Show - ##.mkv", 1, 35), both(season("[P] Show - S01E##.mkv", 1, 24), season("[P] Show Kai - S02E##.mkv", 1, 11)), "[X] 0"},
		{"very short", season("[X] Show Kai - ##.mkv", 1, 3), both(season("[P] Show - S01E##.mkv", 1, 12), season("[P] Show - S02E##.mkv", 1, 3)), "[X] 0"},
		{"a single season", season("[X] Show Stone Wars - ##.mkv", 1, 11), season("[P] Show - S02E##.mkv", 1, 11), "[X] 0"},
		{"nobody states any", season("[X] Show Stone Wars - ##.mkv", 1, 11), both(season("[P] Show - ##.mkv", 1, 24), season("[P] Show Wars - ##.mkv", 1, 11)), "[X] 0"},
		{"only numbers", season("only/##.mkv", 1, 1), pack, "only/01.mkv 0"},
		// A source next to it that states the second: releases rarely number the first.
		{"called like one that states a later season", both(season("[X] Show - ##.mkv", 1, 11), season("[Y] Show S2 - ##.mkv", 1, 11)), pack, "[X] 0, [Y] 2"},
	} {
		if got := seasonsIn(c.in, c.by); !strings.HasPrefix(got, c.want) || strings.Count(got, " 0") != strings.Count(c.want, " 0") {
			t.Errorf("%s: %s, want %s", c.what, got, c.want)
		}
	}

	matched := func(videos, tracks []string) (n int, wrong []string) {
		pairs, _ := pairFiles(testFiles(videos...), role{name: "audio"}, testRole("subtitle", tracks))
		for _, p := range pairs {
			if v, f := p.video, p.subs[0]; len(p.subs) != 1 || v.key != f.key || len(p.notes) != 0 {
				wrong = append(wrong, v.item.Path+" with "+f.item.Path)
			}
			n++
		}
		return n, wrong
	}
	wars := season("[Erai] Dr. Stone - Stone Wars/[Erai] Dr. Stone - Stone Wars - ##.mkv", 1, 11)
	plain := season("[Erai] Dr. Stone/[Erai] Dr. Stone - ##.mkv", 1, 24)
	for _, c := range []struct {
		what           string
		videos, tracks []string
		want           int
	}{
		{"both seasons", both(fle, sam), judas, 35},
		{"the second", sam, judas, 11},
		{"the first isn't stated, in a source of its own", sam, both(plain, []string{"|"}, season("[P] Dr. Stone S2/[P] Dr. Stone S2 - ##.mkv", 1, 11)), 11},
		{"the other way round", judas, both(plain, []string{"|"}, wars), 35},
		{"what one side is told tells the other", both(fle, sam), both(judas, []string{"|"}, wars), 35},
		// It isn't the first season for being next to the third.
		{"the second and the third", both(sam, season("[sam] Dr. STONE - New World (S03)/[sam] Dr. STONE - New World - S03E##.mkv", 1, 22)),
			both(judas, season("[Judas] Dr. Stone S3/[Judas] Dr. Stone - S03E##.mkv", 1, 22)), 33},
	} {
		tracks := c.tracks
		if c.what == "what one side is told tells the other" { // two sources with the same episodes
			pairs, _ := pairFiles(testFiles(c.videos...), testRole("audio", judas), testRole("subtitle", both(plain, []string{"|"}, wars)))
			for _, p := range pairs {
				if len(p.audio) != 1 || len(p.subs) != 1 || p.audio[0].key != p.subs[0].key || p.video.key != p.subs[0].key {
					t.Errorf("%s: %s", c.what, p.video.item.Path)
				}
			}
			if len(pairs) != c.want {
				t.Errorf("%s: %d episodes, want %d", c.what, len(pairs), c.want)
			}
			continue
		}
		if n, wrong := matched(c.videos, tracks); n != c.want || len(wrong) > 0 {
			t.Errorf("%s: %d episodes, want %d; wrong %q", c.what, n, c.want, wrong)
		}
	}
	// Only what the names don't agree on is a guess.
	pairs, _ := pairFiles(testFiles(both(fle, sam)...), role{name: "audio"}, testRole("subtitle", judas))
	for _, p := range pairs {
		if guess := strings.Contains(p.video.item.Path, "sam"); (len(p.guessed) == 1) != guess {
			t.Errorf("%s: guessed %d", p.video.item.Path, len(p.guessed))
		}
	}
}

// A season that was guessed stays only if most of its episodes sound the same.
func TestTheSeasonHasToSoundTheSame(t *testing.T) {
	dir := t.TempDir()
	link := func(from, to string) { // they are large
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o755), os.Link(from, to)); err != nil {
			t.Fatal(err)
		}
	}
	same, other := filepath.Join(dir, "same.mkv"), filepath.Join(dir, "other.mkv")
	makeRelease(t, same, "anull")
	makeRelease(t, other, "anullsink;"+strings.Replace(soundtrack, "s=7", "s=99", 1))

	for _, c := range []struct {
		what   string
		unlike int // of the five episodes
		jobs   int
	}{{"one is cut in another way", 1, 5}, {"it is another season", 5, 0}} {
		root := filepath.Join(dir, fmt.Sprint(c.unlike))
		video, pack := filepath.Join(root, "Show Kai"), filepath.Join(root, "Show")
		for i := 1; i <= 7; i++ {
			link(other, filepath.Join(pack, "S1", fmt.Sprintf("Show - S01E%02d.mkv", i)))
			if i > 5 {
				continue
			}
			link(same, filepath.Join(video, fmt.Sprintf("Show Kai - %02d.mkv", i)))
			from := same
			if i <= c.unlike {
				from = other
			}
			link(from, filepath.Join(pack, "S2", fmt.Sprintf("Show - S02E%02d.mkv", i)))
		}
		p, err := Prepare(t.Context(), Options{Video: []string{"local:" + video}, Subs: TrackSource{Targets: []string{"local:" + pack}, Langs: []string{"por"}}, Sync: true})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		if len(p.Jobs) != 5 {
			t.Fatalf("%s: %d episodes matched by their names", c.what, len(p.Jobs))
		}
		if err := p.Analyze(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(p.Jobs) != c.jobs {
			t.Fatalf("%s: %d episodes are left", c.what, len(p.Jobs))
		}
		const reason = "Show Kai - 03.mkv looked like season 2, but its audio is different: match them by hand if they are the same"
		if told := slices.ContainsFunc(p.Unpaired, func(u Unpaired) bool { return u.Reason == reason && u.Episode == "E03" }); told != (c.jobs == 0) {
			t.Errorf("%s: the reasons are %+v", c.what, p.Unpaired)
		}
		if c.jobs > 0 {
			continue
		}
		// By hand it goes in all the same, and nothing takes it out again.
		if err := p.MatchNamed("Kai - 03 => S02E03"); err != nil {
			t.Fatal(err)
		}
		if err := p.Analyze(t.Context()); err != nil || len(p.Jobs) != 1 || p.Jobs[0].Err != nil {
			t.Errorf("by hand: %d episodes, %v", len(p.Jobs), err)
		}
	}

	// With nothing to compare it by, it goes in with a warning.
	p := planOf(sam, role{name: "audio"}, testRole("subtitle", judas))
	j := p.Jobs[0]
	_ = j.build(p.opts, p.choice)
	if want := "[Judas] Dr. Stone - S02E01.mkv goes with it only for looking like season 2, by its title or number of episodes: check that it is the same"; !slices.Contains(j.Notes(), want) {
		t.Errorf("notes %q", j.Notes())
	}
}
