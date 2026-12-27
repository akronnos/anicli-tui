// Package releases keeps a list of the releases the user waits for (the BD of
// a season, or of a film) and asks AnimeTosho and Nyaa whether they came out.
// Which season a torrent is of, and whether it has all of it, is told by its
// title (title.go, judge.go) and by the number AnimeTosho files it under.
package releases

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// State is what became of something that was waited for.
type State string

const (
	Waiting State = ""
	Got     State = "got"  // the user has it: nobody asks about it any more
	Gone    State = "gone" // taken off the list, or never wanted: it isn't suggested again
)

// Wait is an anime whose release is waited for.
type Wait struct {
	ID      string    `json:"id"`
	Anime   Anime     `json:"anime"`
	AnimeAt time.Time `json:"anime_at,omitzero"` // when AniList said so
	Image   string    `json:"image,omitempty"`

	// What the user wants, as they said last, at At.
	At    time.Time `json:"at"`
	State State     `json:"state,omitempty"`
	Web   bool      `json:"web,omitempty"`   // the whole of it from the web will do, too
	Every bool      `json:"every,omitempty"` // and so will discs, and what has no subtitles or those of other languages
	Words string    `json:"words,omitempty"` // what titles must have, or must not: "dual -remux"
	Added time.Time `json:"added"`

	Seen []string `json:"seen,omitempty"` // the releases the user was shown, by their keys

	// What the sites said, which each device asks by itself.
	Found   []Release `json:"found,omitempty"`
	Checked time.Time `json:"checked,omitzero"` // when one of them answered last
	Tried   time.Time `json:"tried,omitzero"`   // when they were asked last
	Trouble string    `json:"trouble,omitempty"`
	IDsAt   time.Time `json:"ids_at,omitzero"` // when the anime's numbers were asked for
}

// Name is what the anime is called.
func (w Wait) Name() string {
	if len(w.Anime.Names) == 0 {
		return w.ID
	}
	return w.Anime.Names[0]
}

// Out are the releases found that are what the user waits for, the best
// first (see Release.better).
func (w Wait) Out() []Release {
	return slices.DeleteFunc(slices.Clone(w.Found), func(r Release) bool { return w.Why(r) != "" })
}

// New are those of Out that the user wasn't shown yet, while they wait.
func (w Wait) New() []Release {
	if w.State != Waiting {
		return nil
	}
	return slices.DeleteFunc(w.Out(), func(r Release) bool { return slices.Contains(w.Seen, r.Key) })
}

// tidy leaves out what isn't of use any more, and puts the rest in order.
func (w *Wait) tidy() {
	if w.State != Waiting {
		w.Seen, w.Trouble = nil, ""
		if w.State == Gone { // it is kept for good, so only what tells which one it is
			a := w.Anime
			w.Anime = Anime{MAL: a.MAL, AniList: a.AniList, AniDB: a.AniDB, TVDB: a.TVDB, Names: a.Names[:min(1, len(a.Names))]}
			w.AnimeAt, w.Image, w.Found = time.Time{}, "", nil
		}
	}
	slices.Sort(w.Seen)
	w.Seen = slices.Compact(w.Seen)
	slices.SortStableFunc(w.Found, Release.better)
}

// Store is the list, in a file that other processes may change too.
type Store struct {
	path string
	now  func() time.Time
}

// Open is the list of this device.
func Open() *Store { return New(filepath.Join(config.DataDir(), "releases.json")) }

// New is the list kept at file.
func New(file string) *Store {
	return &Store{path: file, now: func() time.Time { return time.Now().UTC() }}
}

type stored struct {
	Waits []Wait `json:"waits"`
	// Better has, by the MAL number of each season of the backup that was held
	// against SeaDex, the releases there that aren't news to the user.
	Better map[int64][]string `json:"better,omitempty"`
}

func decode(data []byte) (in stored, err error) {
	if len(data) > 0 {
		if err = json.Unmarshal(data, &in); err != nil {
			err = i18n.Errorf("the list of releases can't be read: %w", err)
		}
	}
	return in, err
}

// encode gives the same for the same list, whatever order it is in.
func (l *stored) encode() ([]byte, error) {
	for i := range l.Waits {
		l.Waits[i].tidy()
	}
	slices.SortFunc(l.Waits, func(a, b Wait) int { return strings.Compare(a.ID, b.ID) })
	for id, keys := range l.Better {
		slices.Sort(keys)
		l.Better[id] = slices.Compact(keys)
	}
	return json.MarshalIndent(l, "", " ")
}

func (l *stored) find(id string) *Wait {
	for i := range l.Waits {
		if l.Waits[i].ID == id {
			return &l.Waits[i]
		}
	}
	return nil
}

func (s *Store) read() (stored, []byte, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return stored{}, nil, err
	}
	in, err := decode(data)
	return in, data, err
}

