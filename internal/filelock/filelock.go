// Package filelock takes exclusive locks on files, between processes and
// within one.
package filelock

import "os"

// Lock is an exclusive lock on a file, held until released or until the
// process dies.
type Lock struct {
	f    *os.File
	path string
}

// Try takes the lock on path without waiting, creating the file.
// held is false when another process or session holds it.
func Try(path string) (lk *Lock, held bool, err error) {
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
			return &Lock{f: f, path: path}, true, nil
		}
		_ = f.Close()
	}
	return nil, false, nil
}

func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = l.f.Close()
	l.f = nil
}

// Remove deletes the lock file and releases the lock.
func (l *Lock) Remove() {
	if l == nil {
		return
	}
	err := os.Remove(l.path) // while held, so nobody can be relying on it
	l.Release()
	if err != nil {
		_ = os.Remove(l.path) // platforms that refuse to delete an open file
	}
}
