// Package smb is a small read-only SMB 2.1 server: one share, one user, on
// any port. It has what players need to browse folders and to read files,
// and refuses the rest.
//
// The protocol is documented in MS-SMB2, the listings in MS-FSCC and the
// sign-in in MS-NLMP.
package smb

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"net"
	"strings"
	"sync"
	"time"
)

// Info describes a file or folder.
type Info struct {
	Name string
	Size int64
	Dir  bool
	Mod  time.Time
}

// FS is what the share has. Names use "/", and "" is the top folder.
// fs.ErrNotExist tells what isn't there from what failed.
type FS interface {
	Stat(ctx context.Context, name string) (Info, error)
	List(ctx context.Context, name string) ([]Info, error)
	// Open opens a file for one reader. What it returns lives until it is
	// closed or ctx ends.
	Open(ctx context.Context, name string) (io.ReadSeekCloser, error)
}

type Server struct {
	share string
	auth  account
	fs    FS
	guid  [16]byte
	since time.Time
}

// New returns a server for share, open to user with password.
func New(share, user, password string, files FS) *Server {
	s := &Server{share: share, auth: newAccount(user, password), fs: files, since: time.Now()}
	_, _ = rand.Read(s.guid[:])
	return s
}

const (
	maxRead     = 1 << 20 // bytes of file in one answer
	maxFrame    = 1 << 20 // of a client: it has nothing big to say here
	maxCredits  = 512     // requests a client may have under way
	maxInFlight = 64      // of those, answered at a time
	signInTime  = 30 * time.Second
	// answerTime bounds listings: clients give up after some 30 s, and a
	// slow folder may be ready the next time.
	answerTime = 25 * time.Second
)

// readTime is after how long a read is answered with what came until then,
// instead of all that was asked for: torrents may start slowly.
var readTime = 10 * time.Second

const (
	cmdNegotiate = iota
	cmdSessionSetup
	cmdLogoff
	cmdTreeConnect
	cmdTreeDisconnect
	cmdCreate
	cmdClose
	cmdFlush
	cmdRead
	cmdWrite
	cmdLock
	cmdIoctl
	cmdCancel
	cmdEcho
	cmdQueryDirectory
	cmdChangeNotify
	cmdQueryInfo
	cmdSetInfo
	cmdOplockBreak
)

// fixedLen is the size of each request before its variable part.
var fixedLen = [...]int{36, 24, 4, 8, 4, 56, 24, 24, 48, 48, 24, 56, 4, 4, 32, 32, 40, 32, 24}

const (
	flagResponse = 1
	flagAsync    = 2
	flagRelated  = 4
	flagSigned   = 8
)

type status uint32

const (
	ok                 status = 0
	stNoMoreFiles      status = 0x80000006
	stUnsuccessful     status = 0xC0000001
	stInvalidInfoClass status = 0xC0000003
	stInvalidParameter status = 0xC000000D
	stNoSuchFile       status = 0xC000000F
	stInvalidRequest   status = 0xC0000010
	stEndOfFile        status = 0xC0000011
	stMoreProcessing   status = 0xC0000016
	stAccessDenied     status = 0xC0000022
	stNameNotFound     status = 0xC0000034
	stLogonFailure     status = 0xC000006D
	stTimeout          status = 0xC00000B5
	stIsADirectory     status = 0xC00000BA
	stNotSupported     status = 0xC00000BB
	stNetNameDeleted   status = 0xC00000C9
	stBadNetworkName   status = 0xC00000CC
	stNotADirectory    status = 0xC0000103
	stFileClosed       status = 0xC0000128
	stSessionDeleted   status = 0xC0000203
)

func statusOf(err error) status {
	switch {
	case err == nil:
		return ok
	case errors.Is(err, fs.ErrNotExist):
		return stNameNotFound
	case errors.Is(err, context.DeadlineExceeded):
		return stTimeout
	}
	return stUnsuccessful
}

