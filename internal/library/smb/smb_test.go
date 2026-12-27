package smb

import (
	"bytes"
	"context"
	"crypto/rc4"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// The example of MS-NLMP 4.2.4.
func TestNTLMv2Example(t *testing.T) {
	a := newAccount("User", "Password")
	temp := unhex("0101000000000000 0000000000000000 aaaaaaaaaaaaaaaa 00000000" +
		"02000c0044006f006d00610069006e00 01000c00530065007200760065007200 00000000 00000000")
	proof := unhex("68cd0ab851e51c96aabc927bebef6a1c")
	msg := authenticate("User", "Domain", append(slices.Clone(proof), temp...), nil)
	challenge := [8]byte(unhex("0123456789abcdef"))
	key, good := a.check(msg, challenge)
	if want := unhex("8de40ccadbc14a82f15cb0ad0de95ca3"); !good || !bytes.Equal(key, want) {
		t.Fatalf("check = %x, %v, want %x", key, good, want)
	}
	challenge[0]++
	if _, good := a.check(msg, challenge); good {
		t.Error("an answer to another challenge is good")
	}
}

// authenticate builds a client's last NTLM message.
func authenticate(user, domain string, answer, sealed []byte) []byte {
	b := make([]byte, 64)
	copy(b, ntlmMagic)
	le.PutUint32(b[8:], ntlmAuthenticate)
	for _, f := range []struct {
		at   int
		data []byte
	}{{20, answer}, {28, toUTF16(domain)}, {36, toUTF16(user)}, {52, sealed}} {
		le.PutUint16(b[f.at:], uint16(len(f.data)))
		le.PutUint32(b[f.at+4:], uint32(len(b)))
		b = append(b, f.data...)
	}
	if sealed != nil {
		le.PutUint32(b[60:], ntlmKeyExchange)
	}
	return b
}

type tree map[string][]byte // nil = a folder

func (f tree) Stat(_ context.Context, name string) (Info, error) {
	data, there := f[name]
	if !there {
		return Info{}, fs.ErrNotExist
	}
	return Info{Name: name[strings.LastIndexByte(name, '/')+1:], Size: int64(len(data)), Dir: data == nil}, nil
}

func (f tree) List(ctx context.Context, name string) (out []Info, err error) {
	for p := range f {
		dir, _ := "", ""
		if i := strings.LastIndexByte(p, '/'); i >= 0 {
			dir = p[:i]
		}
		if p != "" && dir == name {
			i, _ := f.Stat(ctx, p)
			out = append(out, i)
		}
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

type memFile struct{ *bytes.Reader }

func (memFile) Close() error { return nil }

func (f tree) Open(_ context.Context, name string) (io.ReadSeekCloser, error) {
	return memFile{bytes.NewReader(f[name])}, nil
}

// client is the least of an SMB client.
type client struct {
	t        *testing.T
	nc       net.Conn
	mid, sid uint64
	tid      uint32
	key      []byte
}

func dial(t *testing.T, files FS) *client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		if c, err := ln.Accept(); err == nil {
			New("anicli", "anicli", "password", files).ServeConn(ctx, c)
		}
	}()
	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = nc.SetDeadline(time.Now().Add(20 * time.Second))
	t.Cleanup(func() {
		cancel()
		_ = nc.Close()
		_ = ln.Close()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("the server still has the client")
		}
	})
	return &client{t: t, nc: nc}
}

func (c *client) send(cmd uint16, body []byte) uint64 {
	c.t.Helper()
	h := make([]byte, headerLen, headerLen+len(body))
	copy(h, "\xfeSMB")
	le.PutUint16(h[4:], headerLen)
	le.PutUint16(h[6:], 1)
	le.PutUint16(h[12:], cmd)
	le.PutUint16(h[14:], 16)
	le.PutUint64(h[24:], c.mid)
	le.PutUint32(h[36:], c.tid)
	le.PutUint64(h[40:], c.sid)
	c.mid++
	c.frame(append(h, body...))
	return c.mid - 1
}

