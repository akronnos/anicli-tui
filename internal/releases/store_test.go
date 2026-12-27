package releases

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var day0 = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// device is the list of one, whose clock is moved by hand.
func device(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	now := day0
	s := New(filepath.Join(t.TempDir(), "releases.json"))
	s.now = func() time.Time { return now }
	return s, &now
}

func anime(id int64, name string) Anime {
	return Anime{MAL: id, AniList: id + 1_000_000, Names: []string{name}, Season: 1, Episodes: 12, Year: 2026, Month: 1}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func listed(t *testing.T, s *Store) (out []string) {
	t.Helper()
	list, err := s.List()
	must(t, err)
	for _, w := range list {
		out = append(out, strings.TrimSpace(w.Name()+" "+string(w.State)))
	}
	return out
}

func find(t *testing.T, s *Store, name string) Wait {
	t.Helper()
	list, err := s.List()
	must(t, err)
	at := slices.IndexFunc(list, func(w Wait) bool { return w.Name() == name })
	if at < 0 {
		t.Fatal(name, "isn't there")
	}
	return list[at]
}

func TestListOrder(t *testing.T) {
	s, now := device(t)
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	must(t, s.Saw(nil))
	if _, err := os.Stat(s.path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("written with nothing to tell", err)
	}
	release := func(title string, at time.Time) Release {
		return Release{Key: title, Target: "tosho:" + title, Title: title, Fit: All, First: at}
	}
	for i, name := range []string{"Nothing B", "nothing a", "Out before", "Partial", "Have", "Out after"} {
		w := Wait{Anime: anime(int64(i+1), name)}
		switch name {
		case "Out before":
			w.Found = []Release{release("[X] A (BD)", day0)}
		case "Out after":
			w.Found = []Release{release("[X] B (BD)", day0.Add(time.Hour))}
		case "Partial":
			w.Found = []Release{{Key: "p", Title: "[X] C Vol 1 (BD)", Fit: Some}}
		}
		_, added, err := s.Add(w)
		if must(t, err); !added {
			t.Fatal(name)
		}
	}
	must(t, s.Change("anilist:1000005", func(w *Wait) { w.State = Got }))
	want := []string{"Out after", "Out before", "Partial", "nothing a", "Nothing B", "Have got"}
	if got := listed(t, s); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}

	list, err := s.List()
	must(t, err)
	must(t, s.Saw(list))
	must(t, s.Saw(list))
	if w := find(t, s, "Out before"); len(w.New()) != 0 || len(w.Seen) != 1 {
		t.Errorf("%+v", w)
	}

	// Once more, and what isn't there.
	if w, added, err := s.Add(Wait{Anime: anime(1, "Nothing B"), Words: "dual"}); err != nil || added || w.Words != "" {
		t.Error(w, added, err)
	}
	*now = now.Add(time.Minute)
	if w, added, err := s.Add(Wait{Anime: anime(5, "Have")}); err != nil || !added || w.State != Waiting || !w.Added.Equal(*now) {
		t.Error(w, added, err)
	}
	if _, _, err := s.Add(Wait{Anime: Anime{Names: []string{"no number"}}}); err == nil {
		t.Error("added without a number")
	}
	if err := s.Change("anilist:9", func(*Wait) {}); err != ErrNotListed {
		t.Error(err)
	}
	was := find(t, s, "Have").At
	*now = now.Add(-time.Hour) // the clock is set back, but the last word still counts
	must(t, s.Change("anilist:1000005", func(w *Wait) { w.Words = "dual" }))
	if at := find(t, s, "Have").At; !at.After(was) {
		t.Errorf("changed at %s, and before that at %s", at, was)
	}
	*now = now.Add(time.Hour)
	must(t, s.Change("anilist:1000001", func(w *Wait) { w.State = Gone }))
	if err := s.Change("anilist:1000001", func(*Wait) {}); err != ErrNotListed {
		t.Error(err)
	}
	if got := listed(t, s); len(got) != 5 || slices.Contains(got, "Nothing B") {
		t.Errorf("%q", got)
	}
	*now = now.AddDate(3, 0, 0) // for good, or it would be suggested again
	must(t, s.Change("anilist:1000002", func(w *Wait) { w.Words = "dual" }))
	if l, _, _ := s.read(); l.find("anilist:1000001") == nil {
		t.Error("what was taken off the list was forgotten")
	}
}