var le = binary.LittleEndian

// conn is one client.
type conn struct {
	srv     *Server
	nc      net.Conn
	ctx     context.Context
	slots   chan struct{}
	dialect uint16
	peer    peer

	wmu     sync.Mutex
	credits int // granted and not used yet

	mu       sync.Mutex
	sessions map[uint64]*session
	files    map[uint64]*handle
	lastID   uint64
}

// peer is what a client said of itself, which it may ask to be told again.
type peer struct {
	seen bool
	mode uint16
}

type session struct {
	challenge [8]byte
	signedIn  bool
	sign      bool // the client wants every answer signed
	key       []byte
	trees     map[uint32]bool // true = the share, false = IPC$
}

// ServeConn answers a client until it leaves or ctx ends.
func (s *Server) ServeConn(ctx context.Context, nc net.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	c := &conn{
		srv: s, nc: nc, ctx: ctx, slots: make(chan struct{}, maxInFlight), credits: 1,
		sessions: make(map[uint64]*session), files: make(map[uint64]*handle),
	}
	stop := context.AfterFunc(ctx, func() { _ = nc.Close() })
	defer func() {
		stop()
		cancel()
		_ = nc.Close()
		c.mu.Lock()
		open := c.files
		c.files = nil
		c.mu.Unlock()
		for _, h := range open {
			h.close()
		}
	}()
	_ = nc.SetReadDeadline(time.Now().Add(signInTime))
	for {
		msg, err := c.receive()
		if err != nil || !c.take(msg) {
			return
		}
	}
}

func (c *conn) receive() ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(c.nc, head[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint32(head[:]))
	if n > maxFrame { // also when the first byte isn't 0
		return nil, errors.New("smb: message too big")
	}
	msg := make([]byte, n)
	_, err := io.ReadFull(c.nc, msg)
	return msg, err
}

// request is one message of a client. Those sent as a chain share a frame.
type request struct {
	msg     []byte // from its header on: offsets count from there
	body    []byte // after the header
	cmd     uint16
	flags   uint32
	charge  uint16
	credits uint16
	mid     uint64
	tid     uint32
	sid     uint64
	turn    turn // of a read or close, taken as it arrived
}

// buffer returns the part of a request at off, as the client says.
func (r *request) buffer(off, n int) ([]byte, bool) {
	if n == 0 {
		return nil, true
	}
	if off < headerLen || n < 0 || off > len(r.msg) || n > len(r.msg)-off {
		return nil, false
	}
	return r.msg[off : off+n], true
}

const headerLen = 64

// take answers a frame, on the side when that may take long. It reports
// whether to go on with this client.
func (c *conn) take(frame []byte) bool {
	var chain []*request
	quick := true
	for msg := frame; ; {
		if len(msg) < headerLen || string(msg[:4]) != "\xfeSMB" {
			return false
		}
		next := int(le.Uint32(msg[20:]))
		if next != 0 && (next < headerLen || next%8 != 0 || next > len(msg)) {
			return false
		}
		r := &request{
			msg: msg, cmd: le.Uint16(msg[12:]), flags: le.Uint32(msg[16:]), charge: le.Uint16(msg[6:]),
			credits: le.Uint16(msg[14:]), mid: le.Uint64(msg[24:]), tid: le.Uint32(msg[36:]), sid: le.Uint64(msg[40:]),
		}
		if next != 0 {
			r.msg = msg[:next]
		}
		r.body = r.msg[headerLen:]
		if int(r.cmd) >= len(fixedLen) || len(r.body) < fixedLen[r.cmd] {
			return false
		}
		switch r.cmd {
		case cmdCreate, cmdRead, cmdQueryDirectory, cmdQueryInfo:
			quick = false
		case cmdClose:
			quick = false // waits for the reads before it
		}
		chain = append(chain, r)
		if next == 0 {
			break
		}
		msg = msg[next:]
	}
	if chain[0].cmd == cmdCancel { // what it cancels gets its answer anyway
		return true
	}
	if quick {
		c.answer(chain)
		return true
	}
	// Reads of one file are answered in the order they came, so its source
	// is read from one end to the other. Chains line up as they run: with a
	// place taken here, one could wait for itself.
	if r := chain[0]; len(chain) == 1 {
		off := 16 // of the file's id, in a read
		if r.cmd == cmdClose {
			off = 8
		}
		if r.cmd == cmdRead || r.cmd == cmdClose {
			if h := c.file(le.Uint64(r.body[off:])); h != nil {
				r.turn = h.queue()
			}
		}
	}
	select {
	case c.slots <- struct{}{}:
	case <-c.ctx.Done():
		go chain[0].turn.end()
		return false
	}
	go func() {
		defer func() { <-c.slots }()
		c.answer(chain)
	}()
	return true
}

