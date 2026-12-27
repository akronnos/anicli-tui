// Package watch keeps what was watched: which episodes, how far, and which
// anime are being followed, from what the players read (see Store.Hook).
package watch

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/tally"
)

// Episode is what is known of one episode file that was played, or marked as
// watched.
type Episode struct {
	Anime       string    `json:"anime"`            // the anime's folder
	Rel         string    `json:"rel"`              // path inside it
	Season      int       `json:"season,omitempty"` // 0 = not stated
	Number      string    `json:"ep,omitempty"`     // "5", "13.5"; "" = none
	Kind        string    `json:"kind,omitempty"`   // "" for a regular episode, else "ova", "sp", "movie", "ncop"...
	Target      string    `json:"target"`           // where it was played from, or is
	Dir         string    `json:"dir,omitempty"`    // the folder it is in, as a target
	Size        int64     `json:"size,omitempty"`
	Duration    float64   `json:"duration,omitempty"` // seconds; 0 = unknown
	Position    float64   `json:"position,omitempty"` // seconds watched up to (estimated)
	Seen        float64   `json:"seen,omitempty"`     // seconds of playback seen, every time together
	Watched     bool      `json:"watched,omitempty"`  // WatchedAt is after UnwatchedAt
	At          time.Time `json:"at"`                 // when it was played last, or its place among those played; zero: nothing to tell
	WatchedAt   time.Time `json:"watched_at,omitzero"`
	UnwatchedAt time.Time `json:"unwatched_at,omitzero"` // when the user said it wasn't watched
	MAL         string    `json:"mal,omitempty"`         // MALDone or MALSkipped, once MAL was dealt with
}

// What was done about an episode on MyAnimeList.
const (
	MALDone    = "done"
	MALSkipped = "skip"
)

func (e Episode) key() string { return strings.ToLower(e.Anime + "\x00" + e.Rel) }

// stamp is when something was last learned of e.
func (e Episode) stamp() time.Time { return latest(e.At, latest(e.WatchedAt, e.UnwatchedAt)) }

// Name is the episode's file name.
func (e Episode) Name() string { return path.Base(e.Rel) }

// Num is the episode's number, when it is a whole one.
func (e Episode) Num() (int, bool) {
	n, err := strconv.Atoi(e.Number)
	return n, err == nil && e.Kind == ""
}

// Progress is how much of it was watched, from 0 to 1 (0 = unknown).
func (e Episode) Progress() float64 {
	if e.Watched {
		return 1
	}
	if e.Duration <= 0 {
		return 0
	}
	return min(1, e.Position/e.Duration)
}

// Event is something worth telling while it happens.
type Event struct {
	Finished bool // the episode was watched to its end; else it began to be played
	Episode  Episode
}

// Store keeps the episodes played, in a file that other processes (the TUI,
// `anicli library`, `anicli play`) may write too.
type Store struct {
	path      string
	folders   func() []string // of the anime there are (the catalog's)
	downloads func() string   // the folder downloads go to (nil = none)
	now       func() time.Time
	after     func(time.Duration, func()) // runs a func later (time.AfterFunc)

	flushMu sync.Mutex // one flush at a time

	mu      sync.Mutex
	eps     map[string]*Episode
	hidden  map[string]time.Time // anime (lower case) taken out of "Continue watching", and when
	read    time.Time            // modification time of the file when last read
	looked  time.Time            // when Watched last saw whether it changed
	dirty   bool
	pending *time.Timer
	views   map[string]*viewing // by target
	known   map[string]string   // folded name of an anime on Anitsu → its folder
	knownAt time.Time
	changes chan Event

	// For the statistics, which are told as the file is written: what was
	// played since the last time, and how many episodes to their end.
	statistics func(played time.Duration, ended int) error // nil = none
	played     time.Duration
	ended      int
}

// maxEpisodes bounds the file: the ones played longest ago go first.
const maxEpisodes = 5000

// Open opens the store of this device. Each part of the app that plays
// (the TUI, `anicli library`, `anicli play`) has one: what they write to it
// is merged.
func Open() *Store {
	s := New(filepath.Join(config.DataDir(), "watch.json"), catalogFolders)
	s.downloads = func() string {
		set, err := config.Load()
		if err != nil {
			return ""
		}
		return paths.ExpandLocalPath(set.DownloadDir)
	}
	s.statistics = func(played time.Duration, ended int) error {
		return tally.Open().Add(tally.Day{SeenMs: played.Milliseconds(), Episodes: int64(ended)})
	}
	return s
}

