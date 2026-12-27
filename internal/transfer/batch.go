package transfer

import (
	"path/filepath"
	"sync"
	"syscall"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// Shrink is how large the videos that a transfer re-encodes come out next to
// their originals. Nobody knows that before, but those of one transfer are
// alike: the first ones tell about the rest.
type Shrink struct {
	mu      sync.Mutex
	in, out int64
}

// Add takes in a video of in bytes that came out with out.
func (s *Shrink) Add(in, out int64) {
	if s == nil || in <= 0 || out <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.in, s.out = s.in+in, s.out+out
}

// Expect is about how large videos of n bytes come out, or 0 if none did yet.
func (s *Shrink) Expect(n int64) int64 {
	in, out := s.sofar()
	if in == 0 {
		return 0
	}
	return int64(float64(n) * float64(out) / float64(in))
}

// Least is what they take in any case: less than half of what is expected
// would be a surprise.
func (s *Shrink) Least(n int64) int64 { return s.Expect(n) / 2 }

func (s *Shrink) sofar() (in, out int64) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.in, s.out
}

// WatchRest is o for the videos that a transfer re-encodes into dir, one after
// the other: while one is made, t warns if all that is left may not fit. left
// tells how many bytes that is, of videos to re-encode, that one included, and
// of other files.
func (o ReencodeOptions) WatchRest(dir string, t *Tracker, left func() (videos, others int64)) ReencodeOptions {
	if o.Shrink == nil {
		o.Shrink = new(Shrink)
	}
	o.look = func(of, size int64, share float64) error {
		videos, others := left()
		b := Batch{Dir: dir, Final: true, share: share, size: size}
		b.in, b.out = o.Shrink.sofar()
		b.todo = []Making{{Of: of}, {Of: max(0, videos-of)}, {Beside: others, Stays: true}}
		sure, why := false, ""
		if b.ratio() > 0 {
			sure, why = b.verdict(RoomAt(dir))
		}
		switch {
		case why == "":
		case sure:
			why = i18n.F("not everything fits%s", why)
		default:
			why = i18n.F("maybe not everything fits%s", why)
		}
		t.Caution(why)
		return nil
	}
	return o
}

// Making is a file of a Batch, or one that isn't made but takes of its disk
// all the same: Of is 0 then.
type Making struct {
	Of     int64        // the size of the video that it is made of, which it goes by
	Beside int64        // what else has to be on the disk until it is made: the original, or torrents
	There  func() int64 // how much of that is there by now, if that can be told
	Stays  bool         // it stays there until the upload ends
}

// Batch is the files that a transfer makes by re-encoding or merging others.
// An upload has to say how large it is before it starts, so it makes all of
// them first, and keeps them until it ends: they have to fit where they are
// made, or on temp_remote, and on the remote that they are for.
type Batch struct {
	Dir   string // where they are made
	Final bool   // and where they stay: it isn't a temporary folder
	Moved bool   // each goes to temp_remote once it is made
	Merge bool   // they are merged: about as large as the videos, which is known before
	AsIs  int64  // what the upload sends besides them
	More  bool   // and it has others whose size isn't known yet
	// Fits tells why the upload doesn't fit on the remotes, or "". It is nil
	// if nobody knows.
	Fits func(Load) string

	todo    []Making
	in, out int64   // what those that are made were made of, and what they have
	share   float64 // of the first of todo that is made
	size    int64   // what that has
}

// Load is what an upload brings to the remotes.
type Load struct {
	Made   int64 // of files that it makes first. They wait on temp_remote, if there is one
	Staged int64 // how much of that is there by now
	AsIs   int64 // of other files
	More   bool  // there are others, and nobody knows yet how large they get
}

// LoadOf is that of items before anything is made of them.
func LoadOf(items []paths.PlannedItem, re ReencodeOptions) (l Load) {
	for _, it := range items {
		if re.Enabled && !it.IsDir && !it.IsCover && IsVideoFile(it.RelPath) {
			l.More = true
			continue
		}
		l.AsIs += sentSize(it)
	}
	return l
}

// NewBatch is for files that are made in dir, in that order.
func NewBatch(dir string, todo []Making) *Batch { return &Batch{Dir: dir, todo: todo} }

// Now notes that share of the next file is made, with size bytes.
func (b *Batch) Now(size int64, share float64) { b.size, b.share = size, share }

// Next is the next file, to change what it takes.
func (b *Batch) Next() *Making {
	if len(b.todo) == 0 { // one that nobody counted on
		b.todo = []Making{{}}
	}
	return &b.todo[0]
}

// Expect is about how large the next file gets: 0 if nothing tells yet.
func (b *Batch) Expect() int64 {
	if len(b.todo) == 0 {
		return 0
	}
	return int64(b.ratio() * float64(b.todo[0].Of))
}

// Need is about the most that what is left to do takes in Dir at one time, and
// how large all of the files get.
func (b *Batch) Need() (most, made int64) { return b.needs(b.ratio(), false) }

// Made notes that the next file is, with size bytes.
func (b *Batch) Made(size int64) {
	of := b.next().Of
	b.in, b.out = b.in+of, b.out+size
}

// Leave notes that the next file isn't made: its original goes as it is.
func (b *Batch) Leave() { b.AsIs += b.next().Of }

func (b *Batch) next() (m Making) {
	b.share, b.size = 0, 0
	if len(b.todo) > 0 {
		m, b.todo = b.todo[0], b.todo[1:]
	}
	return m
}

