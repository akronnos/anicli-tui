package nyaa

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent/metainfo"
)

// Stage dirs.
//
// A download stages its torrents under a folder it keeps across runs (for
// DownloadMixed, <dest>/.anicli-torrents), one subfolder per torrent:
//
//	<base>/<infohash>/        the torrent's files, reused by the next run
//	<base>/<infohash>.lock    locked while a session uses that folder
//	<base>/<infohash>.<n>/    private folder, when another job holds the lock
//
// When a run stops early (cancelled, failed, killed), the next run of the
// same torrent finds the data, anacrolix checks it against the piece hashes,
// and only the missing pieces are downloaded. A finished job deletes its
// folders. Folders nobody touched for resumeStageMaxAge are deleted when a
// later session starts.
//
// Streams, playback and metadata lookups use a fresh temporary stage instead,
// locked through <stage>/.anicli.lock and deleted when the session closes.
// When a session starts, it deletes stages that other processes left behind
// after a crash in the same parent folder.
const (
	resumeStageMaxAge  = 7 * 24 * time.Hour
	staleStageMinAge   = 24 * time.Hour // unlocked stages from older versions
	tempStageLockName  = ".anicli.lock"
	tempStagePrefix    = "anicli-nyaa-"
	legacyStagePrefix  = ".torrent-stage-"
	stageLockExtension = ".lock"
)

// stageDirs picks the folder of each torrent of a session.
type stageDirs struct {
	base      string
	resumable bool

	mu       sync.Mutex
	torrents map[metainfo.Hash]*torrentStage
	baseLock *fileLock // temporary stage: <base>/.anicli.lock
}

type torrentStage struct {
	dir    string
	lock   *fileLock
	shared bool // <base>/<infohash>, kept across runs
}

func newStageDirs(base string, resumable bool) *stageDirs {
	sd := &stageDirs{base: base, resumable: resumable, torrents: make(map[metainfo.Hash]*torrentStage)}
	if resumable {
		pruneResumeBase(base, time.Now())
		return sd
	}
	if lk, held, err := tryLockFile(filepath.Join(base, tempStageLockName)); err == nil && held {
		sd.baseLock = lk
	}
	pruneTempStages(filepath.Dir(base), filepath.Base(base), time.Now())
	return sd
}

// torrentDir returns the folder for torrent ih, taking its lock the first
// time. anacrolix asks for it when it opens the torrent's storage.
func (sd *stageDirs) torrentDir(ih metainfo.Hash) string {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if ts, ok := sd.torrents[ih]; ok {
		return ts.dir
	}
	dir := filepath.Join(sd.base, ih.HexString())
	if !sd.resumable {
		sd.torrents[ih] = &torrentStage{dir: dir}
		return dir
	}
	_ = os.MkdirAll(sd.base, 0o755)
	lk, held, err := tryLockFile(dir + stageLockExtension)
	switch {
	case err != nil:
		// No lock file possible (read-only folder, odd filesystem): use the
		// folder unguarded, as a platform without locks would.
		sd.torrents[ih] = &torrentStage{dir: dir, shared: true}
		return dir
	case held:
		sd.torrents[ih] = &torrentStage{dir: dir, lock: lk, shared: true}
		return dir
	}
	// Another job is downloading this torrent into the same destination:
	// work in a private folder rather than write into its files.
	for n := 1; n < 1000; n++ {
		priv := fmt.Sprintf("%s.%d-%d", dir, os.Getpid(), n)
		plk, pheld, perr := tryLockFile(priv + stageLockExtension)
		if perr != nil || !pheld {
			continue
		}
		if _, serr := os.Lstat(priv); serr == nil {
			plk.remove() // a leftover of an earlier process with our pid
			_ = os.RemoveAll(priv)
			plk, pheld, perr = tryLockFile(priv + stageLockExtension)
			if perr != nil || !pheld {
				continue
			}
		}
		sd.torrents[ih] = &torrentStage{dir: priv, lock: plk}
		return priv
	}
	sd.torrents[ih] = &torrentStage{dir: dir, shared: true}
	return dir
}

// lookup returns the folder chosen for ih, if anacrolix asked for one.
func (sd *stageDirs) lookup(ih metainfo.Hash) (string, bool) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	ts, ok := sd.torrents[ih]
	if !ok {
		return "", false
	}
	return ts.dir, true
}

