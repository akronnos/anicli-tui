// Package tally counts, by day and by device, what was transferred and
// watched, for the statistics. It has only numbers: not what it was.
package tally

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/i18n"
)

// Flow is how much went one way.
type Flow struct {
	Bytes int64 `json:"b,omitempty"`
	Timed int64 `json:"timed,omitempty"` // of Bytes, what Ms is the time of
	Ms    int64 `json:"ms,omitempty"`    // milliseconds
	Top   int64 `json:"top,omitempty"`   // bytes per second of the fastest transfer
}

// Speed is the average in bytes per second, or 0 when it isn't known.
func (f Flow) Speed() float64 {
	if f.Ms <= 0 {
		return 0
	}
	return float64(f.Timed) / float64(f.Ms) * 1000
}

// Day is what was done in a day, or in several taken together.
type Day struct {
	Received Flow `json:"in,omitzero"`
	Sent     Flow `json:"out,omitzero"`
	Moved    Flow `json:"moved,omitzero"` // from one place of the backup to another
	Checked  Flow `json:"read,omitzero"`  // read to the end, to see whether it is whole

	Done   int64 `json:"done,omitempty"`   // transfers that ended well
	Failed int64 `json:"failed,omitempty"` // and those that were given up

	Encoded int64 `json:"enc,omitempty"`    // files re-encoded
	Before  int64 `json:"before,omitempty"` // what they had
	After   int64 `json:"after,omitempty"`  // and what they have

	Episodes int64 `json:"eps,omitempty"`  // watched to their end
	SeenMs   int64 `json:"seen,omitempty"` // played, in milliseconds
}

// Seen is how long something was played.
func (d Day) Seen() time.Duration { return time.Duration(d.SeenMs) * time.Millisecond }

func (d Day) IsZero() bool { return d == Day{} }

// with runs do on each number of d and the same one of o, and top on those
// that are the greatest of something, which can't be added up.
func (d *Day) with(o Day, do, top func(n *int64, m int64)) {
	flows := [][2]*Flow{{&d.Received, &o.Received}, {&d.Sent, &o.Sent}, {&d.Moved, &o.Moved}, {&d.Checked, &o.Checked}}
	for _, f := range flows {
		do(&f[0].Bytes, f[1].Bytes)
		do(&f[0].Timed, f[1].Timed)
		do(&f[0].Ms, f[1].Ms)
		top(&f[0].Top, f[1].Top)
	}
	do(&d.Done, o.Done)
	do(&d.Failed, o.Failed)
	do(&d.Encoded, o.Encoded)
	do(&d.Before, o.Before)
	do(&d.After, o.After)
	do(&d.Episodes, o.Episodes)
	do(&d.SeenMs, o.SeenMs)
}

func greatest(n *int64, m int64) { *n = max(*n, m) }

// Plus is d and o together.
func (d Day) Plus(o Day) Day {
	d.with(o, func(n *int64, m int64) { *n += m }, greatest)
	return d
}

// Minus is what d has over o, which was counted before.
func (d Day) Minus(o Day) Day {
	d.with(o, func(n *int64, m int64) { *n = max(0, *n-m) }, func(*int64, int64) {})
	return d
}

// Log is all that was counted: by date, as in "2026-12-24", and by device.
type Log struct {
	Device string // which of them this one is; "" when it counted nothing yet
	Days   map[string]map[string]Day
}

// Dates are the days on which something was counted, in order.
func (l Log) Dates() []string { return slices.Sorted(maps.Keys(l.Days)) }

// On is what all devices did on date.
func (l Log) On(date string) Day {
	var sum Day
	for _, d := range l.Days[date] {
		sum = sum.Plus(d)
	}
	return sum
}

// Total is what the devices that keep picks did together (nil: all of them).
func (l Log) Total(keep func(device string) bool) Day {
	var sum Day
	for _, of := range l.Days {
		for dev, d := range of {
			if keep == nil || keep(dev) {
				sum = sum.Plus(d)
			}
		}
	}
	return sum
}