func TestIllegibleListIsKept(t *testing.T) {
	s, _ := device(t)
	must(t, os.WriteFile(s.path, []byte("{oops"), 0o600))
	if _, err := s.List(); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Error(err)
	}
	if _, _, err := s.Add(Wait{Anime: anime(1, "A")}); err == nil {
		t.Error("written over")
	}
	if raw, _ := os.ReadFile(s.path); string(raw) != "{oops" {
		t.Errorf("%s", raw)
	}
}

// Several programs may change the list at the same time.
func TestConcurrentChanges(t *testing.T) {
	file := filepath.Join(t.TempDir(), "releases.json")
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := New(file)
			w, _, err := s.Add(Wait{Anime: anime(int64(i+1), fmt.Sprint("Anime ", i))})
			if err == nil {
				err = s.Change(w.ID, func(w *Wait) { w.Words = fmt.Sprint("w", i) })
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	list, err := New(file).List()
	if must(t, err); len(list) != 12 {
		t.Fatalf("%d of 12 are there", len(list))
	}
	for _, w := range list {
		if w.Words == "" {
			t.Errorf("%s lost its words", w.Name())
		}
	}
}

func TestBetterReleasesComeFirst(t *testing.T) {
	day := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	want := []Release{
		{Title: "[A] Show (BD 1080p)", Fit: All, SeaDex: true, Seeders: 5},
		{Title: "[B] Show (BD 1080p)", Fit: All, Seeders: 80},
		{Title: "[C] Show (BD 1080p)", Fit: All, Seeders: 70, Date: day},
		{Title: "[D] Show (BD 1080p)", Fit: All, Seeders: 70, Date: day.AddDate(0, 0, -1)},
		{Title: "[E] Show [BDMV]", Fit: All, SeaDex: true, Seeders: 900},
		{Title: "[F] Show (BD 1080p)", Fit: All, Seeders: 800, Subs: NoSubs},
		{Title: "[G] Show Vol 1 (BD 1080p)", Fit: Some, SeaDex: true, Seeders: 999},
	}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortStableFunc(got, Release.better)
	for i := range want {
		if got[i].Title != want[i].Title {
			t.Errorf("%d: %q, want %q", i, got[i].Title, want[i].Title)
		}
	}
}

func TestWhy(t *testing.T) {
	r := func(title string) Release { return Release{Title: title, Fit: All} }
	some := func(title string, files int) Release { return Release{Title: title, Fit: Some, Files: files} }
	raw, other := r("[H-Enc] Show S4 (BDRip 1080p HEVC FLAC)"), r("[Z] Show S4 [BD 1080p][Sub. Español]")
	raw.Subs, other.Subs = NoSubs, OtherSub
	best := r("[MTBB] Show S4 (BD 1080p)")
	best.SeaDex = true
	dual := r("[DB] Show 4th Season [Dual Audio 10bit BD1080p][HEVC-x265]")
	early, late := some("[X] Show S4 (BD)", 0), some("[X] Show S4 (BD)", 0)
	early.Date, late.Date = time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 5, 0, 0, 0, 0, time.UTC)
	fall := Wait{Anime: Anime{Episodes: 12, Year: 2026, Month: 10}}
	for _, c := range []struct {
		wait Wait
		r    Release
		want string
	}{
		{Wait{}, dual, ""},
		{Wait{}, raw, "no subtitles"},
		{Wait{Every: true}, raw, ""},
		{Wait{}, other, "subtitles in another language"},
		{Wait{Every: true}, other, ""},
		{Wait{}, r("[BDMV] Show Season 4"), "disc (BDMV)"},
		{Wait{Every: true}, r("[BDMV] Show Season 4"), ""},
		{Wait{Every: true}, some("[BDMV] Show Season 4 Vol.1", 0), "only volume 1"},
		{Wait{}, some("[X] Show S4 Vol 1-3 (BD)", 0), "only volumes 1-3"},
		{Wait{}, some("[X] Show S04E03 (BD)", 1), "only episode 3"},
		{Wait{}, some("[X] Show S04E01-E07 (BD)", 7), "only episodes 1-7"},
		{Wait{}, some("[X] Show S4 Part 1 (BD)", 0), "only part 1"},
		{Wait{}, some("[X] Show S4 (BD)", 5), "only 5 files"},
		{Wait{}, some("[X] Show S4 (BD)", 1), "only 1 file"},
		{Wait{}, some("[X] Show S4 (BD)", 0), "incomplete"},
		{fall, early, "released before the season ended"},
		{fall, late, "incomplete"},
		{fall, some("[X] Show S4 (BD)", 0), "incomplete"}, // nobody says when
		{Wait{}, r("Show.S04.1080p.WEB-DL-X"), "not a BD"},
		{Wait{Web: true}, r("Show.S04.1080p.WEB-DL-X"), ""},
		{Wait{Words: "dual"}, dual, ""},
		{Wait{Words: "dual hevc 1080p DB"}, dual, ""},
		{Wait{Words: "dual -hevc"}, dual, "has “hevc”"},
		{Wait{Words: "dual -DBD"}, dual, ""},
		{Wait{Words: "dual"}, best, "doesn't have “dual”"},
		{Wait{Words: "seadex mtbb"}, best, ""},
		{Wait{Words: "seadex"}, dual, "doesn't have “seadex”"},
		{Wait{Words: "pt-br"}, r("[WF] Show 4 [BD 1080p x265 OPUS][DUAL][PT-BR]"), ""},
		{Wait{Words: "-raw", Every: true}, raw, "has “raw”"},
		{Wait{Words: " - "}, dual, ""},
		{Wait{Words: "engl"}, r("[X] Show S4 [BD 1080p][English Dub]"), ""},
		{Wait{Words: "eng"}, r("[X] Show S4 [BD 1080p][English Dub]"), "doesn't have “eng”"}, // as short as it is, it would be in many words
	} {
		if got := c.wait.Why(c.r); got != c.want {
			t.Errorf("%q, wanted with %q (every=%v web=%v): %q, want %q", c.r.Title, c.wait.Words, c.wait.Every, c.wait.Web, got, c.want)
		}
	}
}