// chained is what a request may leave to the one before it.
type chained struct {
	sid  uint64
	tid  uint32
	file uint64
	st   status
}

func (c *conn) answer(chain []*request) {
	var (
		out  []byte
		last chained
	)
	out = make([]byte, 4, 4+headerLen+256)
	for i, r := range chain {
		if r.flags&flagRelated != 0 && i > 0 {
			r.sid, r.tid = last.sid, last.tid
		}
		var (
			st   status
			body []byte
			sess = c.session(r.sid)
		)
		if r.flags&flagSigned != 0 && sess != nil && sess.signedIn && !verified(r.msg, sess.key) {
			st = stAccessDenied
		} else if r.flags&flagRelated != 0 && last.st != ok && last.st != stNoMoreFiles {
			st = last.st
		} else {
			st, body = c.run(r, sess, &last)
		}
		r.turn.end()
		last.sid, last.tid, last.st = r.sid, r.tid, st
		if body == nil {
			body = []byte{9, 0, 0, 0, 0, 0, 0, 0, 0}
		}

		start := len(out)
		h := make([]byte, headerLen)
		copy(h, "\xfeSMB")
		le.PutUint16(h[4:], headerLen)
		le.PutUint16(h[6:], r.charge)
		le.PutUint32(h[8:], uint32(st))
		le.PutUint16(h[12:], r.cmd)
		le.PutUint32(h[16:], flagResponse|r.flags&flagRelated)
		le.PutUint64(h[24:], r.mid)
		le.PutUint32(h[36:], r.tid)
		le.PutUint64(h[40:], r.sid)
		out = append(append(out, h...), body...)
		if i+1 < len(chain) {
			for (len(out)-start)%8 != 0 {
				out = append(out, 0)
			}
			le.PutUint32(out[start+20:], uint32(len(out)-start))
		}
		if sess == nil {
			sess = c.session(r.sid) // made just now
		}
		c.wmu.Lock()
		le.PutUint16(out[start+14:], c.grant(r))
		c.wmu.Unlock()
		if sess != nil && sess.signedIn && (sess.sign || r.flags&flagSigned != 0 || r.cmd == cmdSessionSetup) {
			le.PutUint32(out[start+16:], le.Uint32(out[start+16:])|flagSigned)
			copy(out[start+48:], signature(out[start:], sess.key))
		}
	}
	binary.BigEndian.PutUint32(out, uint32(len(out)-4))
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.nc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	if _, err := c.nc.Write(out); err != nil {
		_ = c.nc.Close()
	}
}

// grant gives back the credits a request used, and more if it asks.
func (c *conn) grant(r *request) uint16 {
	used := max(1, int(r.charge))
	c.credits = max(0, c.credits-used)
	n := min(max(used, int(r.credits)), max(1, maxCredits-c.credits))
	c.credits += n
	return uint16(n)
}

func signature(msg, key []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(msg[:48])
	m.Write(make([]byte, 16))
	m.Write(msg[headerLen:])
	return m.Sum(nil)[:16]
}

