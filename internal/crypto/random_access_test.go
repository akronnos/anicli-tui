package crypto

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

type countingReaderAt struct {
	ra        io.ReaderAt
	bytesRead atomic.Int64
	calls     atomic.Int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ra.ReadAt(p, off)
	c.bytesRead.Add(int64(n))
	c.calls.Add(1)
	return n, err
}

type tinyChunkReader struct {
	src  io.Reader
	step int
}

func (t *tinyChunkReader) Read(p []byte) (int, error) {
	if len(p) > t.step {
		p = p[:t.step]
	}
	return t.src.Read(p)
}

func TestRandomAccessDecryptorAndSubrangeStream(t *testing.T) {
	const pass = "random-access-pass!"
	plain := make([]byte, 200*1024+37)
	for i := range plain {
		plain[i] = byte((i*53 + 19) % 251)
	}

	var encBuf bytes.Buffer
	ew, err := NewEncryptWriter(&encBuf, pass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ew.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}
	cipherBytes := encBuf.Bytes()

	dec, err := NewRandomAccessDecryptor(bytes.NewReader(cipherBytes), int64(len(cipherBytes)), pass)
	if err != nil {
		t.Fatalf("NewRandomAccessDecryptor: %v", err)
	}
	if dec.PlainSize() != int64(len(plain)) {
		t.Fatalf("PlainSize = %d, want %d", dec.PlainSize(), len(plain))
	}

	// Test ReadAt across unaligned, aligned, block-0, mid-file, and tail ranges.
	cases := [][2]int64{
		{0, 1},
		{0, 16},
		{0, 35},
		{5, 12},
		{15, 1},
		{16, 16},
		{17, 3},
		{512, 1024},
		{65533, 4099},
		{int64(len(plain)) - 25, 25},
		{int64(len(plain)) - 10, 100}, // past EOF clamps cleanly
	}
	for _, tc := range cases {
		off, ln := tc[0], tc[1]
		buf := make([]byte, ln)
		n, rerr := dec.ReadAt(buf, off)
		wantEnd := off + ln
		wantEOF := false
		if wantEnd > int64(len(plain)) {
			wantEnd = int64(len(plain))
			wantEOF = true
		}
		want := plain[off:wantEnd]
		if n != len(want) || !bytes.Equal(buf[:n], want) {
			t.Fatalf("ReadAt(%d, %d) mismatch: got %d bytes err=%v", off, ln, n, rerr)
		}
		if wantEOF && !errors.Is(rerr, io.EOF) {
			t.Fatalf("ReadAt(%d, %d) expected io.EOF, got %v", off, ln, rerr)
		}
		if !wantEOF && rerr != nil {
			t.Fatalf("ReadAt(%d, %d) unexpected err: %v", off, ln, rerr)
		}

		// Also verify SubrangeDecryptReader with tiny 137-byte reads!
		cr, err := CipherRangeForPlain(off, int64(len(want)))
		if err != nil {
			t.Fatalf("CipherRangeForPlain(%d, %d): %v", off, len(want), err)
		}
		ctSlice := cipherBytes[cr.Offset : cr.Offset+cr.Length]
		sr, err := NewSubrangeDecryptReader(&tinyChunkReader{src: bytes.NewReader(ctSlice), step: 137}, dec.KeyMaterial(), cr)
		if err != nil {
			t.Fatalf("NewSubrangeDecryptReader(%d, %d): %v", off, len(want), err)
		}
		gotSub, err := io.ReadAll(sr)
		if err != nil {
			t.Fatalf("Subrange ReadAll(%d, %d): %v", off, len(want), err)
		}
		if !bytes.Equal(gotSub, want) {
			t.Fatalf("Subrange(%d, %d) mismatch: got %d bytes, want %d", off, len(want), len(gotSub), len(want))
		}
	}

	// Wrong password must fail
	if _, err := NewRandomAccessDecryptor(bytes.NewReader(cipherBytes), int64(len(cipherBytes)), "wrong-pass"); !errors.Is(err, ErrInvalidPadding) {
		t.Fatalf("expected ErrInvalidPadding on wrong password, got %v", err)
	}
}