func TestDue(t *testing.T) {
	ago := func(d time.Duration) time.Time { return day0.Add(-d) }
	soon := anime(1, "A")
	soon.Year, soon.Month = 2027, 4
	for name, c := range map[string]struct {
		w    Wait
		want bool
	}{
		"never checked":              {Wait{}, true},
		"checked an hour ago":        {Wait{Checked: ago(time.Hour), Tried: ago(time.Hour)}, false},
		"checked in the morning":     {Wait{Checked: ago(7 * time.Hour), Tried: ago(7 * time.Hour)}, true},
		"no site answered just now":  {Wait{Tried: ago(10 * time.Minute)}, false},
		"no site answered before":    {Wait{Tried: ago(31 * time.Minute)}, true},
		"got":                        {Wait{State: Got}, false},
		"gone":                       {Wait{State: Gone}, false},
		"not out, checked today":     {Wait{Anime: soon, Checked: ago(7 * time.Hour), Tried: ago(7 * time.Hour)}, false},
		"not out, checked yesterday": {Wait{Anime: soon, Checked: ago(25 * time.Hour), Tried: ago(25 * time.Hour)}, true},
		"the clock was set back":     {Wait{Checked: ago(-90 * time.Hour), Tried: ago(-90 * time.Hour)}, true},
	} {
		if got := c.w.Due(day0); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestGotBy(t *testing.T) {
	s, _ := device(t)
	whole := Release{Key: "a", Target: "nyaa:https://nyaa.si/view/1", Also: "tosho:9", Title: "[DB] A [BD1080p]", Fit: All}
	part := Release{Key: "b", Target: "nyaa:https://nyaa.si/view/2", Title: "[R] A Vol 1 (BD)", Fit: Some}
	raw := Release{Key: "c", Target: "nyaa:https://nyaa.si/view/3", Title: "[H] A (BD)", Fit: All, Subs: NoSubs}
	add := func(id int64) {
		_, _, err := s.Add(Wait{Anime: anime(id, fmt.Sprint("A", id)), Found: []Release{whole, part, raw}, Checked: day0})
		must(t, err)
	}
	add(1)
	for _, targets := range [][]string{nil, {part.Target}, {raw.Target}, {whole.Target + "|A/01.mkv"}, {"Letra A/A"}} {
		if got, err := s.GotBy(targets); err != nil || len(got) != 0 {
			t.Errorf("%q brought %v (%v)", targets, got, err)
		}
	}
	if got, err := s.GotBy([]string{"Letra A/A", "tosho:9"}); err != nil || len(got) != 1 || got[0].Name() != "A1" {
		t.Errorf("%v %v", got, err)
	}
	if got := listed(t, s); !slices.Equal(got, []string{"A1 got"}) {
		t.Errorf("%q", got)
	}
	if got, err := s.GotBy([]string{whole.Target}); err != nil || len(got) != 0 {
		t.Errorf("twice: %v %v", got, err)
	}
}

// The same torrent can be written in many ways.
func TestGotByAnyNameOfTheTorrent(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	r := Release{Key: hash[:20], Target: "nyaa:https://nyaa.si/view/1", Also: "tosho:9", Title: "[DB] A [BD1080p]", Fit: All}
	for target, want := range map[string]bool{
		"nyaa:1":                                                 true,
		"https://nyaa.si/view/1":                                 true,
		"https://nyaa.si/view/1/torrent":                         true,
		"nyaa:https://nyaa.si/download/1.torrent":                true,
		"https://animetosho.net/view/9":                          true,
		"nyaa:https://nyaa.si/view/1 => BD/A":                    true,
		"magnet:?xt=urn:btih:" + strings.ToUpper(hash) + "&dn=A": true,
		"nyaa:" + hash:                                           true,
		"nyaa:11":                                                false,
		"nyaa:9":                                                 false,
		"tosho:1":                                                false,
		"https://sukebei.nyaa.si/view/1":                         false,
		"nyaa:https://nyaa.si/view/1|A/01.mkv":                   false,
		"nyaa:1|A/01.mkv":                                        false,
		"/home/me/1.torrent":                                     false,
		"1":                                                      false,
		"magnet:?xt=urn:btih:" + strings.Repeat("a", 40): false,
	} {
		s, _ := device(t)
		_, _, err := s.Add(Wait{Anime: anime(1, "A"), Found: []Release{r}, Checked: day0})
		must(t, err)
		if got, err := s.GotBy([]string{target}); err != nil || (len(got) == 1) != want {
			t.Errorf("%q: got %v (%v), want %v", target, got, err, want)
		}
	}
}

func TestMergeBetweenDevices(t *testing.T) {
	pc, pcNow := device(t)
	phone, phoneNow := device(t)
	sync := func() {
		t.Helper()
		a, err := pc.Export()
		must(t, err)
		b, err := phone.Export()
		must(t, err)
		both, err := Merge(a, b)
		must(t, err)
		other, err := Merge(b, a)
		if must(t, err); !bytes.Equal(both, other) {
			t.Fatalf("it depends on who comes first:\n%s\n%s", both, other)
		}
		if again, _ := Merge(both, a); !bytes.Equal(both, again) {
			t.Fatalf("merging again changes it:\n%s\n%s", both, again)
		}
		must(t, pc.Import(both))
		must(t, phone.Import(both))
		x, _ := pc.Export()
		y, _ := phone.Export()
		if !bytes.Equal(x, both) || !bytes.Equal(y, both) {
			t.Fatalf("they still differ:\n%s\n%s\n%s", both, x, y)
		}
	}
	if raw, err := pc.Export(); raw != nil || err != nil {
		t.Error("an empty list has something to tell")
	}
	found := []Release{{Key: "k1", Title: "[DB] A (BD)", Fit: All, First: day0}, {Key: "k2", Title: "[X] A (BD)", Fit: All, First: day0}}
	a, _, err := pc.Add(Wait{Anime: anime(1, "A"), Found: found, Checked: day0, Trouble: "x"})
	must(t, err)
	_, _, err = phone.Add(Wait{Anime: anime(2, "B")})
	must(t, err)
	sync()
	if got := listed(t, phone); !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("%q", got)
	}
	if list, _ := phone.List(); len(list[0].Found) != 0 || !list[0].Checked.IsZero() || list[0].Trouble != "" {
		t.Errorf("what the sites said went along: %+v", list[0])
	}
	if list, _ := pc.List(); len(list[0].Found) != 2 || list[0].Checked.IsZero() {
		t.Errorf("what the sites said was lost: %+v", list[0])
	}

	// What was seen on one is not new on the other.
	list, _ := pc.List()
	must(t, pc.Saw(list[:1]))
	before, _ := phone.Export()
	sync()
	after, _ := phone.Export()
	if n := Learned(before, after); n != 1 {
		t.Errorf("%d changed", n)
	}
	must(t, phone.update(func(l *stored) error { l.find(a.ID).Found = found; return nil }))
	if list, _ := phone.List(); len(list[0].New()) != 0 || len(list[0].Out()) != 2 {
		t.Errorf("new: %v", list[0].New())
	}

	// The last word counts, also when it is about something else.
	*pcNow, *phoneNow = pcNow.Add(time.Hour), phoneNow.Add(2*time.Hour)
	must(t, pc.Change(a.ID, func(w *Wait) { w.State = Gone }))
	must(t, phone.Change(a.ID, func(w *Wait) { w.Words = "dual" }))
	sync()
	if got := listed(t, pc); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("%q", got)
	}
	*pcNow = pcNow.Add(3 * time.Hour)
	must(t, pc.Change(a.ID, func(w *Wait) { w.State = Gone }))
	sync()
	if got := listed(t, phone); !slices.Equal(got, []string{"B"}) {
		t.Errorf("%q", got)
	}
	if n := Learned(before, nil); n != 0 {
		t.Errorf("%d", n)
	}
	if _, err := Merge([]byte("{"), nil); err == nil {
		t.Error("illegible, and merged")
	}

	// The newest of what AniList said, and the numbers either knows.
	must(t, pc.update(func(l *stored) error {
		w := l.find("anilist:1000002")
		w.AnimeAt, w.Anime.Episodes, w.Anime.AniDB = day0.Add(time.Hour), 24, 77
		return nil
	}))
	must(t, phone.update(func(l *stored) error { l.find("anilist:1000002").Anime.TVDB = 3; return nil }))
	sync()
	if list, _ := phone.List(); list[0].Anime.Episodes != 24 || list[0].Anime.AniDB != 77 || list[0].Anime.TVDB != 3 {
		t.Errorf("%+v", list[0].Anime)
	}
}