// guessFrom is how much of a file has to be there to tell how large it gets:
// they start with an opening, which takes more than the rest.
const guessFrom = 0.25

// atLeast is what has to be free for a re-encode to start.
const atLeast = 64 << 20

// ratio is how large a file gets next to its video, by what is there. It is 0
// as long as nothing tells.
func (b *Batch) ratio() float64 {
	in, out := float64(b.in), float64(b.out)
	if len(b.todo) > 0 && (b.in > 0 || b.share >= guessFrom) {
		in, out = in+b.share*float64(b.todo[0].Of), out+float64(b.size)
	}
	switch {
	case in > 0:
		return out / in
	case b.Merge:
		return 1
	}
	return 0
}

// guessing reports whether there is a file to make of which nothing tells yet
// how large it gets.
func (b *Batch) guessing() bool { return len(b.todo) > 0 && b.todo[0].Of > 0 && b.ratio() == 0 }

// needs is the most that the rest of the batch still takes in Dir at one time,
// and how large all of the batch gets, if files get to ratio of their videos.
// With least, torrents that are merged don't count: a stretch of them will do.
func (b *Batch) needs(ratio float64, least bool) (most, made int64) {
	now := int64(0)
	made = b.out
	for i, m := range b.todo {
		out, there, beside, gone := int64(ratio*float64(m.Of)), int64(0), m.Beside, int64(0)
		if i == 0 {
			there = b.size
		}
		if m.There != nil {
			gone = min(beside, m.There())
			beside -= gone
		}
		if b.Merge && least {
			beside = 0
		}
		out = max(out, there)
		most = max(most, now+beside+out-there)
		if ratio == 0 && there == 0 {
			most = max(most, now+beside+min(m.Of, atLeast))
		}
		if m.Stays {
			now += beside
		} else {
			now -= gone // what is there of it goes then
		}
		if !b.Moved {
			now += out - there
		}
		made += out
	}
	return most, made
}

// Check tells whether what is left to do fits: err if it clearly doesn't, and
// warning if it might not.
func (b *Batch) Check() (warning string, err error) { return b.CheckIn(RoomAt(b.Dir)) }

// CheckIn is Check with room free in Dir.
func (b *Batch) CheckIn(room Room) (warning string, err error) {
	switch sure, why := b.verdict(room); {
	case why == "":
		return "", nil
	case sure:
		return "", fullError(i18n.F("it doesn't fit%s", why))
	default:
		return i18n.F("maybe it doesn't fit%s", why), nil
	}
}

// verdict tells why what is left to do doesn't fit, or "". It is sure if it
// wouldn't even with files half as large as they are to get, and warns already
// if it wouldn't with slightly larger ones. Merged files are much like the
// first one that is there.
func (b *Batch) verdict(room Room) (sure bool, why string) {
	ratio, half := b.ratio(), 0.5
	if b.Merge && b.in > 0 {
		half = 0.9
	}
	need, made := b.needs(ratio, false)
	low, madeLow := b.needs(ratio*half, true)
	high, madeHigh := b.needs(ratio*1.05, false)
	switch {
	case !room.Fits(low):
		return true, ": " + b.asks(need, room)
	case b.short(madeLow) != "":
		return true, " " + b.short(made)
	case !room.Fits(high):
		return false, ": " + b.asks(need, room)
	case b.short(madeHigh) != "":
		return false, " " + b.short(madeHigh)
	}
	return false, ""
}

func (b *Batch) short(made int64) string {
	if b.Fits == nil {
		return ""
	}
	l := Load{Made: made, AsIs: b.AsIs, More: b.More || b.guessing()}
	if b.Moved {
		l.Staged = b.out
	}
	return b.Fits(l)
}

// asks says what the batch wants of the disk, and what helps.
func (b *Batch) asks(need int64, room Room) string {
	who, much := i18n.T("the re-encode"), i18n.T("at least")
	if b.Merge {
		who = i18n.T("the merge")
	}
	known := b.ratio() > 0
	switch {
	case known:
		much = i18n.T("about")
	}
	dir, what, hint := b.Dir, "", ""
	if !b.Final {
		dir, what = filepath.Dir(b.Dir), i18n.T(" of temporary files")
		hint = i18n.T("; temp_dir (--temp-dir) changes the disk")
		if known && !b.Moved {
			hint = i18n.T("; temp_remote (--temp-remote) keeps the finished ones on the remote, and temp_dir (--temp-dir) changes the disk")
		}
	}
	if known && b.in+b.size > 0 {
		return i18n.F("%s still takes about %s%s in %s, and %s%s", who, FormatBytes(need), what, dir, room, hint)
	}
	return i18n.F("%s takes %s %s%s in %s, and %s%s", who, much, FormatBytes(need), what, dir, room, hint)
}

// Watch is Check while the files are being made: t shows its warning for as
// long as there is one.
func (b *Batch) Watch(t *Tracker) error {
	warning, err := b.Check()
	if t != nil {
		t.Caution(warning)
	}
	return err
}

// look is for ReencodeOptions.look of the next file.
func (b *Batch) look(t *Tracker) func(of, size int64, share float64) error {
	return func(_, size int64, share float64) error {
		b.Now(size, share)
		return b.Watch(t)
	}
}

// fullError tells that a disk or a remote won't hold what is being made,
// before it is full.
type fullError string

func (e fullError) Error() string        { return string(e) }
func (e fullError) Is(target error) bool { return target == syscall.ENOSPC }
