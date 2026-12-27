package archive

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
)

// Finding is what reading a container file to its end told.
type Finding struct {
	Opens  bool   // with the password
	Defect string // what is wrong with it, if anything
	Files  int    // that are whole
	MD5    string // of all that was read
}

// nothing reports whether nobody could look into it.
func (f Finding) nothing() bool { return !f.Opens && f.Defect == "" }

// inspector looks into a container file as it passes by on its way to
// somewhere else: it opens it and reads every file in it. That finds what is
// missing. What changed inside of a video only the MD5 of it all tells.
type inspector struct {
	sum  hash.Hash
	pipe *io.PipeWriter
	end  chan struct{}
	once sync.Once
	f    Finding
}

// lookInto returns an inspector, which gets the whole file by Write. It ends
// with finish.
func lookInto(password string) *inspector {
	r, w := io.Pipe()
	in := &inspector{sum: md5.New(), pipe: w, end: make(chan struct{})}
	go func() {
		defer close(in.end)
		in.look(r, password)
		_, _ = io.Copy(io.Discard, r) // whatever it is, it goes on passing by
	}()
	return in
}

// Write never fails.
func (in *inspector) Write(p []byte) (int, error) {
	_, _ = in.sum.Write(p)
	_, _ = in.pipe.Write(p)
	return len(p), nil
}

// finish tells what was found, once nothing more comes.
func (in *inspector) finish() Finding {
	in.once.Do(func() {
		_ = in.pipe.Close()
		<-in.end
		in.f.MD5 = hex.EncodeToString(in.sum.Sum(nil))
	})
	return in.f
}

func (in *inspector) look(r io.Reader, password string) {
	if password == "" {
		return
	}
	dec, err := crypto.NewDecryptReader(r, password)
	if err != nil {
		if errors.Is(err, crypto.ErrInvalidHeader) {
			in.f.Defect = i18n.T("it isn't a container, or it lost its beginning")
		}
		return
	}
	dec.Salvage()
	plain := &tarStream{r: dec}
	tr := tar.NewReader(plain)
	var listed []crypto.TarEntryMeta // by the index at its start
	sizes := make(map[string]int64)
	last := "" // the file that was read last
	after := func(what string) string {
		if last == "" {
			return i18n.F("%s at the beginning", what)
		}
		return i18n.F("%s after %s", what, last)
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			switch {
			case !in.f.Opens: // it is most likely another password
			case errors.Is(err, tar.ErrHeader):
				in.f.Defect = after(i18n.T("it is broken"))
			default:
				in.f.Defect = after(i18n.T("it is cut"))
			}
			return
		}
		in.f.Opens = true
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			if all, ok := crypto.DecodeArchiveIndexPAX(hdr, 0); ok {
				listed = all
			}
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		last = path.Base(hdr.Name)
		if _, err := io.Copy(io.Discard, tr); err != nil {
			in.f.Defect = i18n.F("%s is cut, and what came after it is missing", last)
			return
		}
		sizes[entryKey(hdr.Name)] = hdr.Size
		in.f.Files++
	}
	for _, e := range listed {
		if n, there := sizes[entryKey(e.Path)]; !e.IsDir && (!there || n != e.Size) {
			in.f.Defect = i18n.F("%s is missing", path.Base(e.Path))
			return
		}
	}
	if _, err := io.Copy(io.Discard, plain); err != nil || plain.zeros < tarTrailer {
		in.f.Defect = after(i18n.T("it is cut"))
	}
}

// opensWith reports whether f opens with a password, going by its start alone.
func opensWith(ctx context.Context, f RemoteEntry, password string, opts DeleteOptions) (bool, error) {
	src, err := OpenRemoteSource(ctx, f.RemotePath, opts.RcloneBin, opts.RcloneFlags, f.Size)
	if err != nil {
		return false, err
	}
	defer src.Close()
	const block = 512 // the header of the first file
	start := make([]byte, min(f.Size, int64(crypto.HeaderSize)+block))
	if n, err := src.ReadAt(start, 0); n < len(start) {
		return false, cmp.Or(err, io.ErrUnexpectedEOF)
	}
	dec, err := crypto.NewDecryptReader(bytes.NewReader(start), password)
	if err != nil {
		return false, nil
	}
	dec.Salvage()
	var hdr [block]byte
	_, err = io.ReadFull(dec, hdr[:])
	return err == nil && string(hdr[257:262]) == "ustar", nil
}

const tarTrailer = 1024 // zeros that every tar ends in

// tarStream counts the zeros that what was read of r ends in.
type tarStream struct {
	r     io.Reader
	zeros int64
}

func (t *tarStream) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	rest := len(bytes.TrimRight(p[:n], "\x00"))
	if rest > 0 {
		t.zeros = 0
	}
	t.zeros += int64(n - rest)
	return n, err
}

// Checked is what is known of a container file that was read to its end.
type Checked struct {
	At     time.Time `json:"at"`
	Defect string    `json:"defect,omitempty"`
	MD5    string    `json:"md5,omitempty"` // when it was whole
}

// Reading all containers takes days, so what that told is kept. A file counts
// as another one once its size or date changes.

var checkedMu sync.Mutex

func checkedPath() string { return filepath.Join(config.DataDir(), "checked.json") }

func loadChecked() map[string]Checked {
	all := make(map[string]Checked)
	if raw, err := os.ReadFile(checkedPath()); err == nil && json.Unmarshal(raw, &all) != nil {
		return make(map[string]Checked)
	}
	return all
}

// CheckedFiles tells of the files that were read to their end what is known.
func CheckedFiles() func(RemoteEntry) (Checked, bool) {
	checkedMu.Lock()
	defer checkedMu.Unlock()
	all := loadChecked()
	return func(f RemoteEntry) (Checked, bool) {
		c, ok := all[signOf(f)]
		return c, ok
	}
}

// noteChecked keeps what was found out about f, unless that is nothing.
func noteChecked(f RemoteEntry, found Finding) error {
	if found.nothing() {
		return nil
	}
	return noteOther(f, found)
}

// noteOther is noteChecked for a file that just took the place of another. What
// is known of that one isn't about f, even if its size and date are the same.
func noteOther(f RemoteEntry, found Finding) error {
	checkedMu.Lock()
	defer checkedMu.Unlock()
	if err := os.MkdirAll(config.DataDir(), 0o700); err != nil {
		return err
	}
	defer holdFile(checkedPath())()
	all := loadChecked()
	had := len(all)
	for sign := range all { // as it was before it changed
		if strings.HasPrefix(sign, f.RemotePath+"|") {
			delete(all, sign)
		}
	}
	if !found.nothing() {
		all[signOf(f)] = Checked{At: time.Now().UTC(), Defect: found.Defect, MD5: found.MD5}
	} else if len(all) == had {
		return nil
	}
	raw, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if err := config.WriteFileSecure(checkedPath(), raw); err != nil {
		return i18n.Errorf("save what was checked: %w", err)
	}
	return nil
}