// What was taken off stays known on both sides, by little more than its
// numbers. A device that waits for it again has the rest.
func TestGoneIsKeptSmall(t *testing.T) {
	pc, pcNow := device(t)
	phone, _ := device(t)
	full := anime(1, "A")
	full.Others, full.Episodes, full.AniDB, full.First = []string{"A 2", "A 3"}, 12, 9, []string{"A 0"}
	w, _, err := pc.Add(Wait{Anime: full, AnimeAt: day0, Image: "x.jpg"})
	must(t, err)
	*pcNow = pcNow.Add(time.Hour)
	must(t, pc.Change(w.ID, func(w *Wait) { w.State = Gone }))
	gone, err := pc.Export()
	must(t, err)
	if strings.Contains(string(gone), "A 2") || strings.Contains(string(gone), "x.jpg") || !strings.Contains(string(gone), `"names": [`) {
		t.Errorf("%s", gone)
	}
	must(t, phone.Import(gone))
	if all, _ := phone.All(); len(all) != 1 || all[0].Name() != "A" || all[0].Anime.AniDB != 9 || len(listed(t, phone)) != 0 {
		t.Errorf("%+v", all)
	}
	*pcNow = pcNow.Add(time.Hour)
	_, added, err := pc.Add(Wait{Anime: full, AnimeAt: day0})
	if err != nil || !added {
		t.Fatal(added, err)
	}
	again, _ := pc.Export()
	for _, both := range [][2][]byte{{gone, again}, {again, gone}} {
		merged, err := Merge(both[0], both[1])
		if err != nil || !strings.Contains(string(merged), "A 3") || strings.Contains(string(merged), "gone") {
			t.Errorf("%s, err %v", merged, err)
		}
	}
}
