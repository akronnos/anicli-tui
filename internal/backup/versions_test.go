package backup

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

// again is a backup with things in it twice: the first season of an anime in
// two releases, the second in two others, and a third container that has both.
func again() []Container {
	const higu = "Higurashi no Naku Koro Ni/"
	big := func(fs []File) []File {
		for i := range fs {
			fs[i].Size += 3 << 20
		}
		return fs
	}
	return []Container{
		box("Letra H/S1.tar.enc", big(episodes(higu+"Higurashi no Naku Koro ni [Blue] [BD 1080p]/[Blue] Higurashi no Naku Koro ni - %02d [BD 1080p][ABCDEF01].mkv", 1, 26)),
			episodes(higu+"Higurashi no Naku Koro ni [Blue] [BD 1080p]/NC/[Blue] Higurashi no Naku Koro ni - NCOP%d.mkv", 1, 2)),
		box("Letra H/Kai.tar.enc", big(episodes(higu+"Higurashi no Naku Koro ni Kai [Blue] [BD 1080p]/[Blue] Higurashi no Naku Koro ni Kai - %02d [BD 1080p].mkv", 1, 24))),
		box("When_They_Cry.tar.enc",
			episodes(higu+"[2006] Higurashi no Naku Koro ni [Green] [DVD 480p]/Higurashi no Naku Koro ni - %02d [DVD].mkv", 1, 26),
			// Numbered on from the first season.
			episodes(higu+"[2007.2] Higurashi no Naku Koro ni Kai [Green] [DVD 480p]/Higurashi no Naku Koro ni Kai - %02d [DVD].mkv", 27, 50)),
		box("Letra D/Death_Note.tar.enc", episodes("Death Note/Death Note [Blue]/Death Note - %02d.mkv", 1, 13), []File{{Path: "Death Note/Death Note [Blue]/Death Note 14 Especial [BD].mkv", Size: 1}}),
		box("Death_Note.tar.enc", episodes("Death Note [Green] [BD]/[Green] Death Note - %02d [BD].mkv", 1, 13), []File{{Path: "Death Note [Green] [BD]/[Green] Death Note - 14 OVA [BD].mkv", Size: 1}}),
		box("TNK.tar.enc", []File{{Path: "Tenki no Ko/Tenki no Ko [BD 1080p].mkv", Size: 9000}}),
		box("Weathering_with_You.tar.enc", []File{{Path: "Tenki no Ko/Tenki no Ko [BD 1080p].mkv", Size: 9000}}),
		box("WWY.tar.enc", []File{{Path: "Weathering with You (2019) [Green][WEB 720p]/Weathering with You.mkv", Size: 5000}}),
		box("KJ_1.tar.enc", episodes("Kodomo no Jikan/A/Kodomo no Jikan - %02d.mkv", 1, 3)), // half of it here and half there isn't twice
		box("KJ_2.tar.enc", episodes("Kodomo no Jikan/B/Kodomo no Jikan - %02d.mkv", 4, 7)),
	}
}

func inventory(t *testing.T, cs []Container) *Inventory {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	return Identify(t.Context(), cs, anime(), false)
}

