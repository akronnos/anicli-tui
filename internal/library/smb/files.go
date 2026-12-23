package smb

import (
	"context"
	"errors"
	"hash/fnv"
	"io"
	"path"
	"strings"
	"sync"
	"time"
)

// handle is a file or folder that a client has open.
type handle struct {
	srv    *Server
	name   string
	info   Info
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	tail   chan struct{} // closed when the last read in line is done
	rs     io.ReadSeekCloser
	pos    int64
	closed bool

	// Folders: what is left to list.
	lmu    sync.Mutex
	listed bool
	kids   []Info
}

// turn is a place in the line of a file's reads.
type turn struct {
	h    *handle
	wait <-chan struct{}
	done chan struct{}
}

func (h *handle) queue() turn {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := turn{h: h, wait: h.tail, done: make(chan struct{})}
	h.tail = t.done
	return t
}

// end lets the next one in line go, but never past those still ahead.
func (t turn) end() {
	if t.done != nil {
		<-t.wait
		close(t.done)
	}
}

func (h *handle) close() {
	h.cancel()
	t := h.queue()
	defer t.end()
	<-t.wait
	h.shut()
}

// shut lets go of the source, in a turn.
func (h *handle) shut() {
	h.closed = true
	if h.rs != nil {
		_ = h.rs.Close()
		h.rs = nil
	}
}

// open finds the file a request is about: the one it names, or that of the
// request before it in the chain.
func (c *conn) open(r *request, at int, last *chained) *handle {
	id := le.Uint64(r.body[at:])
	if id == ^uint64(0) && r.flags&flagRelated != 0 {
		id = last.file
	}
	last.file = id
	if r.turn.h != nil { // found as it arrived; it may be closing since
		return r.turn.h
	}
	return c.file(id)
}

const (
	// Everything that isn't reading: writing data, attributes, permissions,
	// deleting, and the generic rights that include those.
	accessChanges = 0x2 | 0x4 | 0x10 | 0x40 | 0x100 | 0x10000 | 0x40000 | 0x80000 | 0x10000000 | 0x40000000

	createOpen       = 1
	createOpenIf     = 3
	optDirectory     = 0x1
	optNotDirectory  = 0x40
	optDeleteOnClose = 0x1000
)

func (c *conn) create(r *request, last *chained) (status, []byte) {
	raw, found := r.buffer(int(le.Uint16(r.body[44:])), int(le.Uint16(r.body[46:])))
	if !found {
		return stInvalidParameter, nil
	}
	name := strings.Trim(path.Clean("/"+strings.ReplaceAll(fromUTF16(raw), "\\", "/")), "/")
	how, options := le.Uint32(r.body[36:]), le.Uint32(r.body[40:])
	ctx, cancel := context.WithTimeout(c.ctx, answerTime)
	defer cancel()
	info, err := c.srv.fs.Stat(ctx, name)
	switch {
	case err != nil && how != createOpen && statusOf(err) == stNameNotFound:
		return stAccessDenied, nil // it would be made
	case err != nil:
		return statusOf(err), nil
	case how != createOpen && how != createOpenIf,
		le.Uint32(r.body[24:])&accessChanges != 0,
		options&optDeleteOnClose != 0:
		return stAccessDenied, nil
	case info.Dir && options&optNotDirectory != 0:
		return stIsADirectory, nil
	case !info.Dir && options&optDirectory != 0:
		return stNotADirectory, nil
	}

	h := &handle{srv: c.srv, name: name, info: info, tail: make(chan struct{})}
	close(h.tail)
	h.ctx, h.cancel = context.WithCancel(c.ctx)
	c.mu.Lock()
	if c.files == nil || len(c.files) >= 1024 {
		c.mu.Unlock()
		h.cancel()
		return stUnsuccessful, nil
	}
	id := c.newID()
	c.files[id] = h
	c.mu.Unlock()
	last.file = id

	b := make([]byte, 88)
	le.PutUint16(b[0:], 89)
	le.PutUint32(b[4:], 1) // opened
	copy(b[8:], times(info))
	le.PutUint64(b[40:], uint64(info.Size))
	le.PutUint64(b[48:], uint64(info.Size))
	le.PutUint32(b[56:], attributes(info))
	le.PutUint64(b[64:], id)
	le.PutUint64(b[72:], id)
	return ok, b
}