func TestPeekEncryptedTarReadsOnlyHeadersAndExtractsSingleEntry(t *testing.T) {
	const pass = "peek-tar-secret"
	ep1 := bytes.Repeat([]byte("A1B2C3D4"), 256*1024) // 2 MiB
	ep2 := make([]byte, 1500*1024+13)                 // ~1.5 MiB
	for i := range ep2 {
		ep2[i] = byte((i*29 + 5) % 251)
	}
	cover := []byte("fake-cover-jpg-bytes")
	empty := []byte{}

	var encBuf bytes.Buffer
	ew, err := NewEncryptWriter(&encBuf, pass)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	now := time.Now().UTC().Truncate(time.Second)

	items := []struct {
		name string
		data []byte
	}{
		{"SAO/Season 1/ep01.mkv", ep1},
		{"SAO/Season 1/ep02.mkv", ep2},
		{"SAO/cover.jpg", cover},
		{"SAO/empty.txt", empty},
	}
	for _, it := range items {
		if err := tw.WriteHeader(&tar.Header{
			Name:     it.name,
			Mode:     0o644,
			Size:     int64(len(it.data)),
			ModTime:  now,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}); err != nil {
			t.Fatal(err)
		}
		if len(it.data) > 0 {
			if _, err := tw.Write(it.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}
	cipherBytes := encBuf.Bytes()

	cra := &countingReaderAt{ra: bytes.NewReader(cipherBytes)}
	entries, plainSize, km, err := PeekEncryptedTar(context.Background(), cra, int64(len(cipherBytes)), pass, nil)
	if err != nil {
		t.Fatalf("PeekEncryptedTar: %v", err)
	}
	if plainSize <= int64(len(ep1)+len(ep2)) {
		t.Fatalf("unexpected plainSize: %d", plainSize)
	}
	if len(entries) != len(items) {
		t.Fatalf("entries = %d, want %d", len(entries), len(items))
	}

	// Sparse seek MUST read far less than the 3.5 MiB archive size!
	readRatio := float64(cra.bytesRead.Load()) / float64(len(cipherBytes))
	if readRatio > 0.05 {
		t.Fatalf("PeekEncryptedTar read too much data: %d / %d bytes (%.1f%%)", cra.bytesRead.Load(), len(cipherBytes), readRatio*100)
	}

	// Extract ONLY ep02.mkv directly using its DataOffset!
	ep2Meta := entries[1]
	if ep2Meta.Path != "SAO/Season 1/ep02.mkv" || ep2Meta.Size != int64(len(ep2)) {
		t.Fatalf("unexpected ep2 meta: %+v", ep2Meta)
	}
	cr, err := CipherRangeForPlain(ep2Meta.DataOffset, ep2Meta.Size)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := NewSubrangeDecryptReader(bytes.NewReader(cipherBytes[cr.Offset:cr.Offset+cr.Length]), km, cr)
	if err != nil {
		t.Fatal(err)
	}
	gotEp2, err := io.ReadAll(sr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotEp2, ep2) {
		t.Fatalf("partial extract ep02 mismatch: got %d bytes, want %d", len(gotEp2), len(ep2))
	}
}

func TestEmbeddedPAXGlobalIndexProvidesO1PeekAndExactOffsets(t *testing.T) {
	const pass = "pax-index-o1-pass!"
	now := time.Now().UTC().Truncate(time.Second)

	const numFiles = 30
	payloads := make([][]byte, numFiles)
	names := make([]string, numFiles)
	relMetas := make([]TarEntryMeta, numFiles)

	var relCursor int64
	for i := 0; i < numFiles; i++ {
		names[i] = fmt.Sprintf("SAO/Season 1/ep%02d.mkv", i+1)
		sz := 64*1024 + i*137 // varied non-block-aligned sizes
		b := make([]byte, sz)
		for j := range b {
			b[j] = byte((j*19 + i*7) % 251)
		}
		payloads[i] = b

		hdr := &tar.Header{
			Name:     names[i],
			Mode:     0o644,
			Size:     int64(sz),
			ModTime:  now,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}
		var hdrCnt paxByteCounter
		if err := tar.NewWriter(&hdrCnt).WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		relDataOff := relCursor + int64(hdrCnt)
		relMetas[i] = TarEntryMeta{
			Path:       names[i],
			Size:       int64(sz),
			ModTime:    now,
			DataOffset: relDataOff,
		}
		padded := ((int64(sz) + 511) / 512) * 512
		relCursor = relDataOff + padded
	}

	idxHdr, _, err := NewArchiveIndexPAXHeader(relMetas)
	if err != nil || idxHdr == nil {
		t.Fatalf("NewArchiveIndexPAXHeader failed: hdr=%v err=%v", idxHdr, err)
	}

	var encBuf bytes.Buffer
	ew, err := NewEncryptWriter(&encBuf, pass)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	if err := tw.WriteHeader(idxHdr); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < numFiles; i++ {
		if err := tw.WriteHeader(&tar.Header{
			Name:     names[i],
			Mode:     0o644,
			Size:     int64(len(payloads[i])),
			ModTime:  now,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(payloads[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}
	cipherBytes := encBuf.Bytes()

	cra := &countingReaderAt{ra: bytes.NewReader(cipherBytes)}
	dec, err := NewRandomAccessDecryptor(cra, int64(len(cipherBytes)), pass)
	if err != nil {
		t.Fatalf("NewRandomAccessDecryptor: %v", err)
	}
	gotEntries, embedded, err := PeekEncryptedTarWithDecryptorMeta(context.Background(), dec, nil)
	if err != nil {
		t.Fatalf("PeekEncryptedTarWithDecryptorMeta: %v", err)
	}
	if !embedded {
		t.Fatal("expected embedded PAX index fast path to trigger")
	}
	if len(gotEntries) != numFiles {
		t.Fatalf("entries = %d, want %d", len(gotEntries), numFiles)
	}
	// O(1) guarantee: header(16B) + tail(32B) + 1 read of PAX global header (<= 4 calls total for 30 files!).
	if calls := cra.calls.Load(); calls > 4 {
		t.Fatalf("expected O(1) <=4 ReadAt calls for %d files, got %d", numFiles, calls)
	}

	// Verify exact DataOffset extraction on first, middle, and last files!
	for _, idx := range []int{0, numFiles / 2, numFiles - 1} {
		m := gotEntries[idx]
		cr, err := CipherRangeForPlain(m.DataOffset, m.Size)
		if err != nil {
			t.Fatalf("entry %d CipherRangeForPlain: %v", idx, err)
		}
		sr, err := NewSubrangeDecryptReader(bytes.NewReader(cipherBytes[cr.Offset:cr.Offset+cr.Length]), dec.KeyMaterial(), cr)
		if err != nil {
			t.Fatalf("entry %d NewSubrangeDecryptReader: %v", idx, err)
		}
		got, err := io.ReadAll(sr)
		if err != nil {
			t.Fatalf("entry %d ReadAll: %v", idx, err)
		}
		if !bytes.Equal(got, payloads[idx]) {
			t.Fatalf("entry %d (%s) payload mismatch via PAX index offset %d", idx, m.Path, m.DataOffset)
		}
	}
}

// stallingReaderAt serves bytes until armed; afterwards every read hangs like
// a stuck network range request until its context is cancelled (or, for a
// read issued without a usable context, until a safety timeout).
type stallingReaderAt struct {
	data  []byte
	armed atomic.Bool
}

func (s *stallingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	return s.ReadAtContext(context.Background(), p, off)
}

func (s *stallingReaderAt) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if s.armed.Load() {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(3 * time.Second):
			return 0, errors.New("stalled read was never cancelled")
		}
	}
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	n := copy(p, s.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// Cancelling a peek must abort the in-flight remote read, not wait it out:
// the tar walker's buffered reader used to drop the context on the way down.
func TestPeekCancellationAbortsInFlightRead(t *testing.T) {
	const pass = "cancel-peek"
	var encBuf bytes.Buffer
	ew, err := NewEncryptWriter(&encBuf, pass)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	payload := bytes.Repeat([]byte("x"), 64*1024)
	for _, name := range []string{"Show/ep01.mkv", "Show/ep02.mkv"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(payload)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}

	src := &stallingReaderAt{data: encBuf.Bytes()}
	dec, err := NewRandomAccessDecryptor(src, int64(encBuf.Len()), pass)
	if err != nil {
		t.Fatal(err)
	}
	src.armed.Store(true) // the connection stalls once the tar walk starts

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err = PeekEncryptedTarWithDecryptor(ctx, dec, nil)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from a cancelled peek, got %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("cancelled peek took %v: the stalled read ignored the context", elapsed)
	}
}
