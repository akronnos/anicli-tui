// Package drivetest is a Google Drive on this device, for tests to have the
// real rclone work on. It knows what the trash needs: files and folders, by
// ID, that go there by themselves or with the folder they are in. It also
// takes files, and damages them when told to.
package drivetest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Remote is what rclone knows the drive as.
const Remote = "gd:"

const folder = "application/vnd.google-apps.folder"

// Drive is an account. Its root is "root".
type Drive struct {
	t     testing.TB
	mu    sync.Mutex
	files []*File
	made  int // so that no ID is given twice
	deny  map[string]bool
	did   []string

	coming map[string]*File // files that arrive in pieces, by the ID of the upload
	damage int              // how many of the next that arrive are kept with an error
}

// File is a file or a folder of a Drive.
type File struct {
	ID, Name string
	In       string // the ID of the folder it is in
	Dir      bool
	Data     []byte
	ModTime  time.Time
	Trashed  bool // by itself
}

// Serve starts a Drive, and has the rclones that the test starts use it, and
// nothing else of the internet. RcloneFlags is what they need.
func Serve(t testing.TB) (d *Drive, rcloneFlags []string) {
	t.Helper()
	d = &Drive{t: t, files: []*File{{ID: "root", Name: "My Drive", Dir: true}}, deny: make(map[string]bool), coming: make(map[string]*File)}
	dir := t.TempDir()
	cert, authority := certificate(t)
	ca, conf := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "rclone.conf")
	token := `{"access_token":"x","token_type":"Bearer","refresh_token":"x","expiry":"2099-01-01T00:00:00Z"}`
	if err := os.WriteFile(ca, authority, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("[gd]\ntype = drive\nscope = drive\ntoken = "+token+"\n[nickname]\ntype = alias\nremote = gd:\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// rclone asks a proxy for the way to Google, and this one is Google.
	conns := &conns{ch: make(chan net.Conn), over: make(chan struct{})}
	google := &http.Server{Handler: d, ErrorLog: log.New(io.Discard, "", 0)} // of connections that rclone opens and leaves
	go func() { _ = google.Serve(conns) }()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || !strings.HasSuffix(r.URL.Hostname(), "googleapis.com") {
			http.Error(w, "there is no internet here", http.StatusBadGateway)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		conns.ch <- tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}})
	}))
	t.Cleanup(func() {
		_ = google.Close()
		proxy.Close()
	})
	t.Setenv("HTTPS_PROXY", proxy.URL)
	return d, []string{"--config", conf, "--ca-cert", ca, "--drive-pacer-min-sleep", "1ms"}
}

// Put has data in a file, whose folders are made as needed, and returns its
// ID. Another at the same path stays there: Google Drive lets it.
func (d *Drive) Put(path string, data []byte, modified time.Time) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	segs := strings.Split(path, "/")
	in := "root"
	for _, name := range segs[:len(segs)-1] {
		at := slices.IndexFunc(d.files, func(f *File) bool { return f.Dir && f.In == in && f.Name == name && !d.trashed(f) })
		if at < 0 {
			at = len(d.files)
			d.add(&File{Name: name, In: in, Dir: true})
		}
		in = d.files[at].ID
	}
	return d.add(&File{Name: segs[len(segs)-1], In: in, Data: data, ModTime: modified})
}

func (d *Drive) add(f *File) string {
	d.made++
	f.ID = fmt.Sprintf("id%d", d.made)
	d.files = append(d.files, f)
	return f.ID
}

// Trash puts what has that path in the trash: a folder takes what is in it.
func (d *Drive) Trash(path string) (id string) {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, f := range d.files {
		if d.path(f) == path && !d.trashed(f) {
			f.Trashed = true
			return f.ID
		}
	}
	d.t.Fatalf("there is no %s", path)
	return ""
}

// Deny has whatever is asked about a file fail, other than to see it or to send
// another in its place; about any of them, if it is "*".
func (d *Drive) Deny(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deny[id] = true
}

// Allow takes back a Deny.
func (d *Drive) Allow(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.deny, id)
}

// Damage has the next n files that arrive be kept with a byte that is another.
func (d *Drive) Damage(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.damage = n
}

// Files is what there is, as "path data", in the trash or out of it.
func (d *Drive) Files(trash bool) []string {
	return d.each(trash, func(f *File) string { return d.path(f) + " " + string(f.Data) })
}