func (c *conn) closeFile(r *request, last *chained) (status, []byte) {
	h := c.open(r, 8, last)
	if h == nil {
		return stFileClosed, nil
	}
	c.mu.Lock()
	delete(c.files, last.file)
	c.mu.Unlock()
	h.cancel() // whoever closes it has given up on what is being read
	if r.turn.h == nil {
		r.turn = h.queue()
	}
	<-r.turn.wait
	h.shut()
	b := make([]byte, 60)
	le.PutUint16(b[0:], 60)
	if le.Uint16(r.body[2:])&1 != 0 { // the client wants to know
		le.PutUint16(b[2:], 1)
		copy(b[8:], times(h.info))
		le.PutUint64(b[40:], uint64(h.info.Size))
		le.PutUint64(b[48:], uint64(h.info.Size))
		le.PutUint32(b[56:], attributes(h.info))
	}
	return ok, b
}

func (c *conn) read(r *request, last *chained) (status, []byte) {
	h := c.open(r, 16, last)
	if h == nil {
		return stFileClosed, nil
	}
	if h.info.Dir {
		return stInvalidRequest, nil
	}
	if r.turn.h == nil {
		r.turn = h.queue()
	}
	<-r.turn.wait
	n, off := int64(le.Uint32(r.body[4:])), int64(le.Uint64(r.body[8:]))
	if n > maxRead || off < 0 {
		return stInvalidParameter, nil
	}
	if h.closed {
		return stFileClosed, nil
	}
	n = min(n, h.info.Size-off)
	if n <= 0 {
		return stEndOfFile, nil
	}
	least := int(min(le.Uint32(r.body[32:]), maxRead)) // the client can't use less
	b := make([]byte, 16+n)
	got, err := h.readAt(b[16:], off, least)
	if got == 0 {
		if errors.Is(err, io.EOF) {
			return stEndOfFile, nil
		}
		return statusOf(err), nil
	}
	if got < least {
		return stEndOfFile, nil
	}
	le.PutUint16(b[0:], 17)
	b[2] = headerLen + 16
	le.PutUint32(b[4:], uint32(got))
	return ok, b[:16+got]
}

// readAt reads in a turn, less than p if that takes long, but not less than
// least. The source stays open between reads, so those that follow one another
// are one stream.
func (h *handle) readAt(p []byte, off int64, least int) (int, error) {
	if h.rs == nil {
		rs, err := h.srv.fs.Open(h.ctx, h.name)
		if err != nil {
			return 0, err
		}
		h.rs, h.pos = rs, 0
	}
	if off != h.pos {
		if _, err := h.rs.Seek(off, io.SeekStart); err != nil {
			return 0, err
		}
		h.pos = off
	}
	n, began := 0, time.Now()
	var err error
	for n < len(p) && err == nil && (n < max(1, least) || time.Since(began) < readTime) {
		var more int
		more, err = h.rs.Read(p[n:])
		n += more
	}
	h.pos += int64(n)
	if n < len(p) && err != nil { // start over next time
		_ = h.rs.Close()
		h.rs = nil
	}
	return n, err
}

// --- What files look like (MS-FSCC) ---

func filetime(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return uint64(t.UnixNano()/100 + 116444736000000000)
}

// times are those of creation, access, writing and change.
func times(i Info) []byte {
	b := make([]byte, 0, 32)
	for range 4 {
		b = le.AppendUint64(b, filetime(i.Mod))
	}
	return b
}

