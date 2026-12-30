// Package queue keeps the transfers still to do, so they survive closing
// aniCLI: what each one takes to run again, which aniCLI has it, and how its
// tries went. Passwords are never kept.
package queue

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// The kinds of job.
const (
	Download = "download"
	Stream   = "stream"
	Restore  = "restore"
	Covers   = "covers"
	Extras   = "extras"
	Move     = "move"
	Join     = "join"
	Copy     = "copy"  // to the second place
	Check    = "check" // of containers, by reading them
)

// Long reports whether jobs of that kind may take days, and stop to let others
// go first (Env.Aside).
func Long(kind string) bool { return kind == Copy || kind == Check }

// Job is a transfer as it is kept: what it takes to run it again.
type Job struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Label string    `json:"label"`
	Added time.Time `json:"added"`

	Targets []string `json:"targets,omitempty"`
	DestDir string   `json:"dest_dir,omitempty"`
	Covers  bool     `json:"covers,omitempty"`
	OST     bool     `json:"ost,omitempty"`
	// OSTFormat is that of the albums that are there in both (config.OSTFLAC,
	// OSTMP3), or "" for all.
	OSTFormat string                   `json:"ost_format,omitempty"`
	Reencode  transfer.ReencodeOptions `json:"reencode"`

	// A stream's. RemoteDir is also the remote that a move goes to, or a join
	// if the container isn't to stay where it is.
	RemoteDir    string           `json:"remote_dir,omitempty"`
	RemoteChosen bool             `json:"remote_chosen,omitempty"`
	Container    string           `json:"container,omitempty"`
	Automatic    string           `json:"automatic,omitempty"` // see transfer.StreamOptions.Automatic
	IfExists     archive.IfExists `json:"if_exists,omitempty"`
	StageFirst   bool             `json:"stage_first,omitempty"`
	Batch        string           `json:"batch,omitempty"` // see transfer.StreamOptions.Batch

	// A restore's: Targets[0] is the container.
	Name   string   `json:"name,omitempty"`
	Size   int64    `json:"size,omitempty"`
	Select []string `json:"select,omitempty"`
	Force  bool     `json:"force,omitempty"`

	// WhatFits has a download or restore bring the files that fit when not
	// all of them do. Without it, it brings none then.
	WhatFits bool `json:"what_fits,omitempty"`

	// A move's or a join's, of Targets[0]: the originals don't go to a trash.
	Forever bool `json:"forever,omitempty"`

	// A second copy's, to RemoteDir, and a check's: see archive.SecondOptions
	// and archive.CheckOptions.
	Replace bool `json:"replace,omitempty"`
	Through bool `json:"through,omitempty"`
	Anew    bool `json:"anew,omitempty"`
	Again   bool `json:"again,omitempty"`

	// Tried is when the user had it tried again after it failed.
	Tried time.Time `json:"tried,omitzero"`

	// Password says the job was queued with the containers' password, and
	// Typed that it was typed for it: neither ANICLI_PASSWORD nor the
	// default one. A typed one is asked for again.
	Password bool `json:"password,omitempty"`
	Typed    bool `json:"typed,omitempty"`

	Owner    string `json:"owner,omitempty"`    // the aniCLI that has it queued
	Attempts int    `json:"attempts,omitempty"` // tries that failed in a row
	Error    string `json:"error,omitempty"`    // why the last one failed
	Retry    bool   `json:"retry,omitempty"`    // that error may go away by itself
	NoRoom   bool   `json:"no_room,omitempty"`  // it was that not everything fits: WhatFits is worth a try
	Gone     bool   `json:"gone,omitempty"`     // it was that nothing is there any more of the second copy: Anew if that is right
}

// Failed reports whether the last try of j failed.
func (j Job) Failed() bool { return j.Error != "" }

// Store is the file of jobs, shared by the aniCLIs of this device.
type Store struct {
	path   string
	self   string
	owners string
	mine   *filelock.Lock
	closed atomic.Bool
	mu     sync.Mutex
}

// Open opens the store of this device.
func Open() (*Store, error) {
	return New(filepath.Join(config.DataDir(), "queue.json"))
}

// New opens the store kept in file. Jobs it adds are its own until it is
// closed or the process ends: then they are left, for another one to take.
func New(file string) (*Store, error) {
	s := &Store{path: file, owners: filepath.Join(filepath.Dir(file), "queue-owners")}
	if err := os.MkdirAll(s.owners, 0o700); err != nil {
		return nil, err
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	s.self = hex.EncodeToString(id[:])
	lk, held, err := filelock.Try(s.ownerLock(s.self))
	if err != nil || !held {
		return nil, i18n.Errorf("queue: %v", cmpErr(err, i18n.Error("couldn't mark this aniCLI")))
	}
	s.mine = lk
	return s, nil
}

func cmpErr(err, or error) error {
	if err != nil {
		return err
	}
	return or
}

// Close lets go of the jobs of s: the ones not done are left.
func (s *Store) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed.Swap(true) {
		s.mine.Remove()
	}
}