// update changes the file, one process at a time.
func (s *Store) update(change func(l *stored) error) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	for range 60 {
		lock, held, err := filelock.Try(s.path + ".lock")
		if held {
			defer lock.Release()
		}
		if held || err != nil { // without locks here, the file is still written whole
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	l, before, err := s.read()
	if err != nil {
		return err
	}
	if err := change(&l); err != nil {
		return err
	}
	after, err := l.encode()
	if err != nil || bytes.Equal(before, after) || before == nil && len(l.Waits)+len(l.Better) == 0 {
		return err
	}
	return config.WriteFileSecure(s.path, after)
}

// All is everything that the user decided about, also what they don't want.
func (s *Store) All() ([]Wait, error) {
	l, _, err := s.read()
	return l.Waits, err
}

// List is what is waited for, and then what the user got: first what came
// out, the last found before the others, then what came out in part, and then
// the rest by name.
func (s *Store) List() ([]Wait, error) {
	l, _, err := s.read()
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(l.Waits, func(w Wait) bool { return w.State == Gone })
	type place struct {
		rank int
		at   time.Time
	}
	places := make(map[string]place, len(out))
	for i := range out {
		out[i].tidy()
		w := out[i]
		p := place{rank: 2}
		switch rs := w.Out(); {
		case w.State == Got:
			p = place{3, w.At}
		case len(rs) > 0:
			p.rank = 0
			for _, r := range rs {
				if r.First.After(p.at) {
					p.at = r.First
				}
			}
		case len(w.Found) > 0:
			p.rank = 1
		}
		places[w.ID] = p
	}
	slices.SortStableFunc(out, func(a, b Wait) int {
		x, y := places[a.ID], places[b.ID]
		return cmp.Or(cmp.Compare(x.rank, y.rank), y.at.Compare(x.at), strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name())), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

// idOf names an anime in the list. AniList has nearly all, and before the
// others.
func idOf(a Anime) string {
	if a.AniList != 0 {
		return "anilist:" + strconv.FormatInt(a.AniList, 10)
	}
	return "mal:" + strconv.FormatInt(a.MAL, 10)
}

// Add puts w on the list, or waits for it again. added is false when it was
// waited for already: nothing changes then.
func (s *Store) Add(w Wait) (_ Wait, added bool, err error) {
	if len(w.Anime.Names) == 0 || w.Anime.AniList == 0 && w.Anime.MAL == 0 {
		return w, false, i18n.Error("anime without a name or without a number on AniList")
	}
	w.ID = idOf(w.Anime)
	err = s.update(func(l *stored) error {
		cur := l.find(w.ID)
		if cur != nil && cur.State == Waiting {
			w = *cur
			return nil
		}
		added = true
		w.State, w.At, w.Added = Waiting, s.now(), s.now()
		if cur != nil {
			w.Found, w.Checked, w.Tried = nil, time.Time{}, time.Time{}
			*cur = w
			return nil
		}
		l.Waits = append(l.Waits, w)
		return nil
	})
	return w, added, err
}

// ErrNotListed is returned for what isn't on the list any more.
var ErrNotListed = i18n.Error("it isn't on the list of releases any more")

// Change records what the user wants of a wait: change sets State, Web,
// Every or Words.
func (s *Store) Change(id string, change func(w *Wait)) error {
	return s.update(func(l *stored) error {
		w := l.find(id)
		if w == nil || w.State == Gone {
			return ErrNotListed
		}
		was := w.said()
		change(w)
		if w.said() != was {
			if at := s.now(); at.After(w.At) {
				w.At = at
			} else {
				w.At = w.At.Add(time.Millisecond) // a clock that was set back
			}
			if w.State == Waiting && was.State != Waiting {
				w.Added = w.At
			}
			if w.Web != was.Web { // it takes another search
				w.Checked, w.Tried = time.Time{}, time.Time{}
			}
		}
		return nil
	})
}

// said is what the user decided about a wait.
type said struct {
	State      State
	Web, Every bool
	Words      string
}

func (w *Wait) said() said { return said{w.State, w.Web, w.Every, w.Words} }

// Saw records that the user was shown all that was found of those waits.
func (s *Store) Saw(waits []Wait) error {
	return s.update(func(l *stored) error {
		for _, shown := range waits {
			if w := l.find(shown.ID); w != nil && w.State == Waiting {
				for _, r := range shown.Found {
					w.Seen = append(w.Seen, r.Key)
				}
			}
		}
		return nil
	})
}

// GotBy marks as got what the releases that targets name bring, and returns
// that. Only a whole release counts, not some files of it, and only one that
// is what the user waits for.
func (s *Store) GotBy(targets []string) (got []Wait, err error) {
	var ids []string
	for _, t := range targets {
		if id := torrentID(t); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if list, err := s.List(); err != nil || !slices.ContainsFunc(list, func(w Wait) bool { return w.brought(ids) }) {
		return nil, err
	}
	err = s.update(func(l *stored) error {
		for i := range l.Waits {
			if w := &l.Waits[i]; w.brought(ids) {
				w.State, w.At = Got, s.now()
				got = append(got, *w)
			}
		}
		return nil
	})
	return got, err
}

func (w *Wait) brought(ids []string) bool {
	return w.State == Waiting && slices.ContainsFunc(w.Out(), func(r Release) bool {
		return slices.ContainsFunc([]string{torrentID(r.Target), torrentID(r.Also), r.Key}, func(id string) bool { return id != "" && slices.Contains(ids, id) })
	})
}

// A torrent of Nyaa by its number, page or file.
var reNyaaTorrent = regexp.MustCompile(`(?i)^(?:https?://[^/]+/(?:view|download)/)?(\d+)(?:/torrent|\.torrent)?/?$`)

// torrentID is the same for every way of writing a target that brings a whole
// torrent, "" for the others.
func torrentID(target string) string {
	pt := paths.ParseTarget(target)
	if pt.Kind != paths.TargetNyaa || pt.InnerPath != "" {
		return ""
	}
	src := pt.NyaaSource
	if m := reNyaaTorrent.FindStringSubmatch(src); m != nil && !strings.Contains(src, "sukebei") { // that one has its own numbers
		return "nyaa:" + m[1]
	}
	if _, hash, ok := strings.Cut(strings.ToLower(src), "urn:btih:"); ok {
		hash, _, _ = strings.Cut(hash, "&")
		return keyOf(hash)
	}
	if len(src) == 40 && strings.Trim(strings.ToLower(src), "0123456789abcdef") == "" {
		return keyOf(src)
	}
	return src
}

// keyOf shortens the hash that names a torrent: Release.Key.
func keyOf(hash string) string { return strings.ToLower(hash[:min(20, len(hash))]) }

// --- Between devices ---

// The app sync carries what the user decided from one device to the others:
// what is waited for, what isn't any more, and which releases they were
// shown, also of those better than what the backup has. What the sites said stays, as each device asks by itself.

// Export gives what this device knows, nil when there is nothing.
func (s *Store) Export() ([]byte, error) {
	l, _, err := s.read()
	if err != nil || len(l.Waits)+len(l.Better) == 0 {
		return nil, err
	}
	l.toShare()
	return l.encode()
}

func (l *stored) toShare() {
	for i := range l.Waits {
		w := &l.Waits[i]
		w.Found, w.Checked, w.Tried, w.Trouble, w.IDsAt = nil, time.Time{}, time.Time{}, "", time.Time{}
	}
}

// Import adds what another device knows, as its Export gave it.
func (s *Store) Import(data []byte) error {
	in, err := decode(data)
	if err != nil {
		return err
	}
	return s.update(func(l *stored) error {
		l.takeIn(in)
		return nil
	})
}

// Merge gives what two devices know together, whichever comes first.
func Merge(a, b []byte) ([]byte, error) {
	var both stored
	for _, data := range [][]byte{a, b} {
		in, err := decode(data)
		if err != nil {
			return nil, err
		}
		both.takeIn(in)
	}
	both.toShare()
	return both.encode()
}

func (l *stored) takeIn(in stored) {
	for _, w := range in.Waits {
		if cur := l.find(w.ID); cur != nil {
			cur.absorb(w)
		} else if w.ID != "" {
			l.Waits = append(l.Waits, w)
		}
	}
	for id, keys := range in.Better {
		l.know(id, keys...)
	}
}

// absorb merges in, as another device has it: what the user said last counts,
// and so does what AniList did.
func (w *Wait) absorb(in Wait) {
	if later(in.At, w.At, in.said(), w.said()) {
		w.At, w.State, w.Web, w.Every, w.Words, w.Added = in.At, in.State, in.Web, in.Every, in.Words, in.Added
	}
	anidb, tvdb := max(w.Anime.AniDB, in.Anime.AniDB), max(w.Anime.TVDB, in.Anime.TVDB)
	if later(in.AnimeAt, w.AnimeAt, in.Anime, w.Anime) {
		w.AnimeAt, w.Anime = in.AnimeAt, in.Anime
	}
	w.Anime.AniDB, w.Anime.TVDB = anidb, tvdb
	w.Image = max(w.Image, in.Image)
	w.Seen = append(w.Seen, in.Seen...)
}

// later reports whether a, said at x, counts and not b, said at y. Of two
// said at once, both sides have to take the same.
func later(x, y time.Time, a, b any) bool {
	if c := x.Compare(y); c != 0 {
		return c > 0
	}
	p, _ := json.Marshal(a)
	q, _ := json.Marshal(b)
	return bytes.Compare(p, q) > 0
}

// Learned counts the waits of which after tells something that before didn't.
func Learned(before, after []byte) int {
	in, _ := decode(before)
	n := 0
	out, _ := decode(after)
	for _, w := range out.Waits {
		if was := in.find(w.ID); was == nil && w.State != Gone || was != nil && (was.said() != w.said() || !slices.Equal(was.Seen, w.Seen)) {
			n++
		}
	}
	return n
}