func catalogFolders() []string {
	entries, _ := catalog.LoadCache(0)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Folder()
	}
	return out
}

// New opens the store kept at file; folders lists those of the anime there
// are on Anitsu, by path or only by name, to tell an episode's anime (nil =
// none).
func New(file string, folders func() []string) *Store {
	if folders == nil {
		folders = func() []string { return nil }
	}
	return &Store{
		path:    file,
		folders: folders,
		now:     time.Now,
		after:   func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		eps:     make(map[string]*Episode),
		hidden:  make(map[string]time.Time),
		views:   make(map[string]*viewing),
		changes: make(chan Event, 32),
	}
}

// Changes tells of episodes as they begin and end. Events nobody takes in
// time are dropped.
func (s *Store) Changes() <-chan Event { return s.changes }

func (s *Store) tell(ev Event) {
	select {
	case s.changes <- ev:
	default:
	}
}

// Episodes returns every episode played or marked, the last first.
func (s *Store) Episodes() []Episode {
	s.reload()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Episode, 0, len(s.eps))
	for _, e := range s.eps {
		if !e.At.IsZero() {
			out = append(out, *e)
		}
	}
	slices.SortFunc(out, newestFirst)
	return out
}

func newestFirst(a, b Episode) int {
	return cmp.Or(b.At.Compare(a.At), strings.Compare(a.key(), b.key()))
}

// Continue is an anime being watched.
type Continue struct {
	Anime   string
	Last    Episode // the episode played last, where this device has it
	Watched int     // episodes of it watched to the end
	Away    bool    // this device doesn't have it: Last is where it was played
}

// Next reports whether what comes next is the episode after Last, which was
// watched; else it is Last.
func (c Continue) Next() bool { return c.Last.Watched }

// Continuing lists the anime being watched, the one played last first, each
// from where this device can go on.
func (s *Store) Continuing() []Continue {
	by := make(map[string]*Continue)
	var order []string
	for _, e := range s.Episodes() {
		k := strings.ToLower(e.Anime)
		c := by[k]
		if c == nil {
			s.mu.Lock()
			hidden := s.hidden[k]
			s.mu.Unlock()
			if !e.At.After(hidden) {
				by[k] = &Continue{} // taken out, and not played since
				continue
			}
			c = &Continue{Anime: e.Anime, Last: e}
			by[k] = c
			order = append(order, k)
		}
		if e.Watched {
			c.Watched++
		}
	}
	out := make([]Continue, len(order))
	for i, k := range order {
		out[i] = *by[k]
		last, found := s.here(out[i].Last)
		out[i].Last, out[i].Away = last, !found
	}
	return out
}

// Pending lists the episodes watched to the end that MAL wasn't told of.
func (s *Store) Pending() []Episode {
	var out []Episode
	for _, e := range s.Episodes() {
		if _, ok := e.Num(); ok && e.Watched && e.MAL == "" {
			out = append(out, e)
		}
	}
	return out
}

// SetMAL records what was done on MAL about the episodes of anime that
// match, which keep is asked about.
func (s *Store) SetMAL(anime string, match func(Episode) bool, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.eps {
		if strings.EqualFold(e.Anime, anime) && e.Watched && e.MAL == "" && match(*e) {
			e.MAL = state
			s.dirty = true
		}
	}
	s.flushSoon(0)
}

// Put records e as it is, over what was known of it.
func (s *Store) Put(e Episode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.At.IsZero() {
		e.At = s.now()
	}
	if e.Watched && e.WatchedAt.IsZero() {
		e.WatchedAt = e.At
	}
	cur := s.eps[e.key()]
	if cur == nil {
		cur = &Episode{}
		s.eps[e.key()] = cur
	}
	*cur = e
	s.dirty = true
	s.flushSoon(0)
}

// Hide takes anime out of "Continue watching" until one of its episodes is played.
func (s *Store) Hide(anime string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hidden[strings.ToLower(anime)] = s.now()
	s.dirty = true
	s.flushSoon(0)
}

// --- The file ---

type stored struct {
	Episodes []Episode            `json:"episodes"`
	Hidden   map[string]time.Time `json:"hidden,omitempty"`
}

// flushSoon has what changed written after d. Called with s.mu held.
func (s *Store) flushSoon(d time.Duration) {
	if s.pending != nil {
		if d > 0 {
			return // one is coming already
		}
		s.pending.Stop()
	}
	s.pending = time.AfterFunc(d, func() { _ = s.Flush() })
}

