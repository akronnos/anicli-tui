package releases

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

// sized has the last container's episodes be of about mib MiB each.
func (o *owner) sized(mib int) {
	c := &o.containers[len(o.containers)-1]
	for i := range c.Files {
		c.Files[i].Size = int64(mib)<<20 + int64(i)
	}
}

// torrent is a release on SeaDex with n episodes of about mib MiB each. Its
// marks: "*" is the best, "-" only for those with an account.
func torrent(marks, group string, n, mib int, format string, tags ...string) seadex.Release {
	r := seadex.Release{Group: group, Best: strings.Contains(marks, "*"), Tracker: "Nyaa", URL: "https://nyaa.si/view/" + group, Hash: strings.Repeat("ab", 20), Tags: tags}
	if strings.Contains(marks, "-") {
		r.Tracker, r.URL, r.Hash = "AB", "/torrents.php", ""
	}
	for i := 1; i <= n; i++ {
		r.Files = append(r.Files, seadex.File{Name: fmt.Sprintf(format, i), Size: int64(mib)<<20 + int64(i-1)})
	}
	return r
}

func recommended(malID int64, rs ...seadex.Release) seadex.Entry {
	return seadex.Entry{AniList: seasonstest.AniList(malID), Releases: rs}
}

func TestUpgrades(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	aniList := seasonstest.Serve(t, &seasons.APIURL)
	var o owner
	var there []seadex.Entry
	// has is a season of the backup, and what SeaDex has of it.
	has := func(id int64, title string, score, mib int, files string, rs ...seadex.Release) *mal.UserAnimeItem {
		it := o.has(id, title, "2015-03-30", score, 12, files)
		o.sized(mib)
		if len(rs) > 0 {
			there = append(there, recommended(id, rs...))
		}
		return it
	}
	const hevc, avc, bare = "[X] A - %02d (BD 1080p HEVC FLAC).mkv", "[X] A - %02d (BD 1080p x264).mkv", "[X] A - %02d.mkv"

	// What anyone would see.
	has(934, "Alpha", 5, 900, "[G] Alpha - %02d [BD 720p x265].mkv", torrent("*", "alpha", 12, 1500, hevc))
	has(1889, "Bravo", 9, 400, "[G] Bravo [DVD 480p]/Bravo - %02d.mkv", torrent("*", "bravo", 12, 600, "[X] A - %02d (BD 576p).mkv"))
	has(2167, "Charlie", 9, 300, "[G] Charlie - %02d [BD 1080p x265].mkv",
		torrent("", "second", 12, 900, hevc), torrent("*", "broken", 12, 7000, avc, "Broken", "VFR"), torrent("-*", "closed", 12, 1500, hevc), torrent("*", "charlie", 12, 1500, hevc))
	has(4181, "Delta", 0, 300, "[G] Delta - %02d.mkv", torrent("*", "delta", 14, 1500, bare))
	o.list = o.list[:len(o.list)-1] // not on the user's list
	// The user has one that SeaDex names, and not as the best.
	has(15687, "Papa", 1, 300, "[X] Papa - %02d (BD 1080p HEVC).mkv", torrent("", "mini", 12, 300, "[X] Papa - %02d (BD 1080p HEVC).mkv"), torrent("*", "papa", 12, 1500, hevc))
	// What hardly anyone would.
	has(5680, "Echo", 10, 700, "[G] Echo - %02d [BD 1080p x265].mkv", torrent("*", "echo", 12, 7000, avc))
	has(7791, "Foxtrot", 10, 300, "[G] Foxtrot - %02d [BD 1080p x265].mkv", torrent("*", "foxtrot", 12, 400, hevc))
	has(14741, "Golf", 10, 300, "[G] Golf - %02d [BD 1080p x265].mkv", torrent("*", "golf", 12, 700, bare)) // in AVC, it is no better
	has(18671, "Hotel", 10, 300, "[G] Hotel - %02d [BD 1080p x265].mkv", torrent("*", "hotel", 12, 1500, "[X] A - %02d (BD 576p HEVC).mkv"))
	has(21273, "India", 10, 300, "[G] India - %02d [BD 1080p x265].mkv", torrent("*", "india", 12, 3000, "[X] A - %02d (WEB 1080p HEVC).mkv"))
	has(29787, "Juliett", 10, 300, "[G] Juliett - %02d [BD 1080p x265].mkv", torrent("*", "juliett", 5, 1500, hevc)) // some of it
	has(38337, "Kilo", 10, 300, "[G] Kilo - %02d [BD 1080p x265].mkv", torrent("*", "kilo", 12, 1500, "Extras/[X] A - %02d (BD 1080p HEVC).mkv"))
	// Others.
	has(31240, "Lima", 10, 300, "[X] Lima - %02d (BD 1080p HEVC).mkv", torrent("*", "lima", 24, 300, "A/[X] Lima - %02d (BD 1080p HEVC).mkv"), torrent("", "more", 12, 1500, hevc))
	has(39587, "Mike", 10, 300, "[G] Mike - %02d [BD 1080p x265].mkv", torrent("-*", "mike", 12, 1500, hevc))
	has(41006, "November", 10, 300, "[G] November - %02d [BD 1080p x265].mkv")
	has(16700, "Oscar", 10, 300, "[G] Oscar - %02d [BD 1080p x265].mkv", torrent("*", "oscar", 12, 1500, hevc)).ListStatus.Status = mal.StatusDropped

	srv := seadextest.Serve(t, there...)
	look := func(anew bool) *Upgrades {
		t.Helper()
		u, err := FindUpgrades(t.Context(), o.report(), anew)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	got := func(u *Upgrades) (out []string) {
		for _, x := range u.List {
			line := x.Group.Name() + ": " + x.Gain() + ":"
			for _, b := range x.To {
				line += " " + b.Group
			}
			out = append(out, line)
		}
		return out
	}
	want := []string{
		"Charlie: 300.0 MiB → 1.5 GiB per ep.: charlie second broken",
		"Bravo: DVD → BD · 400.0 MiB → 600.0 MiB per ep.: bravo",
		"Alpha: 720p → 1080p · 900.0 MiB → 1.5 GiB per ep.: alpha",
		"Papa: 300.0 MiB → 1.5 GiB per ep.: papa",
		"Delta: 300.0 MiB → 1.5 GiB per ep.: delta",
	}
	u := look(false)
	if g := got(u); !slices.Equal(g, want) {
		t.Errorf("found\n%s\nwant\n%s", strings.Join(g, "\n"), strings.Join(want, "\n"))
	}
	if s := u.Summary(); s != "5 of the 15 seasons in the backup have a clearly better release on SeaDex · 1 is the best there is · 7 are fine as they are · 1 is only better where an account is needed · 1 isn't on SeaDex" {
		t.Error(s)
	}
	if asked := srv.Asked(); len(asked) != 1 || len(asked[0]) != 15 || aniList.Requests.Load() != 1 {
		t.Errorf("asked %v, and AniList %d times", asked, aniList.Requests.Load())
	}
	b := u.List[0].To
	if l := b[0].Label(); l != "★ charlie · 1080p HEVC · 17.6 GiB" {
		t.Error(l)
	}
	if l := b[1].Label(); l != "second (Alt) · 1080p HEVC · 10.5 GiB" {
		t.Error(l)
	}
	if f := b[2].Flaws(); !slices.Equal(f, []string{"something in it is broken", "VFR"}) {
		t.Error(f)
	}
	if ts := u.List[0].Targets(2); !slices.Equal(ts, []string{"remote:gdrive:2167-0.tar.enc|Charlie", "nyaa:https://nyaa.si/view/charlie", "nyaa:https://nyaa.si/view/second"}) {
		t.Error(ts)
	}

	// It is kept, and asked for again when it is old, or by who wants it.
	if g := got(look(false)); !slices.Equal(g, want) || len(srv.Asked()) != 0 {
		t.Errorf("again: %q", g)
	}
	if look(true); len(srv.Asked()) != 1 || aniList.Requests.Load() != 1 {
		t.Errorf("anew: AniList was asked %d times", aniList.Requests.Load())
	}
	known := loadNumbered()
	k := known[934]
	k.At = time.Now().Add(-seaDexLasts - time.Hour)
	known[934] = k
	if err := learn(t.Context(), nil, known, false); err != nil {
		t.Fatal(err)
	}
	keep(known)
	if look(false); !slices.EqualFunc(srv.Asked(), [][]int64{{seasonstest.AniList(934)}}, slices.Equal[[]int64]) {
		t.Error("only what is old is asked about again")
	}
	// Without an answer, what was known is told all the same.
	srv.Fail(true)
	if u, err := FindUpgrades(t.Context(), o.report(), true); err == nil || !slices.Equal(got(u), want) {
		t.Errorf("SeaDex is away: %v, %v", u, err)
	}
	if u, err := FindUpgrades(t.Context(), o.report(), false); err != nil || !slices.Equal(got(u), want) {
		t.Errorf("and later: %v, %v", u, err)
	}
	o.has(38333, "Quebec", "2015-03-30", 10, 12, "[G] Quebec - %02d [BD 720p].mkv")
	if u, err := FindUpgrades(t.Context(), o.report(), false); err == nil || !slices.Equal(got(u), want) || u.Seasons != 15 {
		t.Errorf("a new one, that nobody was asked about: %v, %v", u.Summary(), err)
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	if u, err := FindUpgrades(t.Context(), o.report(), false); err == nil || u != nil {
		t.Errorf("nothing is known: %v, %v", u, err)
	}
	if len(loadNumbered()) != 16 {
		t.Error("what AniList said wasn't kept")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasons.APIURL = "http://127.0.0.1:1"
	srv.Fail(false)
	if u, err := FindUpgrades(t.Context(), o.report(), false); err == nil || !strings.Contains(err.Error(), "AniList") || u != nil {
		t.Errorf("AniList is away: %v, %v", u, err)
	}
	if len(loadNumbered()) != 0 {
		t.Error("that nobody could be asked was kept as if they didn't have it")
	}
}

// Of several versions in the backup the best counts, and a film is compared by
// its own file, whatever else is in its folder.
func TestUpgradesOfTheBestVersion(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	var o owner
	o.has(934, "Alpha", "2015-03-30", 0, 12, "[I] Alpha - %02d [DVD 480p].mkv", "[H] Alpha - %02d [BD 1080p x265] [Mini].mkv", "[G] Alpha - %02d [BD 1080p x265].mkv")
	for i, mib := range []int{900, 300, 400} {
		for k := range o.containers[i].Files {
			o.containers[i].Files[k].Size = int64(mib) << 20
		}
	}
	o.has(1889, "Bravo", "2015-03-30", 0, 12, "[I] Bravo - %02d [WEB 1080p].mkv", "[G] Bravo - %02d [BD 1080p x265].mkv")
	o.sized(700)
	for k := range 12 { // larger, and it still isn't from the BD
		o.containers[len(o.containers)-2].Files[k].Size = 2000 << 20
	}
	o.has(9617, "Kilo", "2015-03-30", 0, 1, "[G] Kilo [BD 720p].mkv|[G] Another Story [BD 720p].mkv")
	seadextest.Serve(t, recommended(934, torrent("*", "alpha", 12, 1500, "A - %02d (BD 1080p HEVC).mkv")),
		recommended(1889, torrent("*", "bravo", 12, 1500, "A - %02d (BD 1080p HEVC).mkv")),
		recommended(9617, torrent("*", "kilo", 1, 9000, "Movie %d (BD 1080p HEVC).mkv")))
	u, err := FindUpgrades(t.Context(), o.report(), false)
	if err != nil || len(u.List) < 1 {
		t.Fatalf("%+v, %v", u, err)
	}
	for _, x := range u.List {
		switch x.Group.MALID {
		case 934:
			if x.Own.Container != "gdrive:934-2.tar.enc" || x.Mine.Size != 400<<20 {
				t.Errorf("of three, took %s, of %+v", x.Own.Container, x.Mine)
			}
		case 1889:
			t.Error("one of the two is fine, whatever the other is")
		case 9617:
			if g := x.Gain(); strings.Contains(g, "per ep.") || x.Targets(1)[0] != "remote:gdrive:9617-0.tar.enc|Kilo/[G] Kilo [BD 720p].mkv" {
				t.Errorf("a film: %s, %q", g, x.Targets(1))
			}
		}
	}
	if !slices.ContainsFunc(u.List, func(x Upgrade) bool { return x.Group.MALID == 9617 }) {
		t.Error("the film isn't there")
	}
}

// The user's case, "Elfen Lied": what they had is still on one remote, and what
// they merged with the best picture is on another, named with dots.
func TestUpgradedAlready(t *testing.T) {
	const old, merged = "Elfen Lied + OVA [M] [BD 1080p]/Elfen Lied - %02d [BD 1080p x265][M].mkv", "Elfen.Lied.S01.1080p.BluRay.Opus2.0.x265-Me/Elfen.Lied.S01E%02d.1080p.BluRay.Opus2.0.x265-Me.mkv"
	best := recommended(934, torrent("*", "BlackRose", 13, 580, "Elfen.Lied.S01E%02d.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv"))
	for _, c := range []struct {
		files []string
		want  int
	}{{[]string{old}, 1}, {[]string{old, merged}, 0}, {[]string{merged, old}, 0}, {[]string{merged}, 0}} {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		seasonstest.Serve(t, &seasons.APIURL)
		seadextest.Serve(t, best)
		var o owner
		o.has(934, "Elfen Lied", "2004-10-17", 8, 13, c.files...)
		for i, f := range c.files {
			mib := map[string]int64{old: 280, merged: 550}[f]
			for k := range o.containers[i].Files {
				o.containers[i].Files[k].Size = mib << 20
			}
		}
		u, err := FindUpgrades(t.Context(), o.report(), false)
		if err != nil || u.Seasons != 1 || len(u.List) != c.want {
			t.Errorf("with %q: %s, %v", c.files, u.Summary(), err)
		}
	}
}

// Half of a release may be from DVD, which its label can't tell.
func TestMixedRelease(t *testing.T) {
	mixed := func(small int) (Better, bool) {
		r := torrent("*", "mix", 28, 1400, "[mix] Show S01E%02d [BD 1080p x265].mkv")
		for i := range small {
			r.Files[i].Name = strings.Replace(r.Files[i].Name, "BD 1080p", "DVD 576p", 1)
		}
		r.Files[20].Name = "Show S01E21.mkv"                                                           // doesn't say
		r.Files = append(r.Files, seadex.File{Name: "[mix] Show - NCOP [DVD 576p x265].mkv", Size: 1}) // doesn't count
		return offer(r, 14)
	}
	if b, ok := mixed(14); !ok || b.Height != 1080 || !slices.Equal(b.Flaws(), []string{"14 of its 28 episodes are 576p"}) {
		t.Errorf("half: %+v, %v, %q", b.Made, ok, b.Flaws())
	}
	if b, _ := mixed(15); b.Height != 576 || len(b.Flaws()) != 0 {
		t.Errorf("more than half: %+v, %q", b.Made, b.Flaws())
	}
	if b, _ := mixed(0); b.Height != 1080 || len(b.Flaws()) != 0 {
		t.Errorf("none: %+v, %q", b.Made, b.Flaws())
	}
}

func TestClearlyWorse(t *testing.T) {
	const mib = 1 << 20
	for _, c := range []struct {
		name    string
		m, o    Made
		minutes int
		want    bool
	}{
		{"hard compressed", Made{BD, 1080, "HEVC", 300 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 24, true},
		{"nobody knows how long it is", Made{BD, 1080, "HEVC", 300 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 0, false},
		{"a short episode", Made{BD, 1080, "HEVC", 300 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 12, false},
		{"good, and there is a larger one", Made{BD, 1080, "HEVC", 500 * mib}, Made{BD, 1080, "HEVC", 5000 * mib}, 24, false},
		{"the same in an older codec isn't", Made{BD, 1080, "AVC", 500 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 24, true},
		{"not so much more", Made{BD, 1080, "HEVC", 300 * mib}, Made{BD, 1080, "HEVC", 430 * mib}, 24, false},
		{"1036 lines are 1080", Made{BD, 1036, "HEVC", 700 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 24, false},
		{"smaller", Made{BD, 720, "HEVC", 700 * mib}, Made{BD, 1080, "HEVC", 700 * mib}, 0, true},
		{"larger", Made{DVD, 1080, "HEVC", 100 * mib}, Made{BD, 576, "HEVC", 900 * mib}, 24, false},
		{"from WEB", Made{Web, 1080, "AVC", 1400 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 24, true},
		{"both from WEB", Made{Web, 1080, "AVC", 1400 * mib}, Made{Web, 1080, "HEVC", 900 * mib}, 24, false},
		{"nobody says from what", Made{Untold, 1080, "HEVC", 700 * mib}, Made{BD, 1080, "HEVC", 900 * mib}, 24, false},
	} {
		if got := c.m.clearlyWorse(c.o, c.minutes); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestHowMade(t *testing.T) {
	for file, want := range map[string]Made{
		"Show [DVD 480p x264]/[G] Show - 01.mkv":             {DVD, 480, "AVC", 5},
		"[BD 720p]/Show [1080p]/[G] Show - 01 [x265].mkv":    {BD, 1080, "HEVC", 5},
		"Show/[SubsPlease] Show - 01 (1080p) [ABCD1234].mkv": {Web, 1080, "", 5},
		"Show/Show 01.mkv": {Untold, 0, "", 5},
		"A/86.Eighty.Six.S01E12.REPACK.1080p.Blu-ray.Opus2.0.x265-koala.mkv": {BD, 1080, "HEVC", 5},
	} {
		if got := howMade([]backup.File{{Path: file, Size: 9}, {Path: file, Size: 5}, {Path: file, Size: 1}}); got != want {
			t.Errorf("%s: %+v, want %+v", file, got, want)
		}
	}
}

// Where the sizes alone wouldn't tell what is better, the codec does.
func TestGainOfACodec(t *testing.T) {
	const mib = 1 << 20
	own := &backup.Share{}
	for _, c := range []struct {
		m, o Made
		want string
	}{
		{Made{BD, 1080, "AVC", 584 * mib}, Made{BD, 1080, "HEVC", 537 * mib}, "AVC → HEVC · 584.0 MiB → 537.0 MiB"},
		{Made{BD, 1080, "AV1", 200 * mib}, Made{BD, 1080, "HEVC", 1024 * mib}, "200.0 MiB → 1.0 GiB"},
		{Made{BD, 1080, "", 584 * mib}, Made{BD, 1080, "HEVC", 537 * mib}, "584.0 MiB → 537.0 MiB"},
		{Made{Web, 720, "AVC", 584 * mib}, Made{BD, 1080, "AVC", 537 * mib}, "720p → 1080p · WEB → BD · 584.0 MiB → 537.0 MiB"},
	} {
		if got := (Upgrade{Own: own, Mine: c.m, To: []Better{{Made: c.o}}}).Gain(); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