func (s *Store) ownerLock(id string) string { return filepath.Join(s.owners, id+".lock") }

// alive reports whether the aniCLI owner still runs.
func (s *Store) alive(owner string) bool {
	if owner == "" {
		return false
	}
	if owner == s.self {
		return !s.closed.Load()
	}
	if _, err := os.Stat(s.ownerLock(owner)); err != nil {
		return false
	}
	lk, held, err := filelock.Try(s.ownerLock(owner))
	if err != nil {
		return true // can't tell: leave it be
	}
	if held { // nobody had it
		lk.Remove()
		return false
	}
	return true
}

// Mine reports whether j is of s.
func (s *Store) Mine(j Job) bool { return j.Owner == s.self }

type file struct {
	Jobs []Job `json:"jobs"`
}

// edit changes the jobs under the file's lock, and saves them if f says so.
func (s *Store) edit(f func(jobs []Job) ([]Job, bool)) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lk *filelock.Lock
	for range 100 {
		l, held, err := filelock.Try(s.path + ".lock")
		if err != nil {
			return nil, err
		}
		if held {
			lk = l
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if lk == nil {
		return nil, i18n.Error("queue: another aniCLI won't let go of the file")
	}
	defer lk.Release()
	var cur file
	if b, err := os.ReadFile(s.path); err == nil {
		if err := json.Unmarshal(b, &cur); err != nil {
			return nil, i18n.Errorf("queue: %s can't be read: %w", s.path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	jobs, save := f(cur.Jobs)
	if !save {
		return jobs, nil
	}
	b, err := json.MarshalIndent(file{Jobs: jobs}, "", " ")
	if err != nil {
		return nil, err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return nil, err
	}
	return jobs, os.Rename(tmp, s.path)
}

// Add keeps j as a job of s, and returns it with its ID.
func (s *Store) Add(j Job) (Job, error) {
	var id [6]byte
	_, _ = rand.Read(id[:])
	j.ID, j.Owner = hex.EncodeToString(id[:]), s.self
	if j.Added.IsZero() {
		j.Added = time.Now()
	}
	_, err := s.edit(func(jobs []Job) ([]Job, bool) { return append(jobs, j), true })
	return j, err
}

// Update changes job id, if it is still kept.
func (s *Store) Update(id string, f func(*Job)) error {
	_, err := s.edit(func(jobs []Job) ([]Job, bool) {
		i := slices.IndexFunc(jobs, func(j Job) bool { return j.ID == id })
		if i < 0 {
			return jobs, false
		}
		f(&jobs[i])
		return jobs, true
	})
	return err
}

// Remove forgets job id: it is done, or nobody wants it any more.
func (s *Store) Remove(id string) error {
	_, err := s.edit(func(jobs []Job) ([]Job, bool) {
		n := len(jobs)
		jobs = slices.DeleteFunc(jobs, func(j Job) bool { return j.ID == id })
		return jobs, len(jobs) != n
	})
	return err
}

// Jobs lists the jobs, in the order they were queued.
func (s *Store) Jobs() ([]Job, error) {
	return s.edit(func(jobs []Job) ([]Job, bool) { return jobs, false })
}

// Left lists the jobs that no running aniCLI has: the ones left unfinished.
func (s *Store) Left() ([]Job, error) {
	jobs, err := s.Jobs()
	var out []Job
	for _, j := range jobs {
		if !s.alive(j.Owner) {
			out = append(out, j)
		}
	}
	return out, err
}

// Busy reports whether j belongs to another aniCLI that still runs.
func (s *Store) Busy(j Job) bool { return j.Owner != s.self && s.alive(j.Owner) }

// Claim makes the left jobs among ids jobs of s, and returns them, in the
// order they were queued. Those another aniCLI has are left out.
func (s *Store) Claim(ids ...string) ([]Job, error) {
	var out []Job
	_, err := s.edit(func(jobs []Job) ([]Job, bool) {
		for i, j := range jobs {
			if slices.Contains(ids, j.ID) && (j.Owner == s.self || !s.alive(j.Owner)) {
				jobs[i].Owner = s.self
				out = append(out, jobs[i])
			}
		}
		return jobs, len(out) > 0
	})
	return out, err
}