func (c *client) frame(msg []byte) {
	c.t.Helper()
	if _, err := c.nc.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(msg))), msg...)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) receive() (msg []byte, st status) {
	c.t.Helper()
	var n [4]byte
	if _, err := io.ReadFull(c.nc, n[:]); err != nil {
		c.t.Fatal(err)
	}
	msg = make([]byte, binary.BigEndian.Uint32(n[:]))
	if _, err := io.ReadFull(c.nc, msg); err != nil {
		c.t.Fatal(err)
	}
	if le.Uint32(msg[16:])&flagSigned != 0 && c.key != nil && !verified(msg, c.key) {
		c.t.Fatal("bad signature")
	}
	return msg, status(le.Uint32(msg[8:]))
}

func (c *client) do(want status, cmd uint16, body []byte) []byte {
	c.t.Helper()
	c.send(cmd, body)
	msg, st := c.receive()
	if st != want {
		c.t.Fatalf("command %d = %#x, want %#x", cmd, uint32(st), uint32(want))
	}
	return msg
}

// fixed is a request's body, up to its variable part.
func fixed(n int, put func(b []byte), rest []byte) []byte {
	b := make([]byte, n)
	le.PutUint16(b, uint16(n))
	put(b)
	return append(b, rest...)
}

// signIn does it as mpvRex does: it offers the newer dialects too.
func (c *client) signIn(want status, password string) {
	c.t.Helper()
	dialects := []uint16{0x0311, 0x0302, 0x0300, dialect21, dialect202}
	list, err := binary.Append(nil, le, dialects)
	if err != nil {
		c.t.Fatal(err)
	}
	msg := c.do(ok, cmdNegotiate, fixed(36, func(b []byte) {
		le.PutUint16(b[2:], uint16(len(dialects)))
		le.PutUint16(b[4:], canSign)
	}, list))
	if d := le.Uint16(msg[headerLen+4:]); d != dialect21 {
		c.t.Fatalf("dialect %#x", d)
	}
	setup := func(want status, ntlm []byte) []byte {
		token := der(0x60, ntlm) // the server only looks for what is inside
		return c.do(want, cmdSessionSetup, fixed(24, func(b []byte) {
			b[3] = canSign
			le.PutUint16(b[12:], headerLen+24)
			le.PutUint16(b[14:], uint16(len(token)))
		}, token))
	}
	hello := append([]byte(ntlmMagic), make([]byte, 24)...)
	le.PutUint32(hello[8:], ntlmNegotiate)
	msg = setup(stMoreProcessing, hello)
	c.sid = le.Uint64(msg[40:])
	challenge := msg[bytes.Index(msg, []byte(ntlmMagic)):][24:32]

	owner := hmacMD5(newAccount("", password).hash, toUTF16("ANICLI"))
	temp := make([]byte, 40)
	temp[0], temp[1] = 1, 1
	proof := hmacMD5(owner, challenge, temp)
	base, key, sealed := hmacMD5(owner, proof), []byte("0123456789abcdef"), make([]byte, 16)
	rc, _ := rc4.NewCipher(base)
	rc.XORKeyStream(sealed, key)
	if want == ok {
		c.key = key
	}
	msg = setup(want, authenticate("anicli", "", append(proof, temp...), sealed))
	if want == ok && le.Uint32(msg[16:])&flagSigned == 0 {
		c.t.Error("the end of signing in isn't signed")
	}
}

func (c *client) connect() {
	c.t.Helper()
	name := toUTF16(`\\10.0.0.1\ANICLI`)
	c.tid = le.Uint32(c.do(ok, cmdTreeConnect, fixed(8, func(b []byte) {
		le.PutUint16(b[4:], headerLen+8)
		le.PutUint16(b[6:], uint16(len(name)))
	}, name))[36:])
}

func createBody(name string, access, how uint32) []byte {
	raw := toUTF16(name)
	return fixed(56, func(b []byte) {
		le.PutUint32(b[24:], access)
		le.PutUint32(b[36:], how)
		le.PutUint16(b[44:], headerLen+56)
		le.PutUint16(b[46:], uint16(len(raw)))
	}, raw)
}

func (c *client) open(name string) uint64 {
	c.t.Helper()
	return le.Uint64(c.do(ok, cmdCreate, createBody(name, 0x80000000, createOpen))[headerLen+64:])
}

func readBody(id uint64, off int64, n int) []byte {
	return fixed(48, func(b []byte) {
		le.PutUint32(b[4:], uint32(n))
		le.PutUint64(b[8:], uint64(off))
		le.PutUint64(b[16:], id)
		le.PutUint64(b[24:], id)
	}, []byte{0})
}