func TestVersions(t *testing.T) {
	inv := inventory(t, again())
	r := inv.Report(nil, nil)
	var got []string
	for _, v := range r.Versions {
		got = append(got, v.Group.Name())
		for _, rel := range v.Releases {
			line := "  " + rel.Summary() + " @"
			for _, c := range rel.Containers {
				line += " " + ShortTarget(c.Target)
			}
			got = append(got, line+" > "+rel.Folder())
		}
	}
	want := []string{
		"Higurashi: When They Cry",
		"  26 ep + 2 extras · 78.0 MiB · [Blue] [BD 1080p] @ gdrive:Animes/Letra H/S1 > Higurashi no Naku Koro Ni/Higurashi no Naku Koro ni [Blue] [BD 1080p]",
		"  26 ep · 28.8 KiB · [Green] [DVD 480p] @ gdrive:Animes/When_They_Cry > Higurashi no Naku Koro Ni/[2006] Higurashi no Naku Koro ni [Green] [DVD 480p]",
		"Higurashi no Naku Koro ni Kai",
		"  24 ep · 72.0 MiB · [Blue] [BD 1080p] @ gdrive:Animes/Letra H/Kai > Higurashi no Naku Koro Ni/Higurashi no Naku Koro ni Kai [Blue] [BD 1080p]",
		"  24 ep · 27.4 KiB · [Green] [DVD 480p] @ gdrive:Animes/When_They_Cry > Higurashi no Naku Koro Ni/[2007.2] Higurashi no Naku Koro ni Kai [Green] [DVD 480p]",
		"Death Note",
		"  14 ep · 13.5 KiB · [Green] [BD] @ gdrive:Animes/Death_Note > Death Note [Green] [BD]",
		"  13 ep + 1 extra · 13.4 KiB · [Blue] @ gdrive:Animes/Letra D/Death_Note > Death Note/Death Note [Blue]",
		"Weathering with You",
		"  1 ep · 8.8 KiB · [BD 1080p] @ gdrive:Animes/TNK gdrive:Animes/Weathering_with_You > Tenki no Ko",
		"  1 ep · 4.9 KiB · [Green] [WEB 720p] @ gdrive:Animes/WWY > Weathering with You (2019) [Green][WEB 720p]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("versions:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(r.Copies) != 1 || len(r.Copies[0].Containers) != 2 {
		t.Errorf("copies: %+v", r.Copies)
	}
}

func fates(fs []Fate) string {
	var out []string
	for _, f := range fs {
		out = append(out, strings.TrimSuffix(path.Base(f.Container.Target), ".tar.enc")+":")
		out = append(out, f.Lines()...)
	}
	return strings.Join(out, "\n")
}

func TestWhatIsLost(t *testing.T) {
	cs := again()
	cs[4].Size += 200 << 20 // music
	inv := inventory(t, cs)
	at := func(names ...string) (ts []string) {
		for _, n := range names {
			i := slices.IndexFunc(cs, func(c Container) bool { return strings.HasSuffix(c.Target, "/"+n+".tar.enc") })
			if i < 0 {
				t.Fatalf("no container %s", n)
			}
			ts = append(ts, cs[i].Target)
		}
		return ts
	}
	const animes = "gdrive:Animes/"
	for _, tc := range []struct {
		gone, doubt []string
		want        string
		loses       bool
	}{
		// Each can go while the others stay...
		{at("S1"), nil, "S1:\n! You lose 2 extras (openings, specials, menus)\n✓ Higurashi: When They Cry (26 ep): another version stays in " + animes + "When_They_Cry: 26 ep · 28.8 KiB · [Green] [DVD 480p]", false},
		{at("When_They_Cry"), nil, "When_They_Cry:\n✓ Higurashi: When They Cry (26 ep): another version stays in " + animes + "Letra H/S1: 26 ep + 2 extras · 78.0 MiB · [Blue] [BD 1080p]\n" +
			"✓ Higurashi no Naku Koro ni Kai (24 ep): another version stays in " + animes + "Letra H/Kai: 24 ep · 72.0 MiB · [Blue] [BD 1080p]", false},
		// ...but not all of them.
		{at("When_They_Cry", "S1"), nil, "When_They_Cry:\n✗ You lose: Higurashi: When They Cry (26 ep)\n✓ Higurashi no Naku Koro ni Kai (24 ep): another version stays in " + animes + "Letra H/Kai: 24 ep · 72.0 MiB · [Blue] [BD 1080p]\n" +
			"S1:\n✗ You lose: Higurashi: When They Cry (26 ep)\n! You lose 2 extras (openings, specials, menus)", true},
		{at("When_They_Cry"), at("S1", "Kai"), "When_They_Cry:\n✗ You lose: Higurashi: When They Cry (26 ep) and Higurashi no Naku Koro ni Kai (24 ep)", true},
		{at("TNK"), nil, "TNK:\n✓ Identical in " + animes + "Weathering_with_You: Weathering with You", false},
		{at("TNK", "Weathering_with_You"), nil, "TNK:\n✓ Weathering with You: another version stays in " + animes + "WWY: 1 ep · 4.9 KiB · [Green] [WEB 720p]\nWeathering_with_You:\n✓ Weathering with You: another version stays in " + animes + "WWY: 1 ep · 4.9 KiB · [Green] [WEB 720p]", false},
		{at("TNK", "Weathering_with_You", "WWY"), nil, "TNK:\n✗ You lose: Weathering with You\nWeathering_with_You:\n✗ You lose: Weathering with You\nWWY:\n✗ You lose: Weathering with You", true},
		{at("KJ_1"), nil, "KJ_1:\n✗ You lose: A Forbidden Time (3 ep)", true},
	} {
		got := inv.After(tc.gone, tc.doubt)
		if text := fates(got); text != tc.want {
			t.Errorf("without %q:\n%s\nwant\n%s", tc.gone, text, tc.want)
		}
		if slices.ContainsFunc(got, Fate.Loses) != tc.loses {
			t.Errorf("without %q: loses is %v", tc.gone, !tc.loses)
		}
	}

	// "14 Especial" is the other's episode 14, whichever of them goes.
	dn := inv.After([]string{animes + "Letra D/Death_Note.tar.enc"}, nil)[0]
	if dn.Loses() || dn.Extras != 0 || dn.Other != 0 {
		t.Errorf("the special is said to be lost: %+v", dn)
	}
	dn = inv.After([]string{animes + "Death_Note.tar.enc"}, nil)[0]
	if dn.Loses() || dn.Other != 200<<20 || !strings.Contains(strings.Join(dn.Lines(), "\n"), "! 200.0 MiB aren't video") {
		t.Errorf("episode 14 is said to be lost: %s", fates([]Fate{dn}))
	}
	if s := dn.Short(); s != "✓ Its episodes are in another one too" {
		t.Errorf("Short() = %s", s)
	}
	if s := inv.After(at("KJ_2"), nil)[0].Short(); s != "✗ Without it, you lose A Forbidden Time (4 ep)" {
		t.Errorf("Short() = %s", s)
	}
	unread := inv.After([]string{"gdrive:Animes/Other.tar.enc"}, nil)
	if fates(unread) != "Other:\n? It wasn't read yet, so I don't know what is in it. D reads the backup." || unread[0].Short() != "" {
		t.Errorf("one that wasn't read: %s", fates(unread))
	}
}

func TestSomeEpisodesAreLost(t *testing.T) {
	cs := []Container{
		box("A.tar.enc", episodes("Death Note/[A] Death Note - %02d.mkv", 1, 12)),
		box("B.tar.enc", episodes("Death Note/[B] Death Note - %02d.mkv", 1, 9)),
		box("C.tar.enc", episodes("K-On/[C] K-On - %02d.mkv", 1, 12)),
		box("D.tar.enc", episodes("K-On/[D] K-On - %02d.mkv", 1, 2)),
	}
	inv := inventory(t, cs)
	if got := fates(inv.After([]string{cs[0].Target, cs[2].Target}, nil)); got != "A:\n✗ Death Note (12 ep): you lose ep 10, 11, 12\nC:\n✗ K-ON! (12 ep): you lose 10 of them" {
		t.Error(got)
	}
}

// entryOf is how the remote tells of a container that hasn't changed.
func entryOf(c *Container) archive.RemoteEntry {
	e := archive.RemoteEntry{Name: c.Name, RemotePath: c.Target, Size: c.Size, ModTime: time.Unix(1e9, 0), IsArchive: true}
	c.sign = signature(e)
	return e
}

// What another device did since the backup was read counts: a copy that isn't
// there any more is no reason to let the other go.
func TestCountsOnlyOnWhatIsThere(t *testing.T) {
	cs := again()
	there := make(map[string]archive.RemoteEntry)
	for i := range cs {
		there[cs[i].Target] = entryOf(&cs[i])
	}
	inv := inventory(t, cs)
	asked := 0
	look := func(ts []string) map[string]archive.RemoteEntry {
		asked += len(ts)
		return there
	}
	tnk, copied, web := there["gdrive:Animes/TNK.tar.enc"], "gdrive:Animes/Weathering_with_You.tar.enc", "gdrive:Animes/WWY.tar.enc"

	fs, doubt := inv.Fates([]archive.RemoteEntry{tnk}, look)
	if fs[0].Loses() || len(doubt) != 0 || asked != 1 || !slices.Equal(fs[0].Seasons[0].In, []string{copied}) {
		t.Errorf("as it was: %s; doubt %q; asked of %d", fates(fs), doubt, asked)
	}

	delete(there, copied)
	fs, doubt = inv.Fates([]archive.RemoteEntry{tnk}, look)
	if fs[0].Loses() || !slices.Equal(doubt, []string{copied}) || !slices.Equal(fs[0].Seasons[0].In, []string{web}) {
		t.Errorf("the copy is gone: %s; doubt %q", fates(fs), doubt)
	}

	e := there[web]
	e.Size-- // replaced
	there[web] = e
	fs, doubt = inv.Fates([]archive.RemoteEntry{tnk}, look)
	if !fs[0].Loses() || len(doubt) != 2 {
		t.Errorf("the other changed too: %s; doubt %q", fates(fs), doubt)
	}
	// The one to delete isn't what was read either.
	tnk.ModTime = tnk.ModTime.Add(time.Hour)
	fs, _ = inv.Fates([]archive.RemoteEntry{tnk}, look)
	if got := fates(fs); fs[0].Loses() || got != "TNK:\n? It changed after it was read, so I don't know what is in it. D reads it again." {
		t.Error(got)
	}
}

// A folder of this device goes by the same rules.
func TestLoose(t *testing.T) {
	cs := again()
	there := make(map[string]archive.RemoteEntry)
	for i := range cs {
		there[cs[i].Target] = entryOf(&cs[i])
	}
	mine := archive.RemoteEntry{RemotePath: "/downloads", Name: "downloads", Size: 300 << 20, IsDir: true}
	files := slices.Concat(episodes("Death Note/[Blue] Death Note - %02d.mkv", 12, 15), []File{{Path: "Tenki no Ko/Tenki no Ko [BD 1080p].mkv", Size: 9000}, {Path: "Holidays.mp4", Size: 7}})
	inv := inventory(t, append(cs, Loose(mine, files)))
	look := func([]string) map[string]archive.RemoteEntry { return there }
	fs, doubt := inv.Fates([]archive.RemoteEntry{mine}, look)
	want := "downloads:\n✗ You lose: Holidays (1 ep)\n✗ Death Note (4 ep): you lose ep 15\n! 300.0 MiB aren't video (songs, covers): that wasn't compared\n✓ Identical in gdrive:Animes/TNK and gdrive:Animes/Weathering_with_You: Weathering with You"
	if got := fates(fs); got != want || len(doubt) != 0 {
		t.Errorf("%s\nwant\n%s\ndoubt %q", got, want, doubt)
	}
}

func TestDropAndForget(t *testing.T) {
	cs := again()
	inv := inventory(t, cs)
	save(cs, nil)
	gone := []string{cs[0].Target, cs[3].Target, cs[4].Target}

	left := inv.Drop(gone)
	want := Identify(t.Context(), slices.DeleteFunc(slices.Clone(cs), func(c Container) bool { return slices.Contains(gone, c.Target) }), anime(), true)
	tell := func(inv *Inventory) (out []string) {
		for _, g := range inv.Groups {
			out = append(out, fmt.Sprint(g.Name(), g.Episodes, g.Extras, g.Size, g.Containers, len(g.Shares)))
		}
		for _, c := range inv.Containers {
			out = append(out, c.Target)
		}
		slices.Sort(out)
		return out
	}
	if a, b := tell(left), tell(want); !slices.Equal(a, b) {
		t.Errorf("dropped:\n%s\nread without them:\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
	if n := len(inv.Containers); n != len(cs) || len(inv.After(gone[:1], nil)[0].Seasons) != 1 {
		t.Error("the inventory itself changed")
	}
	if !left.After([]string{cs[2].Target}, nil)[0].Loses() {
		t.Error("still counts on what was dropped")
	}

	Forget(append(gone, "gdrive:Animes/Never.tar.enc"))
	if known := Known(); len(known) != len(cs)-3 || slices.ContainsFunc(known, func(c Container) bool { return slices.Contains(gone, c.Target) }) {
		t.Errorf("%d are known", len(known))
	}
}

func TestReleaseNames(t *testing.T) {
	for file, want := range map[string]string{
		"KNJNN/Kage S01 [akronnos] [BDRip 1080p HEVC FLAC]/01.mkv":    "[akronnos] [BDRip 1080p HEVC FLAC]",
		"[2006] Show [S1]/[Group] Show - 01 [BD 1080p][0A1B2C3D].mkv": "[Group] [BD 1080p]",
		"Show (2018)/Show.mkv": "",
		"[EA] Show (Season 01) (BDRip 1080p) [x]/Extras/01.mkv":                          "[EA] (Season 01) (BDRip 1080p) [x]",
		"Charlotte/Charlotte + Especial [Emmid & Ot4co] [BD 1080p]/Charlotte 01 [A].mkv": "[Emmid & Ot4co] [BD 1080p]",
		"01.mkv": "",
	} {
		if got := release([]File{{Path: file}}); got != want {
			t.Errorf("release(%s) = %q, want %q", file, got, want)
		}
	}
	if got := release(nil); got != "" {
		t.Errorf("release of nothing = %q", got)
	}
}

// Openings, menus and such: the very same ones, the same ones encoded again,
// and some that nothing else has.
func TestExtrasThatStay(t *testing.T) {
	const dn = "Death Note/Death Note [Blue]/"
	extra := func(size int64, names ...string) (fs []File) {
		for _, n := range names {
			fs = append(fs, File{Path: dn + n, Size: size})
		}
		return fs
	}
	cs := []Container{
		box("All.tar.enc", episodes(dn+"Death Note - %02d.mkv", 1, 13), extra(9, "Extras/NCOP.mkv", "Extras/[Blue] Menu [01].mkv")),
		box("Extras.tar.enc", []File{{Path: "Extras/NCOP.mkv", Size: 9}, {Path: "Extras/[Blue] Menu [01].mkv", Size: 9}}),
		box("Original.tar.enc", episodes(dn+"Death Note - %02d.mkv", 1, 13), extra(70, "Extras/NCOP.mp4", "Extras/[Blue] Menu [01].mkv", "Extras/[Blue] Menu [02].mkv")),
		box("From_another.tar.enc", []File{{Path: "Steins;Gate/Extras/NCOP.mkv", Size: 50}, {Path: "Steins;Gate/Extras/NCED.mkv", Size: 50}}),
	}
	for i := range cs[2].Files { // another version
		cs[2].Files[i].Size += 500
	}
	var now []archive.RemoteEntry
	for i := range cs {
		now = append(now, entryOf(&cs[i]))
	}
	inv := inventory(t, cs)
	const at = "gdrive:Animes/"
	for _, tc := range []struct {
		gone  []int
		there []int
		want  string
		doubt []string
	}{
		{[]int{1}, []int{0, 2, 3}, "Extras:\n✓ Also in " + at + "All: 2 extras (openings, specials, menus)", nil},
		// The one that has them went meanwhile.
		{[]int{1}, []int{2, 3}, "Extras:\n! You lose 2 extras (openings, specials, menus)", []string{at + "All.tar.enc"}},
		{[]int{1, 0}, []int{2, 3}, "Extras:\n! You lose 2 extras (openings, specials, menus)\nAll:\n✓ Death Note (13 ep): another version stays in " + at + "Original: 13 ep + 3 extras · 21.4 KiB · [Blue]", nil},
		// The tags tell the second menu from the first.
		{[]int{2}, []int{0, 1, 3}, "Original:\n! You lose 1 extra (openings, specials, menus)\n✓ Death Note (13 ep): another version stays in " + at + "All: 13 ep + 2 extras · 13.4 KiB · [Blue]", nil},
		// An opening by the same name, of another anime, isn't the same.
		{[]int{3}, []int{0, 1, 2}, "From_another:\n! You lose 2 extras (openings, specials, menus)", nil},
	} {
		var gone []archive.RemoteEntry
		for _, i := range tc.gone {
			gone = append(gone, now[i])
		}
		got, doubt := inv.Fates(gone, func(targets []string) map[string]archive.RemoteEntry {
			out := make(map[string]archive.RemoteEntry)
			for _, i := range tc.there {
				if slices.Contains(targets, now[i].RemotePath) {
					out[now[i].RemotePath] = now[i]
				}
			}
			return out
		})
		if text := fates(got); text != tc.want || !slices.Equal(doubt, tc.doubt) {
			t.Errorf("without %d:\n%s\nwant\n%s\ndoubt %q, want %q", tc.gone, text, tc.want, doubt, tc.doubt)
		}
	}
	if got := fates(inv.After([]string{at + "Nothing.tar.enc"}, nil)); !strings.Contains(got, "It wasn't read yet") {
		t.Errorf("one that isn't known: %s", got)
	}
	empty := box("Empty.tar.enc")
	if got := fates(inventory(t, []Container{empty}).After([]string{empty.Target}, nil)); got != "Empty:\n? No video in it." {
		t.Errorf("one without videos: %s", got)
	}
}

// AniList doesn't have every season. Those it doesn't go by what their
// folders call them.
func TestSeasonsNobodyKnows(t *testing.T) {
	const dn = "Death Note/"
	cs := []Container{
		box("A.tar.enc", episodes(dn+"[OZR] Death_Note_-_Shin_Henshuu-ban_[BD 1080p]/[OZR] Death_Note_-_Shin_Henshuu-ban_%02d.mkv", 1, 13)),
		box("B.tar.enc", episodes(dn+"[2019] Death Note Shin Henshuu-ban/[Me] Death Note - Director's Cut - %02d.mkv", 1, 13)),
		box("C.tar.enc", episodes(dn+"[2006] Death Note Relight/Death Note Relight - %02d.mkv", 1, 2)),
		box("D.tar.enc", episodes(dn+"[2019] Death Note Relight/Death Note Relight - %02d.mkv", 1, 2)),       // a remake
		box("E.tar.enc", episodes(dn+"[Green] Death Note Relight [BD]/Death Note Relight - %02d.mkv", 1, 2)), // of which?
		box("F.tar.enc", episodes(dn+"[Green] Death Note Another Thing/Death Note - %02d.mkv", 1, 2)),
	}
	inv := inventory(t, cs)
	var got []string
	for _, g := range inv.Groups {
		var in []string
		for _, c := range g.Containers {
			in = append(in, strings.TrimSuffix(path.Base(c), ".tar.enc"))
		}
		got = append(got, strings.Join(in, "+"))
	}
	if want := []string{"A+B", "C", "D", "E", "F"}; !slices.Equal(got, want) {
		t.Errorf("the same season: %q, want %q", got, want)
	}
	if f := inv.After([]string{cs[1].Target}, nil)[0]; f.Loses() {
		t.Errorf("the other release doesn't count: %s", fates([]Fate{f}))
	}
}

// What tells a version from the rest of its container: the folder of its
// episodes, but the file itself of a film that lies beside others.
func TestShareTarget(t *testing.T) {
	file := func(p string) File { return File{Path: p, Size: 1} }
	for _, c := range []struct {
		files []File
		want  string
	}{
		{[]File{file("Show/S1/01.mkv"), file("Show/S1/02.mkv")}, "remote:gdrive:a.tar.enc|Show/S1"},
		{[]File{file("Show/S1/01.mkv"), file("Show/S2/02.mkv")}, "remote:gdrive:a.tar.enc|Show"},
		{[]File{file("Films/One.mkv")}, "remote:gdrive:a.tar.enc|Films/One.mkv"},
		{[]File{file("01.mkv"), file("02.mkv")}, "remote:gdrive:a.tar.enc"},
	} {
		s := Share{Container: "gdrive:a.tar.enc", files: c.files}
		if got := s.Target(); got != c.want {
			t.Errorf("%v is %q, want %q", c.files, got, c.want)
		}
	}
	some := []File{file("Show/01.mkv"), file("Show/01.ass"), file("Show/Extras/Making of.mkv"), file("Show/NCOP1.mkv"), file("Show/02.mkv")}
	if got := Regular(some); len(got) != 2 || got[1].Path != "Show/02.mkv" || len(some) != 5 || some[1].Path != "Show/01.ass" {
		t.Errorf("the episodes among them: %v", got)
	}
}

// renamed is c with its videos under other names, as the names that they had tell.
func renamed(c Container, name func(string) string) Container {
	c.Files = slices.Clone(c.Files)
	for i, f := range c.Files {
		c.Files[i] = File{Path: name(f.Path), Size: f.Size, Was: f.Path}
	}
	return c
}

// A copy of what was renamed is still a copy of it, whichever of the two is renamed.
func TestCopiesOfWhatWasRenamed(t *testing.T) {
	const old = "Show/Show.S01.1080p.x265-Me/Show.S01E%02d.1080p.x265-Me.mkv"
	better := func(p string) string {
		return "Show/[Me] Show S01 (1080p x265)/[Me] Show - S01E" + strings.TrimPrefix(path.Base(p), "Show.S01E")[:2] + " (1080p x265).mkv"
	}
	again := func(p string) string { return strings.Replace(better(p), "1080p", "BD", 1) }
	one, two := box("One.tar.enc", episodes(old, 1, 12)), box("Two.tar.enc", episodes(old, 1, 12))
	plain := inventory(t, []Container{one, two})
	for what, cs := range map[string][]Container{
		"the first":            {renamed(one, better), two},
		"the second":           {one, renamed(two, better)},
		"both":                 {renamed(one, better), renamed(two, better)},
		"both, in another way": {renamed(one, better), renamed(two, again)},
	} {
		inv := inventory(t, cs)
		r := inv.Report(nil, nil)
		if len(r.Copies) != 1 || len(r.Copies[0].Containers) != 2 || !r.Copies[0].Whole || len(r.Versions) != 0 {
			t.Errorf("%s: copies %+v, versions %+v", what, r.Copies, r.Versions)
		}
		for i, c := range cs {
			// It is this very copy that stays, and not another version.
			if got, want := fates(inv.After([]string{c.Target}, nil)), fates(plain.After([]string{c.Target}, nil)); got != want {
				t.Errorf("%s, without %s:\n%s\nwant\n%s", what, c.Name, got, want)
			}
			idx := &archive.ArchiveIndex{Target: c.Target}
			for _, f := range c.Files {
				idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: f.Path, Size: f.Size, Was: f.Was})
			}
			if says, loses := inside(idx, idx.Entries, cs); loses {
				t.Errorf("%s, without what is in %d: %s", what, i, says)
			}
		}
	}
	// Others with the size of one, or the name, are no copies.
	other := renamed(two, better)
	for i := range other.Files {
		other.Files[i].Was = "Show/another.mkv"
	}
	if r := inventory(t, []Container{one, other}).Report(nil, nil); len(r.Copies) != 0 {
		t.Errorf("copies %+v", r.Copies)
	}
}