func attributes(i Info) uint32 {
	if i.Dir {
		return 0x10
	}
	return 0x1 | 0x20 // read-only, archive
}

func fileID(name string) uint64 {
	h := fnv.New64a()
	_, _ = io.WriteString(h, name)
	return h.Sum64()
}

func (c *conn) queryDirectory(r *request, last *chained) (status, []byte) {
	h := c.open(r, 8, last)
	if h == nil {
		return stFileClosed, nil
	}
	if !h.info.Dir {
		return stInvalidParameter, nil
	}
	raw, found := r.buffer(int(le.Uint16(r.body[24:])), int(le.Uint16(r.body[26:])))
	if !found {
		return stInvalidParameter, nil
	}
	class, flags := r.body[2], r.body[3]
	if _, known := dirEntry(class, Info{}, ""); !known {
		return stInvalidInfoClass, nil
	}
	h.lmu.Lock()
	defer h.lmu.Unlock()
	first := !h.listed || flags&(1|0x10) != 0 // or start again
	if first {
		ctx, cancel := context.WithTimeout(h.ctx, answerTime)
		defer cancel()
		all, err := h.srv.fs.List(ctx, h.name)
		if err != nil {
			return statusOf(err), nil
		}
		h.kids = nil
		for _, i := range all {
			if matches(fromUTF16(raw), i.Name) {
				h.kids = append(h.kids, i)
			}
		}
		h.listed = true
	}
	if len(h.kids) == 0 {
		if first {
			return stNoSuchFile, nil
		}
		return stNoMoreFiles, nil
	}
	room := min(int(le.Uint32(r.body[28:])), maxRead)
	b := make([]byte, 8)
	at := -1 // of the entry before
	for len(h.kids) > 0 {
		e, _ := dirEntry(class, h.kids[0], h.name)
		pad := -(len(b) - 8) & 7
		if len(b)-8+pad+len(e) > room {
			break
		}
		b = append(b, make([]byte, pad)...)
		if at >= 0 {
			le.PutUint32(b[at:], uint32(len(b)-at))
		}
		at = len(b)
		b = append(b, e...)
		h.kids = h.kids[1:]
		if flags&2 != 0 { // one at a time
			break
		}
	}
	if at < 0 {
		return stInvalidParameter, nil
	}
	le.PutUint16(b[0:], 9)
	le.PutUint16(b[2:], headerLen+8)
	le.PutUint32(b[4:], uint32(len(b)-8))
	return ok, b
}

// matches tells whether a listing for pattern has name in it.
func matches(pattern, name string) bool {
	if pattern == "" || pattern == "*" {
		return true
	}
	esc := strings.NewReplacer("[", "\\[", "\\", "\\\\")
	good, err := path.Match(strings.ToLower(esc.Replace(pattern)), strings.ToLower(name))
	return err == nil && good
}

// dirEntry is an entry of a listing, in one of the forms there are.
func dirEntry(class byte, i Info, dir string) ([]byte, bool) {
	name := toUTF16(i.Name)
	b := make([]byte, 8, 128+len(name))
	size := func() { b = le.AppendUint32(b, uint32(len(name))) }
	if class != 12 {
		b = append(b, times(i)...)
		b = le.AppendUint64(b, uint64(i.Size))
		b = le.AppendUint64(b, uint64(i.Size))
		b = le.AppendUint32(b, attributes(i))
	}
	size()
	id := fileID(dir + "/" + i.Name)
	switch class {
	case 1, 12: // FileDirectoryInformation, FileNamesInformation
	case 2: // FileFullDirectoryInformation
		b = append(b, make([]byte, 4)...)
	case 38: // FileIdFullDirectoryInformation
		b = append(b, make([]byte, 8)...)
		b = le.AppendUint64(b, id)
	case 3: // FileBothDirectoryInformation
		b = append(b, make([]byte, 4+2+24)...)
	case 37: // FileIdBothDirectoryInformation
		b = append(b, make([]byte, 4+2+24+2)...)
		b = le.AppendUint64(b, id)
	default:
		return nil, false
	}
	return append(b, name...), true
}