// Flush writes what changed.
func (s *Store) Flush() error {
	if s == nil {
		return nil
	}
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	s.pending = nil
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	s.dirty = false
	s.mu.Unlock()

	// One process at a time reads what the others wrote and writes it all.
	var lock *filelock.Lock
	for range 40 {
		lk, held, err := filelock.Try(s.path + ".lock")
		if err != nil || held {
			lock = lk
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if lock != nil {
		defer lock.Release()
	}
	s.reload() // what the others wrote meanwhile
	s.mu.Lock()
	data, err := s.encode()
	s.mu.Unlock()
	var written time.Time
	if err == nil {
		written, err = writeFile(s.path, data)
	}
	s.mu.Lock()
	if err != nil {
		s.dirty = true
		s.mu.Unlock()
		return err
	}
	s.read = written
	played, ended := s.played, s.ended
	s.played, s.ended = 0, 0
	s.mu.Unlock()
	if s.statistics != nil && s.statistics(played, ended) != nil { // next time
		s.mu.Lock()
		s.played, s.ended = s.played+played, s.ended+ended
		s.mu.Unlock()
	}
	return nil
}

// encode gives what the file has: always the same for what is known. Called
// with s.mu held.
func (s *Store) encode() ([]byte, error) {
	out := stored{Hidden: s.hidden}
	for _, e := range s.eps {
		out.Episodes = append(out.Episodes, *e)
	}
	slices.SortFunc(out.Episodes, func(a, b Episode) int {
		return cmp.Or(b.stamp().Compare(a.stamp()), strings.Compare(a.key(), b.key()))
	})
	if len(out.Episodes) > maxEpisodes {
		for _, e := range out.Episodes[maxEpisodes:] {
			delete(s.eps, e.key())
		}
		out.Episodes = out.Episodes[:maxEpisodes]
	}
	return json.MarshalIndent(out, "", " ")
}

// writeFile replaces the file at p with data, and says when it was written.
func writeFile(p string, data []byte) (time.Time, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return time.Time{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".watch-*.json")
	if err != nil {
		return time.Time{}, err
	}
	_, err = tmp.Write(data)
	var fi os.FileInfo
	if err == nil {
		fi, err = tmp.Stat() // a rename keeps it
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return time.Time{}, err
	}
	return fi.ModTime(), nil
}

// reload takes in what another process wrote since the file was last read.
func (s *Store) reload() {
	fi, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.Lock()
	same := fi.ModTime().Equal(s.read)
	s.mu.Unlock()
	if same {
		return
	}
	data, err := os.ReadFile(s.path)
	var in stored
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return // half written: next time
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = fi.ModTime()
	s.takeIn(in)
}

// takeIn adds what another process or device knows. Called with s.mu held.
func (s *Store) takeIn(in stored) {
	for _, e := range in.Episodes {
		s.absorb(e)
	}
	for k, at := range in.Hidden {
		if at.After(s.hidden[k]) {
			s.hidden[k] = at
		}
	}
}

// absorb merges e, as another process saw it, into what is known: what was
// learned last wins, whether it was watched too. MAL stays told, until the
// user says that it wasn't watched. Called with s.mu held.
func (s *Store) absorb(e Episode) {
	if e.Watched && e.WatchedAt.IsZero() {
		e.WatchedAt = e.At
	}
	k := e.key()
	cur, ok := s.eps[k]
	if !ok {
		s.eps[k] = &e
		return
	}
	merged := *cur
	if cmp.Or(e.stamp().Compare(cur.stamp()), cmp.Compare(e.Seen, cur.Seen), cmp.Compare(e.Position, cur.Position), strings.Compare(e.Target, cur.Target)) > 0 {
		merged = e // of two learned at once, both sides keep the same
	}
	merged.WatchedAt = latest(cur.WatchedAt, e.WatchedAt)
	merged.UnwatchedAt = latest(cur.UnwatchedAt, e.UnwatchedAt)
	merged.Watched = merged.WatchedAt.After(merged.UnwatchedAt)
	if cmp.Or(e.UnwatchedAt.Compare(cur.UnwatchedAt), malRank(e.MAL)-malRank(cur.MAL)) > 0 {
		merged.MAL = e.MAL
	} else {
		merged.MAL = cur.MAL
	}
	*cur = merged
}

func malRank(state string) int {
	switch state {
	case MALDone:
		return 2
	case MALSkipped:
		return 1
	}
	return 0
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