func listBody(id uint64, room int) []byte {
	return fixed(32, func(b []byte) {
		b[2] = 37
		le.PutUint64(b[8:], id)
		le.PutUint64(b[16:], id)
		le.PutUint16(b[24:], headerLen+32)
		le.PutUint16(b[26:], 2)
		le.PutUint32(b[28:], uint32(room))
	}, toUTF16("*"))
}

func content(n int) []byte {
	b := make([]byte, n)
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(b)
	return b
}

func TestListingInSeveralAnswers(t *testing.T) {
	files := tree{"": nil, "S1": nil, "S1/café ＋ 01.mkv": content(10), "S1/b.mkv": content(20), "S1/c": nil}
	c := dial(t, files)
	c.signIn(ok, "password")
	c.connect()
	id := c.open("S1")
	var got []string
	for {
		c.send(cmdQueryDirectory, listBody(id, 260)) // room for two
		msg, st := c.receive()
		if st == stNoMoreFiles {
			break
		}
		if st != ok {
			t.Fatalf("status %#x", uint32(st))
		}
		for e := msg[le.Uint16(msg[headerLen+2:]):]; ; e = e[le.Uint32(e):] {
			name := fromUTF16(e[104 : 104+le.Uint32(e[60:])])
			if le.Uint32(e[56:])&0x10 != 0 {
				name += "/"
			} else if le.Uint64(e[40:]) != uint64(len(files["S1/"+name])) {
				t.Errorf("size of %s = %d", name, le.Uint64(e[40:]))
			}
			got = append(got, name)
			if le.Uint32(e) == 0 {
				break
			}
		}
	}
	if want := []string{"b.mkv", "c/", "café ＋ 01.mkv"}; !slices.Equal(got, want) {
		t.Errorf("listed %q, want %q", got, want)
	}
}

func TestReadsUnderWayTogether(t *testing.T) {
	data := content(5<<20 + 123)
	c := dial(t, tree{"": nil, "ep.mkv": data})
	c.signIn(ok, "password")
	c.connect()
	id := c.open("ep.mkv")
	at := map[uint64]int64{}
	for off := int64(0); off < int64(len(data)); off += maxRead {
		at[c.send(cmdRead, readBody(id, off, maxRead))] = off
	}
	got := make([]byte, len(data))
	for range len(at) {
		msg, st := c.receive()
		if st != ok {
			t.Fatalf("status %#x", uint32(st))
		}
		if off, read := at[le.Uint64(msg[24:])]; read {
			copy(got[off:], msg[msg[headerLen+2]:])
		}
	}
	if !bytes.Equal(got, data) {
		t.Error("wrong bytes")
	}
	c.do(ok, cmdClose, closeBody(id))
	c.do(stFileClosed, cmdRead, readBody(id, 0, 10))
}

func closeBody(id uint64) []byte {
	return fixed(24, func(b []byte) { le.PutUint64(b[8:], id); le.PutUint64(b[16:], id) }, nil)
}

// A file closed with reads under way answers them all, each with its bytes
// or with an error.
func TestCloseWithReadsUnderWay(t *testing.T) {
	data := content(3 << 20)
	c := dial(t, tree{"": nil, "ep.mkv": data})
	c.signIn(ok, "password")
	c.connect()
	for range 30 {
		id := c.open("ep.mkv")
		at := map[uint64]int{}
		for i := range 12 {
			off := i * 200_000
			at[c.send(cmdRead, readBody(id, int64(off), 100_000))] = off
			if i == 7 {
				c.send(cmdClose, closeBody(id))
			}
		}
		for range len(at) + 1 {
			msg, st := c.receive()
			off, read := at[le.Uint64(msg[24:])]
			switch {
			case read && st == ok && !bytes.Equal(msg[msg[headerLen+2]:], data[off:off+100_000]):
				t.Fatal("wrong bytes")
			case st != ok && (!read || st != stFileClosed):
				t.Fatalf("status %#x", uint32(st))
			}
		}
	}
}