// release ends the session's use of its folders. finished deletes them;
// otherwise a resumable stage keeps every folder that holds downloaded data
// for the next run. A temporary stage is always deleted, unless keepTemp.
func (sd *stageDirs) release(finished, keepTemp bool) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if !sd.resumable {
		sd.baseLock.release()
		sd.baseLock = nil
		if !keepTemp {
			removeStageDir(sd.base)
		}
		return
	}
	for ih, ts := range sd.torrents {
		delete(sd.torrents, ih)
		if finished || !ts.shared || !holdsData(ts.dir) {
			_ = os.RemoveAll(ts.dir)
			ts.lock.remove()
			continue
		}
		ts.lock.release()
	}
	_ = os.Remove(sd.base) // only when empty
}

// holdsData reports whether dir holds any file with data in it.
func holdsData(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// newestChange returns the latest modification time in the tree at root.
func newestChange(root string) time.Time {
	var newest time.Time
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest
}

func isInfoHashName(name string) bool {
	if len(name) != 40 && len(name) != 64 {
		return false
	}
	for _, r := range name {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// pruneResumeBase deletes what dead sessions left in a resumable stage:
// private folders, torrent folders untouched for resumeStageMaxAge, stray
// locks, and the random stages of older versions.
func pruneResumeBase(base string, now time.Time) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		full := filepath.Join(base, name)
		switch {
		case e.IsDir() && strings.HasPrefix(name, legacyStagePrefix):
			if now.Sub(newestChange(full)) > staleStageMinAge {
				_ = os.RemoveAll(full)
			}
		case e.IsDir() && isInfoHashName(name):
			lk, held, lerr := tryLockFile(full + stageLockExtension)
			if lerr != nil || !held {
				continue // in use
			}
			if now.Sub(newestChange(full)) > resumeStageMaxAge {
				_ = os.RemoveAll(full)
				lk.remove()
				continue
			}
			lk.release()
		case e.IsDir() && isInfoHashName(strings.SplitN(name, ".", 2)[0]):
			lk, held, lerr := tryLockFile(full + stageLockExtension)
			if lerr != nil || !held {
				continue
			}
			_ = os.RemoveAll(full)
			lk.remove()
		case !e.IsDir() && strings.HasSuffix(name, stageLockExtension):
			if _, serr := os.Lstat(strings.TrimSuffix(full, stageLockExtension)); !errors.Is(serr, fs.ErrNotExist) {
				continue
			}
			if lk, held, lerr := tryLockFile(full); lerr == nil && held {
				lk.remove()
			}
		}
	}
}

// pruneTempStages deletes the temporary stages that crashed or killed
// processes left in parent. A stage whose lock nobody holds is dead; one
// without a lock file (an older version, or a stage being created right
// now) only after staleStageMinAge without changes.
func pruneTempStages(parent, self string, now time.Time) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || name == self || !strings.HasPrefix(name, tempStagePrefix) {
			continue
		}
		full := filepath.Join(parent, name)
		lockPath := filepath.Join(full, tempStageLockName)
		if _, serr := os.Lstat(lockPath); serr != nil {
			if errors.Is(serr, fs.ErrNotExist) && now.Sub(newestChange(full)) > staleStageMinAge {
				_ = os.RemoveAll(full)
			}
			continue
		}
		lk, held, lerr := tryLockFile(lockPath)
		if lerr != nil || !held {
			continue
		}
		lk.release()
		_ = os.RemoveAll(full)
	}
}

// fileLock is an exclusive lock on a file, held until released.
type fileLock struct {
	f    *os.File
	path string
}

// tryLockFile takes the lock on path without waiting, creating the file.
// held is false when another process or session holds it.
func tryLockFile(path string) (lk *fileLock, held bool, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		f, oerr := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if oerr != nil {
			return nil, false, oerr
		}
		ok, lerr := lockFile(f)
		if lerr != nil || !ok {
			_ = f.Close()
			return nil, false, lerr
		}
		// The previous holder may have deleted the file after we opened it,
		// and a lock on a deleted file guards nothing: try again.
		fi, ferr := f.Stat()
		pi, perr := os.Stat(path)
		if ferr == nil && perr == nil && os.SameFile(fi, pi) {
			return &fileLock{f: f, path: path}, true, nil
		}
		_ = f.Close()
	}
	return nil, false, nil
}

func (l *fileLock) release() {
	if l == nil || l.f == nil {
		return
	}
	_ = l.f.Close()
	l.f = nil
}

// remove deletes the lock file and releases the lock.
func (l *fileLock) remove() {
	if l == nil {
		return
	}
	err := os.Remove(l.path) // while held, so nobody can be relying on it
	l.release()
	if err != nil {
		_ = os.Remove(l.path) // platforms that refuse to delete an open file
	}
}