// Sums is what there is, as "path MD5", in the trash or out of it.
func (d *Drive) Sums(trash bool) []string {
	return d.each(trash, func(f *File) string { return fmt.Sprintf("%s %x", d.path(f), md5.Sum(f.Data)) })
}

// Paths is where the files are, in the trash or out of it.
func (d *Drive) Paths(trash bool) []string { return d.each(trash, d.path) }

func (d *Drive) each(trash bool, tell func(*File) string) (out []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, f := range d.files {
		if !f.Dir && d.trashed(f) == trash {
			out = append(out, tell(f))
		}
	}
	slices.Sort(out)
	return out
}

// Did is what was asked for that changes something, since the last call.
func (d *Drive) Did() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	did := d.did
	d.did = nil
	return did
}

func (d *Drive) byID(id string) *File {
	for _, f := range d.files {
		if f.ID == id {
			return f
		}
	}
	return nil
}

func (d *Drive) path(f *File) string {
	if in := d.byID(f.In); in != nil && in.In != "" {
		return d.path(in) + "/" + f.Name
	}
	return f.Name
}

func (d *Drive) trashed(f *File) bool {
	return f != nil && (f.Trashed || d.trashed(d.byID(f.In)))
}

func (d *Drive) tell(f *File) map[string]any {
	out := map[string]any{"id": f.ID, "name": f.Name, "mimeType": folder, "trashed": d.trashed(f), "modifiedTime": f.ModTime.UTC().Format("2006-01-02T15:04:05.000Z"), "createdTime": f.ModTime.UTC().Format("2006-01-02T15:04:05.000Z")}
	if f.In != "" {
		out["parents"] = []string{f.In}
	}
	if f.Trashed {
		out["explicitlyTrashed"] = true
	}
	if !f.Dir {
		sum := md5.Sum(f.Data)
		out["mimeType"], out["size"], out["md5Checksum"] = "application/octet-stream", fmt.Sprint(len(f.Data)), hex.EncodeToString(sum[:])
	}
	return out
}

func (d *Drive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, reason, message string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message, "errors": []map[string]string{{"reason": reason, "message": message}}}})
	}
	answer := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	if to, upload := strings.CutPrefix(r.URL.Path, "/upload/drive/v3/files"); upload {
		got, err := io.ReadAll(r.Body) // which takes as long as it is sent
		d.mu.Lock()
		defer d.mu.Unlock()
		f := (*File)(nil)
		if err == nil {
			f, err = d.receive(w, r, strings.TrimPrefix(to, "/"), got)
		}
		switch {
		case err != nil:
			fail(http.StatusBadRequest, "invalid", err.Error())
		case f != nil:
			answer(d.tell(f))
		}
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	id, one := strings.CutPrefix(r.URL.Path, "/drive/v3/files/")
	f := d.byID(id)
	switch {
	case r.URL.Path == "/drive/v3/about":
		all, trash := 0, 0
		for _, f := range d.files {
			if all += len(f.Data); d.trashed(f) {
				trash += len(f.Data)
			}
		}
		answer(map[string]any{"storageQuota": map[string]string{"limit": "16106127360", "usage": fmt.Sprint(all), "usageInDrive": fmt.Sprint(all), "usageInDriveTrash": fmt.Sprint(trash)}})
	case strings.HasPrefix(r.URL.Path, "/drive/v3/changes"): // which a server of rclone's asks for now and then
		answer(map[string]any{"startPageToken": "1", "newStartPageToken": "1", "changes": []any{}})
	case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodGet:
		found := []map[string]any{}
		for _, f := range d.files[1:] {
			is, err := d.is(f, r.URL.Query().Get("q"))
			if err != nil {
				d.t.Errorf("rclone asked Google for %q: %v", r.URL.Query().Get("q"), err)
				fail(http.StatusBadRequest, "invalid", err.Error())
				return
			}
			if is {
				found = append(found, d.tell(f))
			}
		}
		answer(map[string]any{"files": found})
	case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodPost:
		f, err := meant(r.Body)
		if err != nil || !f.Dir {
			d.t.Errorf("rclone asked Google to make something other than a folder: %v", err)
			fail(http.StatusNotImplemented, "notImplemented", "not here")
			return
		}
		d.add(f)
		answer(d.tell(f))
	case !one:
		d.t.Errorf("rclone asked Google for %s %s", r.Method, r.URL)
		fail(http.StatusNotImplemented, "notImplemented", "not here")
	case id == "trash" && r.Method == http.MethodDelete:
		d.did = append(d.did, "empty the trash")
		d.files = slices.DeleteFunc(d.files, d.trashed)
		w.WriteHeader(http.StatusNoContent)
	case f == nil:
		fail(http.StatusNotFound, "notFound", "File not found: "+id+".")
	case r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media":
		http.ServeContent(w, r, "", f.ModTime, bytes.NewReader(f.Data))
	case r.Method == http.MethodGet:
		answer(d.tell(f))
	case d.deny[id] || d.deny["*"]:
		fail(http.StatusForbidden, "insufficientFilePermissions", "The user does not have sufficient permissions for this file.")
	case r.Method == http.MethodPatch:
		var change struct {
			Trashed  *bool   `json:"trashed"`
			Name     *string `json:"name"`
			Modified *string `json:"modifiedTime"`
		}
		if err := json.NewDecoder(r.Body).Decode(&change); err != nil || change.Trashed == nil && change.Name == nil && change.Modified == nil {
			d.t.Errorf("rclone asked Google to change something else of %s: %v", d.path(f), err)
			fail(http.StatusNotImplemented, "notImplemented", "not here")
			return
		}
		if change.Trashed != nil {
			f.Trashed = *change.Trashed
			d.did = append(d.did, map[bool]string{true: "trash ", false: "untrash "}[f.Trashed]+d.path(f))
		}
		if change.Modified != nil {
			f.ModTime, _ = time.Parse(time.RFC3339, *change.Modified)
		}
		if was := d.path(f); change.Name != nil {
			f.Name = *change.Name
			if in := r.URL.Query().Get("addParents"); in != "" {
				f.In = in
			}
			if now := d.path(f); now != was {
				d.did = append(d.did, "rename "+was+" "+now)
			}
		}
		answer(d.tell(f))
	case r.Method == http.MethodDelete:
		d.did = append(d.did, "delete "+d.path(f))
		d.files = slices.DeleteFunc(d.files, func(o *File) bool { return o == f || d.inside(o, f) })
		w.WriteHeader(http.StatusNoContent)
	default:
		d.t.Errorf("rclone asked Google for %s %s", r.Method, r.URL)
		fail(http.StatusNotImplemented, "notImplemented", "not here")
	}
}

