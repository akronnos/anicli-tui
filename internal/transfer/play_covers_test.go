package transfer_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/transfer"
)

// place has files where songs are played from.
type place struct {
	files map[string][]byte // a folder that has "!" can't be listed

	mu   sync.Mutex
	read []string // what was opened, by path
}

func (p *place) list(_ context.Context, dir string) (out []transfer.NearFile, err error) {
	for _, f := range slices.Sorted(func(yield func(string) bool) {
		for f := range p.files {
			if !yield(f) {
				return
			}
		}
	}) {
		rest, in := f, true
		if dir != "." {
			rest, in = strings.CutPrefix(f, dir+"/")
		}
		if rest == "!" && in {
			return nil, errors.New("can't be listed")
		}
		name, _, deeper := strings.Cut(rest, "/")
		if !in || slices.ContainsFunc(out, func(o transfer.NearFile) bool { return o.Name == name }) {
			continue
		}
		data := p.files[f]
		out = append(out, transfer.NearFile{Name: name, Dir: deeper, Size: int64(len(data)), Open: func(_ context.Context, most int64) (io.ReadCloser, error) {
			p.mu.Lock()
			p.read = append(p.read, f)
			p.mu.Unlock()
			if data == nil {
				return nil, errors.New("can't be read")
			}
			return io.NopCloser(strings.NewReader(string(data[:min(most, int64(len(data)))]))), nil
		}})
	}
	return out, nil
}

// find looks for the cover of a song in at.Dir.
func (p *place) find(t *testing.T, c *transfer.SongCovers, at transfer.SongAt) (covers []string, sure bool) {
	t.Helper()
	at.List = p.list
	p.read = nil
	sure, err := c.Find(t.Context(), at, func(pic []byte) { covers = append(covers, string(pic)) })
	if err != nil {
		t.Errorf("%s: %v", at.Dir, err)
	}
	return covers, sure
}

// playing gives the catalog to who looks for covers of songs, and has the
// store sell what sells says.
func playing(t *testing.T) *albumstest.Server {
	t.Helper()
	entries := rzEntries(t)
	if err := catalog.SaveCache(append(entries, another(entries, "Singles", "singles"))); err != nil {
		t.Fatal(err)
	}
	sells := maps.Clone(sells)
	sells["Zzyzx"] = []albumstest.Album{{Artist: "鈴木このみ", Title: "TVアニメ「Zzyzx」オープニングテーマ「Redo」 - EP", Songs: 5, Date: "2016-05"}}
	return albumstest.Serve(t, &albums.APIURL, sells)
}

const (
	redoSold = "TVアニメ「" + rzJP + "」オープニングテーマ「Redo」 - EP"
	ostSold  = "TVアニメ「" + rzJP + "」2nd season サウンドトラック"
	redo     = "[Nipponsei] " + rzName + " OP Single - Redo [Suzuki Konomi]"
	second   = "[Nipponsei] " + rzName + " 2nd Season Original Soundtrack"
	unknown  = "[Nipponsei] " + rzName + " 2nd Season Unknown Single - Nothing [Nobody Known]"
)

// redoSongs are those of an album that comes without a picture, in dir.
func redoSongs(files map[string][]byte, dir string) map[string][]byte {
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		files[path.Join(dir, "0"+n+".mp3")] = albumstest.MP3("TALB", "Redo", "TPE1", "Suzuki Konomi", "TYER", "2016")
	}
	return files
}