func (c *conn) queryInfo(r *request, last *chained) (status, []byte) {
	h := c.open(r, 24, last)
	if h == nil {
		return stFileClosed, nil
	}
	var out []byte
	switch r.body[2] {
	case 1:
		out = fileInfo(r.body[3], h)
	case 2:
		out = shareInfo(r.body[3], c.srv)
	default: // permissions, quotas
		return stNotSupported, nil
	}
	if out == nil {
		return stInvalidInfoClass, nil
	}
	out = out[:min(len(out), int(le.Uint32(r.body[4:])))]
	b := make([]byte, 8, 8+len(out))
	le.PutUint16(b[0:], 9)
	le.PutUint16(b[2:], headerLen+8)
	le.PutUint32(b[4:], uint32(len(out)))
	return ok, append(b, out...)
}

func fileInfo(class byte, h *handle) []byte {
	i := h.info
	size, attr := uint64(i.Size), attributes(i)
	basic := le.AppendUint32(le.AppendUint32(times(i), attr), 0)
	standard := make([]byte, 24)
	le.PutUint64(standard[0:], size)
	le.PutUint64(standard[8:], size)
	le.PutUint32(standard[16:], 1)
	if i.Dir {
		standard[21] = 1
	}
	id := le.AppendUint64(nil, fileID(h.name))
	switch class {
	case 4: // FileBasicInformation
		return basic
	case 5: // FileStandardInformation
		return standard
	case 6: // FileInternalInformation
		return id
	case 7, 8, 16, 17: // extended attributes, access, mode, alignment
		return make([]byte, 4)
	case 14: // FilePositionInformation
		return make([]byte, 8)
	case 18: // FileAllInformation
		name := toUTF16("\\" + strings.ReplaceAll(h.name, "/", "\\"))
		out := append(append(basic, standard...), id...)
		out = append(out, make([]byte, 4)...)
		out = le.AppendUint32(out, 0x001200A9)
		out = append(out, make([]byte, 8+4+4)...)
		return append(le.AppendUint32(out, uint32(len(name))), name...)
	case 34: // FileNetworkOpenInformation
		out := le.AppendUint64(le.AppendUint64(times(i), size), size)
		return le.AppendUint32(le.AppendUint32(out, attr), 0)
	case 35: // FileAttributeTagInformation
		return le.AppendUint32(le.AppendUint32(nil, attr), 0)
	}
	return nil
}

func shareInfo(class byte, s *Server) []byte {
	label, kind := toUTF16(s.share), toUTF16("NTFS")
	const unit, units = 4096, 1 << 30 // 4 TiB, all in use
	switch class {
	case 1: // FileFsVolumeInformation
		b := le.AppendUint64(nil, filetime(s.since))
		b = append(b, s.guid[:4]...)
		b = le.AppendUint32(b, uint32(len(label)))
		return append(append(b, 0, 0), label...)
	case 3: // FileFsSizeInformation
		b := le.AppendUint64(le.AppendUint64(nil, units), 0)
		return le.AppendUint32(le.AppendUint32(b, 1), unit)
	case 4: // FileFsDeviceInformation: a disk, read-only
		return le.AppendUint32(le.AppendUint32(nil, 7), 2)
	case 5: // FileFsAttributeInformation: Unicode names as they are, read-only
		b := le.AppendUint32(le.AppendUint32(nil, 0x1|0x2|0x4|0x80000), 255)
		return append(le.AppendUint32(b, uint32(len(kind))), kind...)
	case 7: // FileFsFullSizeInformation
		b := le.AppendUint64(le.AppendUint64(le.AppendUint64(nil, units), 0), 0)
		return le.AppendUint32(le.AppendUint32(b, 1), unit)
	}
	return nil
}