// meant is the file or folder that a request describes.
func meant(r io.Reader) (*File, error) {
	var is struct {
		Name     string   `json:"name"`
		MimeType string   `json:"mimeType"`
		Parents  []string `json:"parents"`
		Modified string   `json:"modifiedTime"`
	}
	if err := json.NewDecoder(r).Decode(&is); err != nil {
		return nil, err
	}
	f := &File{Name: is.Name, Dir: is.MimeType == folder}
	f.ModTime, _ = time.Parse(time.RFC3339, is.Modified)
	if len(is.Parents) > 0 {
		f.In = is.Parents[0]
	}
	return f, nil
}

// receive takes what arrives of a file, which replaces the one that has the
// given ID, if any. Small ones come in one request. For the others rclone first
// asks where to send the pieces. It returns the file once it is whole.
func (d *Drive) receive(w http.ResponseWriter, r *http.Request, id string, got []byte) (*File, error) {
	q := r.URL.Query()
	if up := d.coming[q.Get("upload_id")]; up != nil {
		var from, to, size int
		if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &from, &to, &size); err != nil || from != len(up.Data) {
			return nil, fmt.Errorf("%q isn't what comes after %d", r.Header.Get("Content-Range"), len(up.Data))
		}
		if up.Data = append(up.Data, got...); len(up.Data) < size {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(up.Data)-1))
			w.WriteHeader(http.StatusPermanentRedirect)
			return nil, nil
		}
		delete(d.coming, q.Get("upload_id"))
		return d.keep(up), nil
	}
	if q.Get("uploadType") == "resumable" {
		up, err := meant(bytes.NewReader(got))
		if err != nil {
			return nil, err
		}
		up.ID, d.made = id, d.made+1
		at := fmt.Sprintf("up%d", d.made)
		d.coming[at] = up
		w.Header().Set("Location", "https://www.googleapis.com/upload/drive/v3/files?upload_id="+at)
		w.WriteHeader(http.StatusOK)
		return nil, nil
	}
	_, how, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	parts := multipart.NewReader(bytes.NewReader(got), how["boundary"])
	about, err := parts.NextPart()
	if err != nil {
		return nil, err
	}
	up, err := meant(about)
	if err != nil {
		return nil, err
	}
	data, err := parts.NextPart()
	if err != nil {
		return nil, err
	}
	if up.Data, err = io.ReadAll(data); err != nil {
		return nil, err
	}
	up.ID = id
	return d.keep(up), nil
}