// The picture beside a song is its cover, and nobody is asked for another.
func TestSongsThatArePlayedTakeThePictureCloseBy(t *testing.T) {
	store := playing(t)
	pic := func(shade uint8) string { return string(picture(t, 300, 300, shade)) }
	wide := string(picture(t, 600, 300, 1))
	const dir = "home/Music/" + redo
	for name, c := range map[string]struct {
		dir      string
		pictures map[string]string
		want     string
		reads    int
	}{
		"its folder's":                 {dir, map[string]string{"cover.jpg": pic(1)}, pic(1), 1},
		"the front first":              {dir, map[string]string{"a.jpg": pic(1), "Back.jpg": pic(2), "z front.jpg": pic(3)}, pic(3), 1},
		"any but the back":             {dir, map[string]string{"back.jpg": pic(1), "CD.jpg": pic(2), "image.jpg": pic(3)}, pic(3), 1},
		"not two pages":                {dir, map[string]string{"cover.jpg": wide, "other.jpg": pic(2)}, pic(2), 2},
		"nor what is none":             {dir, map[string]string{"cover.jpg": "none", "other.jpg": pic(2)}, pic(2), 2},
		"its own before those of scan": {dir, map[string]string{"01.jpg": pic(1), "Scans/Front.jpg": pic(2)}, pic(1), 1},
		"scans":                        {dir, map[string]string{"Scans/01.jpg": pic(1), "Scans/Front.jpg": pic(2), "Scans/Back.jpg": pic(3)}, pic(2), 1},
		"scans, as its own is wide":    {dir, map[string]string{"cover.jpg": wide, "BK/Front.jpg": pic(2)}, pic(2), 2},
		"the album's":                  {dir + "/CD1", map[string]string{"../cover.jpg": pic(1), "../CD2/cover.jpg": pic(2)}, pic(1), 1},
		"the album's scans":            {dir + "/MP3/CD1", map[string]string{"../../Scans/Cover.jpg": pic(1), "../../../cover.jpg": pic(2)}, pic(1), 1},
	} {
		files := redoSongs(map[string][]byte{}, c.dir)
		for p, data := range c.pictures {
			files[path.Join(c.dir, p)] = []byte(data)
		}
		p := &place{files: files}
		got, sure := p.find(t, &transfer.SongCovers{}, transfer.SongAt{Dir: c.dir, Mixed: true})
		if !slices.Equal(got, []string{c.want}) || !sure || len(p.read) != c.reads {
			t.Errorf("%s: %d covers, sure %v; read %q", name, len(got), sure, p.read)
		}
	}
	if asked := store.Asked(); len(asked) > 0 {
		t.Errorf("asked the store %q", asked)
	}
}

