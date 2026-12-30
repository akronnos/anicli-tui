package releases

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/seadex"
)

// Release is a torrent that has what is waited for, or part of it.
type Release struct {
	Key     string    `json:"key"`            // tells it from others, the same on every site
	Target  string    `json:"target"`         // how the rest of anicli calls it
	Also    string    `json:"also,omitempty"` // and on the other site, when both have it
	Title   string    `json:"title"`
	Site    string    `json:"site"`
	Size    int64     `json:"size,omitempty"`
	Files   int       `json:"files,omitempty"` // 0: untold
	Seeders int       `json:"seeders,omitempty"`
	Date    time.Time `json:"date,omitzero"`
	SeaDex  bool      `json:"seadex,omitempty"` // it is on SeaDex
	// Says is what SeaDex says of it, when SeaDex itself was asked: AnimeTosho
	// only tells that it is there.
	Says  *seadex.Says `json:"seadex_says,omitempty"`
	Subs  Subs         `json:"subs,omitempty"`
	Sure  bool         `json:"sure,omitempty"` // AnimeTosho files it under this very anime
	Fit   Fit          `json:"fit"`
	First time.Time    `json:"first,omitzero"` // when it was found
}

// Subs tells which subtitles a release has, as far as the site says.
type Subs string

const (
	Readable Subs = "" // in English or Portuguese, or nobody says
	NoSubs   Subs = "raw"
	OtherSub Subs = "other"
)

// facts keeps what titles told: reading one takes many steps, and lists are
// drawn often.
var facts = struct {
	sync.Mutex
	of map[string]Title
}{of: make(map[string]Title)}

// Facts is what the release's title tells.
func (r Release) Facts() Title {
	facts.Lock()
	defer facts.Unlock()
	t, ok := facts.of[r.Title]
	if !ok {
		if len(facts.of) >= 5000 {
			clear(facts.of)
		}
		t = Read(r.Title)
		facts.of[r.Title] = t
	}
	return t
}

// better puts first what is whole, then what can be watched as it comes,
// then what SeaDex recommends, what has flaws last, and then what has more
// seeders.
func (r Release) better(b Release) int {
	watchable := func(r Release) bool { return r.Subs == Readable && !r.Facts().Disc }
	first := func(yes, other bool) int {
		switch {
		case yes == other:
			return 0
		case yes:
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(b.Fit, r.Fit), first(watchable(r), watchable(b)), cmp.Compare(r.place(), b.place()),
		cmp.Compare(b.Seeders, r.Seeders), b.Date.Compare(r.Date), strings.Compare(r.Key, b.Key))
}

// place is where it goes by what SeaDex says of it: its best, others that it has,
// those that it doesn't, and what it warns of.
func (r Release) place() int {
	switch {
	case r.Says != nil && r.Says.Flawed():
		return 3
	case r.Says != nil:
		return r.Says.Place()
	case r.SeaDex:
		return 1
	}
	return 2
}

// Why tells why a release isn't what the user waits for, "" when it is.
func (w Wait) Why(r Release) string {
	t := r.Facts()
	switch {
	case r.Says != nil && r.Says.Incomplete():
		return i18n.T("incomplete")
	case r.Fit != All:
		if why := t.part(r.Files); why != "" {
			return why
		}
		if !r.Date.IsZero() && r.Date.Before(w.Anime.ended()) {
			return i18n.T("released before the season ended")
		}
		return i18n.T("incomplete")
	case t.Source != BD && !w.Web:
		return i18n.T("not a BD")
	case w.Every:
	case t.Disc:
		return i18n.T("disc (BDMV)")
	case r.Subs == NoSubs:
		return i18n.T("no subtitles")
	case r.Subs == OtherSub:
		return i18n.T("subtitles in another language")
	}
	for _, word := range strings.Fields(w.Words) {
		not := strings.HasPrefix(word, "-")
		if word = strings.TrimPrefix(word, "-"); word != "" && r.has(word) == not {
			if not {
				return i18n.F("has “%s”", word)
			}
			return i18n.F("doesn't have “%s”", word)
		}
	}
	return ""
}

// part says what a release has, when it isn't all, "" when it doesn't tell.
func (t Title) part(files int) string {
	of := func(one, many string, s span) string {
		if s.count() == 1 {
			return i18n.F("only %s %d", one, s.from)
		}
		return i18n.F("only %s %d-%d", many, s.from, s.to)
	}
	switch {
	case !t.volumes.none():
		return of(i18n.T("volume##only"), i18n.T("volumes##only"), t.volumes)
	case !t.episodes.none():
		return of(i18n.T("episode##only"), i18n.T("episodes##only"), t.episodes)
	case len(t.parts) == 1:
		return i18n.F("only part %d", t.parts[0])
	case files == 1:
		return i18n.T("only 1 file")
	case files > 1:
		return i18n.F("only %d files", files)
	}
	return ""
}

// has reports whether a release has what a word names: how it was made, in
// any of the ways that is written, or else that word in its title.
func (r Release) has(word string) bool {
	t := r.Facts()
	word = catalog.Normalize(word)
	switch word {
	case "bd", "bluray", "bdrip":
		return t.Source == BD
	case "web", "webdl", "webrip":
		return t.Source == Web
	case "remux":
		return t.Remux
	case "bdmv", "disco":
		return t.Disc
	case "dual", "dualaudio", "multi", "multiaudio":
		return t.Dual || r.Says != nil && r.Says.Dual
	case "ptbr", "br", "portugues", "portuguese":
		return t.Portuguese
	case "hevc", "h265", "x265", "265":
		return t.Codec == "HEVC"
	case "avc", "h264", "x264", "264":
		return t.Codec == "AVC"
	case "av1":
		return t.Codec == "AV1"
	case "4k", "2160p", "2160":
		return t.Height == 2160
	case "1080p", "1080":
		return t.Height == 1080
	case "720p", "720":
		return t.Height == 720
	case "raw", "raws":
		return r.Subs == NoSubs
	case "seadex":
		return r.SeaDex
	}
	return slices.ContainsFunc(wordsOf(r.Title), func(w string) bool {
		return w == word || utf8.RuneCountInString(word) >= 4 && strings.HasPrefix(w, word)
	})
}

// Label names what the title tells of how the release was made: "BD remux
// 1080p HEVC dual PT-BR".
func (t Title) Label() string {
	var out []string
	add := func(yes bool, s string) {
		if yes {
			out = append(out, s)
		}
	}
	switch t.Source {
	case BD:
		add(true, "BD")
	case Web:
		add(true, "WEB")
	case DVD:
		add(true, "DVD")
	case TV:
		add(true, "TV")
	}
	add(t.Disc, i18n.T("disc##label"))
	add(t.Remux, "remux")
	add(t.Height > 0, fmt.Sprintf("%dp", t.Height))
	add(t.Codec != "", t.Codec)
	add(t.Dual, "dual")
	add(t.Portuguese, "PT-BR")
	return strings.Join(out, " ")
}

// Group is who made the release, "" when its title doesn't say.
func (t Title) Group() string { return t.group }