// Create, read and close in one message, the last two with the file of the
// first.
func TestChain(t *testing.T) {
	data := content(5000)
	c := dial(t, tree{"": nil, "ep.mkv": data})
	c.signIn(ok, "password")
	c.connect()
	var chain []byte
	bodies := [][]byte{createBody("ep.mkv", 0x80000000, createOpen), readBody(^uint64(0), 1000, 4000), closeBody(^uint64(0)), closeBody(^uint64(0))}
	for i, body := range bodies {
		h := make([]byte, headerLen)
		copy(h, "\xfeSMB")
		le.PutUint16(h[12:], []uint16{cmdCreate, cmdRead, cmdClose, cmdClose}[i])
		le.PutUint64(h[24:], c.mid+uint64(i))
		if i == 0 {
			le.PutUint32(h[36:], c.tid)
			le.PutUint64(h[40:], c.sid)
		} else {
			le.PutUint32(h[16:], flagRelated)
		}
		msg := append(h, body...)
		if i < len(bodies)-1 {
			msg = append(msg, make([]byte, -len(msg)&7)...)
			le.PutUint32(msg[20:], uint32(len(msg)))
		}
		chain = append(chain, msg...)
	}
	c.mid += uint64(len(bodies))
	c.frame(chain)
	msg, _ := c.receive()
	for i, want := range []status{ok, ok, ok, stFileClosed} {
		if st := status(le.Uint32(msg[8:])); st != want {
			t.Fatalf("status %d = %#x, want %#x", i, uint32(st), uint32(want))
		}
		if i == 1 && !bytes.Equal(msg[headerLen+16:][:4000], data[1000:]) {
			t.Error("wrong bytes")
		}
		msg = msg[le.Uint32(msg[20:]):]
	}
}

func TestReadsAtTheEnd(t *testing.T) {
	data := content(1000)
	c := dial(t, tree{"": nil, "ep.mkv": data})
	c.signIn(ok, "password")
	c.connect()
	id := c.open("ep.mkv")
	msg := c.do(ok, cmdQueryInfo, fixed(40, func(b []byte) { // all there is to know
		b[2], b[3] = 1, 18
		le.PutUint32(b[4:], 65536)
		le.PutUint64(b[24:], id)
		le.PutUint64(b[32:], id)
	}, []byte{0}))
	if all := msg[le.Uint16(msg[headerLen+2:]):]; le.Uint64(all[48:]) != 1000 || fromUTF16(all[100:][:le.Uint32(all[96:])]) != `\ep.mkv` {
		t.Errorf("information %x", all)
	}
	if msg := c.do(ok, cmdRead, readBody(id, 990, maxRead)); !bytes.Equal(msg[headerLen+16:], data[990:]) {
		t.Errorf("last bytes = %x", msg[headerLen+16:])
	}
	c.do(stEndOfFile, cmdRead, readBody(id, 1000, 1))
	c.do(stEndOfFile, cmdRead, readBody(id, 1<<62, 1))
	c.do(stInvalidParameter, cmdRead, readBody(id, -1, 1))
	c.do(stInvalidParameter, cmdRead, readBody(id, 0, maxRead+1))
}

// counted counts the sources a tree opens and closes.
type counted struct {
	tree
	opened, closed atomic.Int32
}

type countedFile struct {
	io.ReadSeekCloser
	c *counted
}

func (f countedFile) Close() error {
	f.c.closed.Add(1)
	return f.ReadSeekCloser.Close()
}

func (c *counted) Open(ctx context.Context, name string) (io.ReadSeekCloser, error) {
	c.opened.Add(1)
	rs, err := c.tree.Open(ctx, name)
	return countedFile{rs, c}, err
}

// A file's source stays open until the app closes the file, even once it
// read to the end: that is how the library tells it stopped playing.
func TestOneSourceUntilClosed(t *testing.T) {
	data := content(1000)
	files := &counted{tree: tree{"": nil, "ep.mkv": data}}
	c := dial(t, files)
	c.signIn(ok, "password")
	c.connect()
	id := c.open("ep.mkv")
	c.do(ok, cmdRead, readBody(id, 900, maxRead)) // short of what it asks
	c.do(stEndOfFile, cmdRead, readBody(id, 1000, 1))
	if msg := c.do(ok, cmdRead, readBody(id, 0, 10)); !bytes.Equal(msg[headerLen+16:], data[:10]) {
		t.Errorf("first bytes = %x", msg[headerLen+16:])
	}
	if o, cl := files.opened.Load(), files.closed.Load(); o != 1 || cl != 0 {
		t.Errorf("before the close: %d opened, %d closed", o, cl)
	}
	c.do(ok, cmdClose, closeBody(id))
	if o, cl := files.opened.Load(), files.closed.Load(); o != 1 || cl != 1 {
		t.Errorf("after it: %d opened, %d closed", o, cl)
	}
}