func verified(msg, key []byte) bool { return hmac.Equal(signature(msg, key), msg[48:headerLen]) }

func (c *conn) session(id uint64) *session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessions[id]
}

func (c *conn) file(id uint64) *handle {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.files[id]
}

func (c *conn) newID() uint64 { // with c.mu held
	c.lastID++
	return c.lastID
}

func (c *conn) run(r *request, sess *session, last *chained) (status, []byte) {
	switch r.cmd {
	case cmdNegotiate:
		return c.negotiate(r)
	case cmdSessionSetup:
		return c.signIn(r)
	case cmdEcho:
		return ok, empty()
	}
	if sess == nil || !sess.signedIn {
		return stSessionDeleted, nil
	}
	switch r.cmd {
	case cmdLogoff:
		c.mu.Lock()
		delete(c.sessions, r.sid)
		c.mu.Unlock()
		return ok, empty()
	case cmdTreeConnect:
		return c.connectTree(r, sess)
	}
	c.mu.Lock()
	share, there := sess.trees[r.tid]
	c.mu.Unlock()
	if !there {
		return stNetNameDeleted, nil
	}
	switch r.cmd {
	case cmdTreeDisconnect:
		c.mu.Lock()
		delete(sess.trees, r.tid)
		c.mu.Unlock()
		return ok, empty()
	case cmdCreate:
		if !share {
			return stNameNotFound, nil
		}
		return c.create(r, last)
	case cmdClose:
		return c.closeFile(r, last)
	case cmdFlush:
		return ok, empty()
	case cmdRead:
		return c.read(r, last)
	case cmdQueryDirectory:
		return c.queryDirectory(r, last)
	case cmdQueryInfo:
		return c.queryInfo(r, last)
	case cmdIoctl:
		return c.ioctl(r)
	case cmdWrite, cmdSetInfo:
		return stAccessDenied, nil
	}
	return stNotSupported, nil
}

func empty() []byte { return []byte{4, 0, 0, 0} }

const (
	dialect202  = 0x0202
	dialect21   = 0x0210
	canSign     = 1
	mustSign    = 2
	capLargeMTU = 4
)

func (c *conn) capabilities() uint32 {
	if c.dialect == dialect21 {
		return capLargeMTU
	}
	return 0
}

func (c *conn) negotiate(r *request) (status, []byte) {
	if c.peer.seen {
		return stInvalidRequest, nil
	}
	n := int(le.Uint16(r.body[2:]))
	list, found := r.buffer(headerLen+36, 2*n)
	if !found {
		return stInvalidParameter, nil
	}
	for ; len(list) > 0; list = list[2:] {
		if d := le.Uint16(list); (d == dialect202 || d == dialect21) && d > c.dialect {
			c.dialect = d
		}
	}
	if c.dialect == 0 {
		return stNotSupported, nil
	}
	c.peer = peer{seen: true, mode: le.Uint16(r.body[4:])}
	token := serverMechs()
	b := make([]byte, 64, 64+len(token))
	le.PutUint16(b[0:], 65)
	le.PutUint16(b[2:], canSign)
	le.PutUint16(b[4:], c.dialect)
	copy(b[8:], c.srv.guid[:])
	le.PutUint32(b[24:], c.capabilities())
	limit := uint32(maxRead)
	if c.dialect == dialect202 {
		limit = 64 << 10
	}
	le.PutUint32(b[28:], limit)
	le.PutUint32(b[32:], limit)
	le.PutUint32(b[36:], limit)
	le.PutUint64(b[40:], filetime(time.Now()))
	le.PutUint64(b[48:], filetime(c.srv.since))
	le.PutUint16(b[56:], headerLen+64)
	le.PutUint16(b[58:], uint16(len(token)))
	return ok, append(b, token...)
}