// DateOf is how Log names the day of t, where the user is.
func DateOf(t time.Time) string { return t.Local().Format(time.DateOnly) }

// Store is the log, in a file that other processes add to as well.
type Store struct {
	path string
	now  func() time.Time
	host func() (string, error)
}

// Open is the log of this device.
func Open() *Store { return New(filepath.Join(config.DataDir(), "stats.json")) }

// New is the log kept at file.
func New(file string) *Store { return &Store{path: file, now: time.Now, host: os.Hostname} }

// stored is the file. Each device only ever adds to its own numbers, so of
// two copies of them the greater ones are the later: that is how syncs add
// up what each device knows.
type stored struct {
	Device string                    `json:"device,omitempty"`
	Host   string                    `json:"host,omitempty"` // that Device is the number of
	Days   map[string]map[string]Day `json:"days"`
}

func decode(data []byte) (in stored, err error) {
	if len(data) > 0 {
		if err = json.Unmarshal(data, &in); err != nil {
			err = i18n.Errorf("the statistics can't be read: %w", err)
		}
	}
	for date, of := range in.Days {
		maps.DeleteFunc(of, func(_ string, d Day) bool { return d.IsZero() })
		if _, bad := time.Parse(time.DateOnly, date); bad != nil || len(of) == 0 {
			delete(in.Days, date) // someone's hand: there is one way to write the same
		}
	}
	return in, err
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
func (s *Store) update(change func(l *stored)) error {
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
	change(&l)
	after, err := json.Marshal(l)
	if err != nil || bytes.Equal(before, after) || before == nil && len(l.Days) == 0 {
		return err
	}
	return config.WriteFileSecure(s.path, after)
}

// Add counts d as done today on this device.
func (s *Store) Add(d Day) error {
	if s == nil || d.IsZero() {
		return nil
	}
	return s.update(func(l *stored) {
		// Someone may have copied the folder to another device, which must
		// not go on with the numbers of this one.
		host, _ := s.host()
		if l.Device == "" || l.Host != host {
			l.Device, l.Host = newDevice(), host
		}
		l.put(DateOf(s.now()), l.Device, func(was Day) Day { return was.Plus(d) })
	})
}

func newDevice() string {
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

func (l *stored) put(date, device string, change func(was Day) Day) {
	if l.Days == nil {
		l.Days = make(map[string]map[string]Day)
	}
	if l.Days[date] == nil {
		l.Days[date] = make(map[string]Day)
	}
	l.Days[date][device] = change(l.Days[date][device])
}

// Read gives all that was counted.
func (s *Store) Read() (Log, error) {
	l, _, err := s.read()
	return Log{Device: l.Device, Days: l.Days}, err
}

// Export gives what this device knows, for the others, or nil when that is
// nothing. Which one it is stays here: only its number goes.
func (s *Store) Export() ([]byte, error) {
	l, _, err := s.read()
	if err != nil || len(l.Days) == 0 {
		return nil, err
	}
	return json.Marshal(stored{Days: l.Days})
}

// Import adds what another device knows, as its Export gave it.
func (s *Store) Import(data []byte) error {
	in, err := decode(data)
	if err != nil {
		return err
	}
	return s.update(func(l *stored) { l.takeIn(in) })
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
	return json.Marshal(both)
}

func (l *stored) takeIn(in stored) {
	for date, of := range in.Days {
		for dev, d := range of {
			l.put(date, dev, func(was Day) Day {
				was.with(d, greatest, greatest)
				return was
			})
		}
	}
}

// Learned counts the days of which after tells something that before didn't.
func Learned(before, after []byte) int {
	was, _ := decode(before)
	is, _ := decode(after)
	n := 0
	for date, of := range is.Days {
		if !maps.Equal(of, was.Days[date]) {
			n++
		}
	}
	return n
}