// slowly gives a file as it comes: so much, and more each time it is told to,
// or an error (0). The end comes along with the last bytes.
type slowly struct {
	tree
	came   chan int
	opened atomic.Int32
}

type slowFile struct {
	*bytes.Reader
	came chan int
	here int
}

func (*slowFile) Close() error { return nil }

func (f *slowFile) Read(p []byte) (int, error) {
	if f.here == 0 {
		if f.here = <-f.came; f.here == 0 {
			return 0, errors.New("the swarm is gone")
		}
	}
	n, err := f.Reader.Read(p[:min(len(p), f.here)])
	f.here -= n
	if f.Len() == 0 {
		err = io.EOF
	}
	return n, err
}

func (s *slowly) Open(_ context.Context, name string) (io.ReadSeekCloser, error) {
	s.opened.Add(1)
	return &slowFile{Reader: bytes.NewReader(s.tree[name]), came: s.came}, nil
}

// Clients give up on a read after a while. One that takes long is answered
// with what came, unless the client has no use for so little.
func TestSlowReadsAnswerWithWhatCame(t *testing.T) {
	old := readTime
	readTime = 100 * time.Millisecond
	t.Cleanup(func() { readTime = old })
	data := content(10_000)
	files := &slowly{tree: tree{"": nil, "ep.mkv": data}, came: make(chan int, 10)}
	c := dial(t, files)
	c.signIn(ok, "password")
	c.connect()
	id := c.open("ep.mkv")
	read := func(off int64, least uint32) (got []byte, took time.Duration) {
		t.Helper()
		body := readBody(id, off, 5000)
		le.PutUint32(body[32:], least)
		began := time.Now()
		msg := c.do(ok, cmdRead, body)
		return msg[headerLen+16:], time.Since(began)
	}
	later := func(all ...int) {
		go func() {
			time.Sleep(200 * time.Millisecond)
			for _, n := range all {
				files.came <- n
			}
		}()
	}
	want := func(got []byte, from, n int) {
		t.Helper()
		if !bytes.Equal(got, data[from:from+n]) {
			t.Errorf("from %d: %d bytes, want %d", from, len(got), n)
		}
	}

	// More than one piece came in time.
	files.came <- 1000
	files.came <- 500
	later(700)
	got, took := read(0, 1)
	want(got, 0, 2200) // the last of them ended the wait
	if took < 150*time.Millisecond {
		t.Errorf("answered after %s", took)
	}
	// Nothing came in time: there is nothing to answer with before it does.
	later(300)
	got, _ = read(2200, 0)
	want(got, 2200, 300)
	// A client that needs more than that waits for it.
	later(1200, 1200)
	got, _ = read(2500, 1600)
	want(got, 2500, 2400)
	// All that was asked for came at once.
	files.came <- 5000
	got, took = read(5000, 5000)
	want(got, 5000, 5000)
	if took > 90*time.Millisecond {
		t.Errorf("answered after %s", took)
	}
	// It is one source from the start, also after the end. One that fails is
	// opened anew.
	later(100)
	got, _ = read(0, 1)
	want(got, 0, 100)
	if n := files.opened.Load(); n != 1 {
		t.Errorf("opened %d times", n)
	}
	files.came <- 0
	c.do(stUnsuccessful, cmdRead, readBody(id, 100, 100))
	later(100)
	got, _ = read(100, 1)
	want(got, 100, 100)
	if n := files.opened.Load(); n != 2 {
		t.Errorf("opened %d times after an error", n)
	}
}

func TestNothingBeforeSigningIn(t *testing.T) {
	files := tree{"": nil, "ep.mkv": content(10)}
	c := dial(t, files)
	c.do(stSessionDeleted, cmdTreeConnect, fixed(8, func([]byte) {}, []byte{0}))
	c.do(stSessionDeleted, cmdCreate, createBody("ep.mkv", 0x80000000, createOpen))
	c.signIn(stLogonFailure, "wrong")
	c.do(stSessionDeleted, cmdTreeConnect, fixed(8, func([]byte) {}, []byte{0}))
}

