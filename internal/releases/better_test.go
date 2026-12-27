package releases

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

const goodBD = "[X] A - %02d (BD 1080p HEVC FLAC).mkv"

// daysLater has SeaDex be asked again about everything.
func daysLater() {
	known := loadNumbered()
	for id, k := range known {
		k.At = time.Now().Add(-seaDexLasts - time.Hour)
		known[id] = k
	}
	keep(known)
}

// freshOf are the seasons with something new, and what that is.
func freshOf(ups []Upgrade) string {
	var out []string
	for _, up := range ups {
		line := up.Group.Name() + ":"
		for _, b := range up.To {
			if b.New {
				line += " " + b.Group
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, ", ")
}

func waitFor(id int64, title string, state State) Wait {
	w := Wait{Anime: Anime{MAL: id, AniList: seasonstest.AniList(id), Names: []string{title}}, State: state}
	w.ID = idOf(w.Anime)
	return w
}

func TestCheckBetter(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	store := New(filepath.Join(t.TempDir(), "releases.json"))
	var o owner
	has := func(id int64, title string, score int, how string) *mal.UserAnimeItem {
		it := o.has(id, title, "2015-03-30", score, 12, "[G] "+title+" - %02d "+how+".mkv")
		o.sized(700)
		return it
	}
	const poor, fine = "[BD 720p x265]", "[BD 1080p x265]"
	has(934, "Alpha", 5, poor)
	has(1889, "Bravo", 9, fine)
	has(2167, "Charlie", 3, poor)
	has(4181, "Delta", 8, poor)
	has(5680, "Echo", 7, poor)
	has(7791, "Foxtrot", 10, poor)
	has(14741, "Golf", 10, poor).ListStatus.Status = mal.StatusDropped
	must(t, store.update(func(l *stored) error {
		l.Waits = append(l.Waits, waitFor(4181, "Delta", Waiting), waitFor(5680, "Echo", Gone), waitFor(7791, "Foxtrot", Got))
		return nil
	}))
	check := func(s *Store, wantNews, wantNew string) *Upgrades {
		t.Helper()
		u, news, err := s.CheckBetter(t.Context(), o.report(), LookOptions{Password: lookPass})
		if err != nil {
			t.Fatal(err)
		}
		if a, b := freshOf(news), freshOf(u.News()); a != wantNews || b != wantNew {
			t.Fatalf("told of %q and marked %q, want %q and %q", a, b, wantNews, wantNew)
		}
		return u
	}

	// What is there at first is on the list, and isn't news.
	before := []seadex.Entry{
		recommended(934, torrent("*", "alpha", 12, 1500, goodBD)),
		recommended(1889, torrent("*", "bravo", 12, 1500, goodBD)),
		recommended(7791, torrent("*", "foxtrot", 12, 1500, goodBD)),
		recommended(14741, torrent("*", "golf", 12, 1500, goodBD)),
	}
	srv := seadextest.Serve(t, before...)
	if u := check(store, "", ""); len(u.List) != 2 {
		t.Fatalf("%d are listed", len(u.List))
	}

	// Then come one for each, and one that needs an account.
	after := []seadex.Entry{
		recommended(934, append(before[0].Releases, torrent("", "second", 12, 2500, goodBD), torrent("-*", "closed", 12, 2500, goodBD))...),
		recommended(1889, append(before[1].Releases, torrent("*", "other", 12, 1600, goodBD))...),
		recommended(2167, torrent("*", "charlie", 12, 1500, goodBD)),
		recommended(4181, torrent("*", "delta", 12, 1500, goodBD)),
		recommended(5680, torrent("*", "echo", 12, 1500, goodBD)),
		recommended(7791, append(before[2].Releases, torrent("", "small", 12, 300, "[X] A - %02d (BD 576p HEVC).mkv"), torrent("", "better", 12, 1500, goodBD))...),
		recommended(14741, append(before[3].Releases, torrent("", "more", 12, 1500, goodBD))...),
	}
	srv = seadextest.Serve(t, after...)
	if check(store, "", ""); len(srv.Asked()) != 0 {
		t.Error("asked again too soon")
	}
	daysLater()
	const news = "Foxtrot: better, Alpha: second, Charlie: charlie"
	u := check(store, news, news)
	if n := len(srv.Asked()); n != 1 {
		t.Errorf("asked %d times", n)
	}
	var order []string
	for _, up := range u.List {
		order = append(order, up.Group.Name()+" "+up.To[0].Group)
	}
	if want := []string{"Foxtrot better", "Alpha second", "Charlie charlie", "Delta delta", "Echo echo"}; !slices.Equal(order, want) {
		t.Errorf("the new ones come first: %q", order)
	}

	// It is told once, and stays new until it is seen.
	check(store, "", news)
	daysLater()
	check(store, "", news)
	srv.Fail(true)
	daysLater()
	if u, told, err := store.CheckBetter(t.Context(), o.report(), LookOptions{}); err == nil || len(told) != 0 || freshOf(u.News()) != news {
		t.Errorf("SeaDex is away: %v, told of %q", err, freshOf(told))
	}
	srv.Fail(false)
	// That it was told goes with the cache, that it was seen doesn't.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	u = check(store, news, news)

	// Who has what they waited for sees what is better than that.
	must(t, store.update(func(l *stored) error { l.find(waitFor(4181, "", Got).ID).State = Got; return nil }))
	const more = "Foxtrot: better, Delta: delta, Alpha: second, Charlie: charlie"
	u = check(store, "", more)

	// Another device that saw them tells this one.
	other := New(filepath.Join(t.TempDir(), "releases.json"))
	here, err := store.Export()
	must(t, err)
	must(t, other.Import(here))
	check(other, "", more)
	must(t, other.SawBetter(u))
	check(other, "", "")
	there, err := other.Export()
	must(t, err)
	if Learned(here, there) != 0 {
		t.Error("they were counted as if they were waited for")
	}
	must(t, store.Import(there))
	check(store, "", "")
	if both, _ := Merge(here, there); string(both) != string(there) {
		t.Errorf("one of them has it all, and they made\n%s", both)
	}

	must(t, store.SawBetter(u))
	if l, _, err := store.read(); err != nil || !slices.Equal(l.Better[934], []string{"https://nyaa.si/view/alpha", "https://nyaa.si/view/second"}) {
		t.Errorf("each is kept once: %q, %v", l.Better[934], err)
	}

	// What wasn't better when it came isn't news once the backup is worse.
	for i := range o.containers[1].Files {
		o.containers[1].Files[i].Path = strings.Replace(o.containers[1].Files[i].Path, "1080p", "720p", 1)
	}
	if u := check(store, "", ""); !slices.ContainsFunc(u.List, func(up Upgrade) bool { return up.Group.MALID == 1889 }) {
		t.Error("it isn't on the list either")
	}

	// A season that comes into the backup is only looked at.
	has(9617, "Kilo", 10, poor)
	srv = seadextest.Serve(t, append(after, recommended(9617, torrent("*", "kilo", 12, 1500, goodBD)))...)
	check(store, "", "")
	// Without anything known, there is only the error.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv.Fail(true)
	if u, told, err := store.CheckBetter(t.Context(), o.report(), LookOptions{}); err == nil || u != nil || told != nil {
		t.Errorf("SeaDex is away: %v, %v, %v", u, told, err)
	}
}

// AniList may not know a season yet. Nothing was looked at then.
func TestBetterWithoutANumber(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	seadextest.Serve(t)
	var o owner
	o.has(1, "Nobody Knows It", "2015-03-30", 0, 12, "[G] Nobody Knows It - %02d [BD 720p x265].mkv")
	store := New(filepath.Join(t.TempDir(), "releases.json"))
	if _, _, err := store.CheckBetter(t.Context(), o.report(), LookOptions{}); err != nil {
		t.Fatal(err)
	}
	if l, _, err := store.read(); err != nil || len(l.Better) != 0 {
		t.Errorf("%v, %v", l.Better, err)
	}
}

// Where the names don't tell, a file is read, but only for what is new.
func TestCheckBetterLooksInside(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	store := New(filepath.Join(t.TempDir(), "releases.json"))
	var o owner
	const avc, hevc = "V_MPEG4/ISO/AVC", "V_MPEGH/ISO/HEVC"
	has := func(id int64, title string, how []byte) *backup.Container {
		o.has(id, title, "2015-03-30", 0, 12, "[G] "+title+" - %02d [BD 1080p].mkv")
		return o.stored(t, 450, how)
	}
	has(934, "Alpha", releasestest.MKV(avc, 1080, 0))
	has(1889, "Bravo", releasestest.MKV(avc, 1080, 0))
	has(2167, "Charlie", releasestest.MKV(hevc, 1080, 0)) // it is fine
	bad := has(4181, "Delta", []byte("nothing that anyone can read"))
	var all []seadex.Entry
	for id, name := range map[int64]string{934: "alpha", 1889: "bravo", 2167: "charlie", 4181: "delta"} {
		all = append(all, recommended(id, torrent("*", name, 12, 1500, goodBD)))
	}
	seadextest.Serve(t, all...)
	var read []string
	check := func(pass, want string) *Upgrades {
		t.Helper()
		read = nil
		u, news, err := store.CheckBetter(t.Context(), o.report(), LookOptions{Password: pass, On: func(done, total int) { read = append(read, "x") }})
		if err != nil || freshOf(news) != want {
			t.Fatalf("told of %q, want %q, %v", freshOf(news), want, err)
		}
		return u
	}
	if u := check(lookPass, ""); u.Unsure() != 4 || len(read) != 0 {
		t.Fatalf("%d unsure, %d read, for nothing new", u.Unsure(), len(read))
	}
	for i, e := range all {
		if e.AniList != seasonstest.AniList(1889) {
			all[i].Releases = append(e.Releases, torrent("", "new "+e.Releases[0].Group, 12, 1600, goodBD))
		}
	}
	seadextest.Serve(t, all...)
	daysLater()
	if u := check("", ""); u.Unsure() != 4 || len(read) != 0 { // it can't be known
		t.Fatalf("%d unsure, %d read, without the password", u.Unsure(), len(read))
	}
	// Nobody told of it, but it isn't sudden any more: it is marked.
	if u := check(lookPass, ""); u.Unsure() != 2 || len(read) != 3 || freshOf(u.News()) != "Alpha: new alpha" {
		t.Fatalf("%d unsure, %d read, new %q", u.Unsure(), len(read), freshOf(u.News()))
	}
	l, _, err := store.read()
	must(t, err)
	if n := []int{len(l.Better[934]), len(l.Better[1889]), len(l.Better[2167]), len(l.Better[4181])}; !slices.Equal(n, []int{1, 1, 2, 1}) {
		t.Errorf("%d are no news", n)
	}

	// Once it can be read, it is told what it means.
	*bad = *o.stored(t, 450, releasestest.MKV(avc, 1080, 0))
	for i, e := range all {
		if e.AniList == seasonstest.AniList(4181) {
			all[i].Releases = append(all[i].Releases, torrent("", "newest", 12, 1600, goodBD))
		}
	}
	seadextest.Serve(t, all...)
	daysLater()
	if check(lookPass, "Delta: new delta newest"); len(read) != 1 {
		t.Errorf("%d read", len(read))
	}
}