// Without a picture close by, a song gets the cover of its album in the store,
// and that of its anime until the store has answered, wherever it is played
// from.
func TestSongsThatArePlayedGetTheCoverOfTheirAlbum(t *testing.T) {
	store := playing(t)
	const anime, second2 = "/rezero.jpg", "/39587.png"
	for name, c := range map[string]struct {
		at    transfer.SongAt
		files map[string][]byte
		want  []string // the last one is there in the end; those before may come first
		sure  bool
	}{
		"of the cloud":           {transfer.SongAt{Dir: "/" + rzOST + "/" + redo, Cloud: true}, nil, []string{anime, redoSold}, true},
		"of a container":         {transfer.SongAt{Dir: reZero + "/OST/" + redo, Over: "Backup/Letra R/" + reZero}, nil, []string{anime, redoSold}, true},
		"of a container that is": {transfer.SongAt{Dir: ".", Over: "Backup/Letra R/" + reZero + "/" + redo}, nil, []string{anime, redoSold}, true},
		"of a torrent":           {transfer.SongAt{Dir: "Re Zero kara Hajimeru Isekai Seikatsu OP Single - Redo [Suzuki Konomi]"}, nil, []string{anime, redoSold}, true},
		"of a release": {transfer.SongAt{
			Dir:  "[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban/[Group] " + rzName + " - Director's Cut [BDRip 1920x1080 HEVC FLAC]/Audio CDs/OP1 Single - Redo",
			Over: "Backup/Letra R/Re_Zero_Directors_Cut",
		}, nil, []string{anime, redoSold}, true},
		"of a release's season": {transfer.SongAt{Dir: "[Group] " + rzName + " 2nd Season [BD 1080p]/Audio CDs/ED Single - Nothing"}, map[string][]byte{
			"[Group] " + rzName + " 2nd Season [BD 1080p]/Audio CDs/ED Single - Nothing/01.mp3": albumstest.MP3("TALB", "Nothing", "TPE1", "Nobody Known", "TYER", "2020"),
		}, []string{second2}, false},
		"of one like another": {transfer.SongAt{Dir: "[Group] " + rzName + " [BD 1080p]/Audio CDs/Memento Single"}, map[string][]byte{
			"[Group] " + rzName + " [BD 1080p]/Audio CDs/Memento Single/01.mp3": albumstest.MP3("TALB", "Nothing", "TPE1", "Nobody Known", "TYER", "2020"),
		}, []string{anime}, false},
		"of no anime of the catalog": {transfer.SongAt{Dir: "/OSTs/Animes/Z/Zzyzx/Zzyzx OP Single - Redo [Suzuki Konomi]", Cloud: true}, nil, []string{"TVアニメ「Zzyzx」オープニングテーマ「Redo」 - EP"}, true},
		"of a torrent's extras":      {transfer.SongAt{Dir: "[Group] " + rzName + " [BD 1080p]/SP/CDs/[160525] Redo"}, nil, []string{anime, redoSold}, true},
		"downloaded":                 {transfer.SongAt{Dir: "/home/me/Anime/" + reZero + "/OST/" + redo, Mixed: true}, nil, []string{anime, redoSold}, true},
		"downloaded from the OST":    {transfer.SongAt{Dir: "/home/me/Anime/" + reZero + "/" + reZero + "/" + redo, Mixed: true}, nil, []string{anime, redoSold}, true},
		"on a remote":                {transfer.SongAt{Dir: "Songs/" + reZero + "/" + redo, Mixed: true}, nil, []string{anime, redoSold}, true},
		"one that nobody sells": {transfer.SongAt{Dir: "/" + rzOST + "/" + unknown, Cloud: true}, map[string][]byte{
			"/" + rzOST + "/" + unknown + "/01.mp3": albumstest.MP3("TALB", "Nothing", "TPE1", "Nobody Known", "TYER", "2020"),
		}, []string{second2}, false},
		"a disc of several": {transfer.SongAt{Dir: "/" + rzOST + "/" + second + "/CD2", Cloud: true}, map[string][]byte{
			"/" + rzOST + "/" + second + "/CD1/01.mp3": albumstest.MP3("TALB", second, "TPE1", "Suehiro Kenichirou", "TYER", "2020"),
			"/" + rzOST + "/" + second + "/CD1/02.mp3": nil,
			"/" + rzOST + "/" + second + "/CD2/01.mp3": albumstest.MP3("TALB", second, "TPE1", "Suehiro Kenichirou", "TYER", "2020"),
		}, []string{second2, ostSold}, true},
	} {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		entries := rzEntries(t)
		if err := catalog.SaveCache(append(entries, another(entries, "SP", "sp"), another(entries, "Memento", "memento"))); err != nil {
			t.Fatal(err)
		}
		if c.files == nil {
			c.files = redoSongs(map[string][]byte{}, c.at.Dir)
		}
		p, finder := &place{files: c.files}, &transfer.SongCovers{}
		store.Asked()
		got, sure := p.find(t, finder, c.at)
		if len(got) == 0 || got[len(got)-1] != c.want[len(c.want)-1] || len(got) > len(c.want) || sure != c.sure {
			t.Errorf("%s: covers %q, sure %v", name, got, sure)
		}
		asked := store.Asked()
		if len(asked) == 0 {
			t.Errorf("%s: the store wasn't asked", name)
		}
		// What the store said is known now, also if it was nothing.
		got, sure = p.find(t, finder, c.at)
		if asked := store.Asked(); len(asked) > 0 || len(got) == 0 || got[len(got)-1] != c.want[len(c.want)-1] || sure != c.sure {
			t.Errorf("%s, again: covers %q, sure %v; asked the store %q", name, got, sure, asked)
		}
	}
}