func (c *conn) signIn(r *request) (status, []byte) {
	token, found := r.buffer(int(le.Uint16(r.body[12:])), int(le.Uint16(r.body[14:])))
	if !found || !c.peer.seen {
		return stInvalidParameter, nil
	}
	sess := c.session(r.sid)
	kind, ntlm, wrapped := ntlmMessage(token)
	switch {
	case kind == ntlmNegotiate && (r.sid == 0 || sess != nil):
		if sess == nil {
			sess = &session{trees: make(map[uint32]bool)}
			c.mu.Lock()
			if len(c.sessions) >= 16 {
				c.mu.Unlock()
				return stInvalidRequest, nil
			}
			r.sid = c.newID()
			c.sessions[r.sid] = sess
			c.mu.Unlock()
		}
		if sess.signedIn {
			return stInvalidRequest, nil
		}
		_, _ = rand.Read(sess.challenge[:])
		return stMoreProcessing, signInAnswer(challengeToken(ntlm, sess.challenge, wrapped))
	case kind == ntlmAuthenticate && sess != nil && !sess.signedIn:
		key, good := c.srv.auth.check(ntlm, sess.challenge)
		if !good {
			c.mu.Lock()
			delete(c.sessions, r.sid)
			c.mu.Unlock()
			return stLogonFailure, nil
		}
		sess.key, sess.signedIn = key, true
		sess.sign = (c.peer.mode|uint16(r.body[3]))&mustSign != 0
		_ = c.nc.SetReadDeadline(time.Time{})
		return ok, signInAnswer(doneToken(wrapped))
	case sess == nil && r.sid != 0:
		return stSessionDeleted, nil
	}
	return stLogonFailure, nil
}

func signInAnswer(token []byte) []byte {
	b := make([]byte, 8, 8+len(token))
	le.PutUint16(b[0:], 9)
	le.PutUint16(b[4:], headerLen+8)
	le.PutUint16(b[6:], uint16(len(token)))
	return append(b, token...)
}

func (c *conn) connectTree(r *request, sess *session) (status, []byte) {
	raw, found := r.buffer(int(le.Uint16(r.body[4:])), int(le.Uint16(r.body[6:])))
	if !found {
		return stInvalidParameter, nil
	}
	name := fromUTF16(raw) // \\host\share
	name = name[strings.LastIndexByte(name, '\\')+1:]
	b := make([]byte, 16)
	le.PutUint16(b[0:], 16)
	share := strings.EqualFold(name, c.srv.share)
	switch {
	case share:
		b[2] = 1                         // a disk
		le.PutUint32(b[12:], 0x001200A9) // read and list
	case strings.EqualFold(name, "IPC$"):
		b[2] = 2
		le.PutUint32(b[12:], 0x001200A9)
	default:
		return stBadNetworkName, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(sess.trees) >= 256 {
		return stInvalidRequest, nil
	}
	r.tid = uint32(c.newID())
	sess.trees[r.tid] = share
	return ok, b
}

// The one control code clients depend on: they make sure that nobody on the
// way changed what was negotiated. The answer is signed.
const fsctlValidateNegotiate = 0x00140204

func (c *conn) ioctl(r *request) (status, []byte) {
	if le.Uint32(r.body[4:]) != fsctlValidateNegotiate {
		return stInvalidRequest, nil
	}
	b := make([]byte, 48+24)
	le.PutUint16(b[0:], 49)
	le.PutUint32(b[4:], fsctlValidateNegotiate)
	copy(b[8:24], r.body[8:24])
	le.PutUint32(b[24:], headerLen+48)
	le.PutUint32(b[32:], headerLen+48)
	le.PutUint32(b[36:], 24)
	out := b[48:]
	le.PutUint32(out[0:], c.capabilities())
	copy(out[4:], c.srv.guid[:])
	le.PutUint16(out[20:], canSign)
	le.PutUint16(out[22:], c.dialect)
	return ok, b
}