// keep has a file that arrived be there, in place of the one with its ID.
func (d *Drive) keep(up *File) *File {
	if d.damage > 0 && len(up.Data) > 0 {
		d.damage--
		up.Data[len(up.Data)/2] ^= 1
	}
	if f := d.byID(up.ID); f != nil {
		f.Data, f.ModTime = up.Data, up.ModTime
		d.did = append(d.did, "replace "+d.path(f))
		return f
	}
	d.add(up)
	d.did = append(d.did, "receive "+d.path(up))
	return up
}

func (d *Drive) inside(f, dir *File) bool {
	for in := d.byID(f.In); in != nil; in = d.byID(in.In) {
		if in == dir {
			return true
		}
	}
	return false
}

// is tells whether a search of Google Drive's finds f.
func (d *Drive) is(f *File, search string) (is bool, err error) {
	defer func() {
		if e, ok := recover().(error); ok {
			err = e
		}
	}()
	q := &query{d: d, f: f, words: split(search)}
	if is = q.any(); len(q.words) > 0 {
		return false, fmt.Errorf("doesn't know %q", q.words)
	}
	return is, nil
}

// split cuts a search in words. Those that were in quotes keep the first one.
func split(s string) (out []string) {
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		n := 1
		switch {
		case s[0] == '\'':
			word := "'"
			for ; n < len(s) && s[n] != '\''; n++ {
				if s[n] == '\\' {
					n++
				}
				word += s[n : n+1]
			}
			out, s = append(out, word), s[min(n+1, len(s)):]
			continue
		case strings.ContainsRune("()", rune(s[0])):
		case strings.ContainsRune("!<>=", rune(s[0])):
			for n < len(s) && s[n] == '=' {
				n++
			}
		default:
			for n < len(s) && !strings.ContainsRune(" ()!<>='", rune(s[n])) {
				n++
			}
		}
		out, s = append(out, s[:n]), s[n:]
	}
	return out
}

type query struct {
	d     *Drive
	f     *File
	words []string
}

func (q *query) next() string {
	if len(q.words) == 0 {
		panic(fmt.Errorf("ends too soon"))
	}
	w := q.words[0]
	q.words = q.words[1:]
	return w
}

func (q *query) take(word string) bool {
	if len(q.words) == 0 || q.words[0] != word {
		return false
	}
	q.words = q.words[1:]
	return true
}

func (q *query) any() bool {
	is := q.all()
	for q.take("or") {
		is = q.all() || is
	}
	return is
}

func (q *query) all() bool {
	is := q.one()
	for q.take("and") {
		is = q.one() && is
	}
	return is
}

func (q *query) one() bool {
	if q.take("(") {
		is := q.any()
		if !q.take(")") {
			panic(fmt.Errorf("a ( without its )"))
		}
		return is
	}
	what := q.next()
	if id, quoted := strings.CutPrefix(what, "'"); quoted {
		if q.next() != "in" || q.next() != "parents" {
			panic(fmt.Errorf("doesn't know what %s is in", id))
		}
		return q.f.In == id
	}
	how, value := q.next(), strings.TrimPrefix(q.next(), "'")
	told := q.d.tell(q.f)
	have := fmt.Sprint(told[what])
	if _, known := told[what]; !known {
		panic(fmt.Errorf("doesn't know %s", what))
	}
	if what == "modifiedTime" {
		have = have[:len("2006-01-02T15:04:05")]
	}
	switch how {
	case "=":
		return have == value
	case "!=":
		return have != value
	case ">=":
		return have >= value
	case "<=":
		return have <= value
	}
	panic(fmt.Errorf("doesn't know %s", how))
}

// conns are connections to be served.
type conns struct {
	ch   chan net.Conn
	once sync.Once
	over chan struct{}
}

func (c *conns) Accept() (net.Conn, error) {
	select {
	case conn := <-c.ch:
		return conn, nil
	case <-c.over:
		return nil, net.ErrClosed
	}
}

func (c *conns) Close() error {
	c.once.Do(func() { close(c.over) })
	return nil
}

func (c *conns) Addr() net.Addr { return &net.TCPAddr{} }

func certificate(t testing.TB) (cert tls.Certificate, authority []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	like := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "drivetest"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		DNSNames: []string{"googleapis.com", "*.googleapis.com"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, like, like, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