// Songs of a device, or of a remote, may be of anything. What isn't of an
// anime is nobody else's business.
func TestOtherSongsThatArePlayedGetNoCover(t *testing.T) {
	store := playing(t)
	for name, c := range map[string]struct {
		at    transfer.SongAt
		files map[string][]byte
		sure  bool
	}{
		"no anime":             {transfer.SongAt{Dir: "/home/me/Music/Somebody/Some Album", Mixed: true}, nil, false},
		"nearly one":           {transfer.SongAt{Dir: "/home/me/Music/" + rzName + " and more", Mixed: true}, nil, false},
		"called like one":      {transfer.SongAt{Dir: "/home/me/Music/Singles", Mixed: true}, nil, false},
		"far under one":        {transfer.SongAt{Dir: "/home/me/Re Zero stuff/more/OST/Some Album", Mixed: true}, nil, false},
		"on a remote":          {transfer.SongAt{Dir: "Music/Redo", Mixed: true}, nil, false},
		"the top of a torrent": {transfer.SongAt{Dir: "."}, nil, true},
		"dubs":                 {transfer.SongAt{Dir: reZero + "/Dub", Over: "Backup/Letra R/" + reZero}, map[string][]byte{reZero + "/Dub/01.mkv": nil, reZero + "/Dub/01.mp3": nil}, true},
	} {
		if c.files == nil {
			c.files = redoSongs(map[string][]byte{}, c.at.Dir)
		}
		p := &place{files: c.files}
		got, sure := p.find(t, &transfer.SongCovers{}, c.at)
		if len(got) > 0 || sure != c.sure {
			t.Errorf("%s: covers %q, sure %v", name, got, sure)
		}
	}
	if asked := store.Asked(); len(asked) > 0 {
		t.Errorf("asked the store %q", asked)
	}

	// Where videos are in a folder of songs, these are songs all the same.
	files := redoSongs(map[string][]byte{}, "OST/"+redo)
	files["OST/"+redo+"/PV.mkv"] = nil
	if got, _ := (&place{files: files}).find(t, &transfer.SongCovers{}, transfer.SongAt{Dir: "OST/" + redo, Over: "Backup/Letra R/" + reZero}); len(got) == 0 || got[len(got)-1] != redoSold {
		t.Errorf("beside a video: covers %q", got)
	}
}

// What goes wrong is no reason to believe that there is no cover.
func TestSongCoversThatFail(t *testing.T) {
	store := playing(t)
	finder := &transfer.SongCovers{}
	at := transfer.SongAt{Dir: "/" + rzOST + "/" + redo, Cloud: true}
	p := &place{files: redoSongs(map[string][]byte{}, at.Dir)}

	// The store refuses.
	store.Fail.Store(1)
	if got, sure := p.find(t, finder, at); !slices.Equal(got, []string{"/rezero.jpg"}) || sure {
		t.Errorf("without the store: covers %q, sure %v", got, sure)
	}
	if got, sure := p.find(t, finder, at); len(got) == 0 || got[len(got)-1] != redoSold || !sure {
		t.Errorf("once it answers: covers %q, sure %v", got, sure)
	}

	// Its picture can't be read: that of the album in the store will do.
	p.files[at.Dir+"/cover.jpg"] = nil
	if got, sure := p.find(t, finder, at); len(got) == 0 || got[len(got)-1] != redoSold || !sure {
		t.Errorf("with a picture that can't be read: covers %q, sure %v", got, sure)
	}

	// Its folder can't be listed, or nobody waits any more.
	at.List = p.list
	never := func(pic []byte) { t.Errorf("got a cover of %d bytes", len(pic)) }
	p.files[at.Dir+"/!"] = nil
	if sure, err := finder.Find(t.Context(), at, never); err == nil || sure {
		t.Errorf("a folder that can't be listed: sure %v, %v", sure, err)
	}
	delete(p.files, at.Dir+"/!")
	delete(p.files, at.Dir+"/cover.jpg")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if sure, err := finder.Find(ctx, at, never); err == nil || sure {
		t.Errorf("cancelled: sure %v, %v", sure, err)
	}
}

// Several albums are looked for at once, and share the catalog.
func TestSeveralSongsArePlayedAtOnce(t *testing.T) {
	playing(t)
	finder := &transfer.SongCovers{}
	var wg sync.WaitGroup
	for _, album := range []string{redo, second, unknown, redo, "[Nipponsei] " + rzName + " Original Soundtrack"} {
		wg.Go(func() {
			at := transfer.SongAt{Dir: "/" + rzOST + "/" + album, Cloud: true}
			at.List = (&place{files: redoSongs(map[string][]byte{}, at.Dir)}).list
			last := ""
			if _, err := finder.Find(t.Context(), at, func(pic []byte) { last = string(pic) }); err != nil || last == "" {
				t.Errorf("%s: cover %q, %v", album, last, err)
			}
		})
	}
	wg.Wait()
}