func TestNothingIsChanged(t *testing.T) {
	c := dial(t, tree{"": nil, "ep.mkv": content(10)})
	c.signIn(ok, "password")
	c.connect()
	for _, access := range []uint32{0x40000000, 0x10000000, 0x2, 0x4, 0x100, 0x10000} {
		c.do(stAccessDenied, cmdCreate, createBody("ep.mkv", access, createOpen))
	}
	for _, how := range []uint32{0, 2, 4, 5} { // supersede, create, overwrite
		c.do(stAccessDenied, cmdCreate, createBody("ep.mkv", 0x80000000, how))
		c.do(stAccessDenied, cmdCreate, createBody("new.mkv", 0x80000000, how))
	}
	c.do(stNameNotFound, cmdCreate, createBody("new.mkv", 0x80000000, createOpen))
	id := c.open("ep.mkv")
	c.do(stAccessDenied, cmdWrite, fixed(48, func(b []byte) { le.PutUint64(b[16:], id) }, []byte{0}))
	c.do(stAccessDenied, cmdSetInfo, fixed(32, func(b []byte) { le.PutUint64(b[16:], id) }, []byte{0}))
	if msg := c.do(ok, cmdCreate, createBody(`..\..\ep.mkv`, 0x80000000, createOpen)); le.Uint64(msg[headerLen+48:]) != 10 {
		t.Error("the top has something above it")
	}
}

func TestWrongSignature(t *testing.T) {
	c := dial(t, tree{"": nil})
	c.signIn(ok, "password")
	c.connect()
	h := make([]byte, headerLen+4)
	copy(h, "\xfeSMB")
	le.PutUint16(h[12:], cmdTreeDisconnect)
	le.PutUint32(h[16:], flagSigned)
	le.PutUint32(h[36:], c.tid)
	le.PutUint64(h[40:], c.sid)
	h[headerLen] = 4
	c.frame(h)
	if _, st := c.receive(); st != stAccessDenied {
		t.Errorf("status %#x", uint32(st))
	}
	copy(h[48:], signature(h, c.key))
	c.frame(h)
	if msg, st := c.receive(); st != ok || le.Uint32(msg[16:])&flagSigned == 0 {
		t.Errorf("status %#x, flags %#x", uint32(st), le.Uint32(msg[16:]))
	}
}

// Whatever comes in must neither crash the server nor hang it.
func TestBrokenMessages(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 60 {
		c := dial(t, tree{"": nil, "ep.mkv": content(3000)})
		if i%4 != 0 {
			c.signIn(ok, "password")
			c.connect()
			c.open("ep.mkv")
		}
		go func() { _, _ = io.Copy(io.Discard, c.nc) }()
		for range 40 {
			cmd := uint16(r.IntN(20))
			n := 0
			if int(cmd) < len(fixedLen) {
				n = max(0, fixedLen[cmd]+r.IntN(60)-3)
			}
			msg := make([]byte, headerLen+n)
			for j := headerLen; j < len(msg); j++ {
				if msg[j] = byte(r.IntN(6)); r.IntN(12) == 0 {
					msg[j] = byte(r.IntN(256))
				}
			}
			copy(msg, "\xfeSMB")
			le.PutUint16(msg[12:], cmd)
			le.PutUint32(msg[16:], uint32(r.IntN(2)*flagRelated))
			le.PutUint32(msg[36:], c.tid)
			le.PutUint64(msg[40:], c.sid)
			if r.IntN(8) == 0 {
				le.PutUint32(msg[20:], uint32(r.IntN(len(msg)+16)&^7))
			}
			if _, err := c.nc.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(msg))), msg...)); err != nil {
				break // it hung up, as it should
			}
		}
	}
}

// One read after another, as players do.
func BenchmarkRead(b *testing.B) {
	data := content(64 << 20)
	t := &testing.T{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if c, err := ln.Accept(); err == nil {
			New("anicli", "anicli", "password", tree{"": nil, "ep.mkv": data}).ServeConn(ctx, c)
		}
	}()
	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	defer nc.Close()
	c := &client{t: t, nc: nc}
	c.signIn(ok, "password")
	c.connect()
	id := c.open("ep.mkv")
	b.SetBytes(maxRead)
	off := int64(0)
	for b.Loop() {
		c.send(cmdRead, readBody(id, off, maxRead))
		if msg, st := c.receive(); st != ok || len(msg) < maxRead {
			b.Fatalf("status %#x", uint32(st))
		}
		off = (off + maxRead) % int64(len(data))
	}
}
