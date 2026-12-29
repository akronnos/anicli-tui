package crypto

import (
	"archive/tar"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
)

// ContextReaderAt extends io.ReaderAt with request cancellation support.
type ContextReaderAt interface {
	io.ReaderAt
	ReadAtContext(ctx context.Context, p []byte, off int64) (int, error)
}

// SafeJoinExtract validates that entryName does not escape absBase (blocking
// zip-slip / path traversal) and returns the clean joined destination path.
func SafeJoinExtract(absBase, entryName string) (string, error) {
	return safeJoinExtract(absBase, entryName)
}

// KeyMaterial holds the salt, AES-256 key, and base IV derived from an OpenSSL
// "Salted__" header via PBKDF2-HMAC-SHA256.
type KeyMaterial struct {
	Salt []byte
	Key  []byte
	IV   []byte
}

// ParseOpenSSLHeader validates the 16-byte OpenSSL header ("Salted__" + 8-byte
// salt) and derives the AES-256 key and base IV.
func ParseOpenSSLHeader(hdr []byte, password string) (KeyMaterial, error) {
	if len(hdr) < HeaderSize || string(hdr[:8]) != OpenSSLHeaderMagic {
		return KeyMaterial{}, ErrInvalidHeader
	}
	salt := append([]byte(nil), hdr[8:HeaderSize]...)
	key, iv, err := deriveKeyIV(password, salt)
	if err != nil {
		return KeyMaterial{}, err
	}
	return KeyMaterial{Salt: salt, Key: key, IV: iv}, nil
}

// CipherRange describes the exact ciphertext slice in an OpenSSL AES-256-CBC
// file required to decrypt a plaintext subrange [plainOff, plainOff+plainLen).
type CipherRange struct {
	Offset         int64 // byte offset in the .tar.enc ciphertext file
	Length         int64 // byte count to read from the .tar.enc ciphertext file
	SkipLead       int   // leading decrypted plaintext bytes to discard (0..15)
	PlainLength    int64 // exact plaintext bytes to emit
	HasPrependedIV bool  // true when the first 16 bytes of the range act as CBC IV
}

// CipherRangeForPlain computes the minimal contiguous ciphertext range required
// to independently decrypt plaintext bytes [plainOff, plainOff+plainLen).
func CipherRangeForPlain(plainOff, plainLen int64) (CipherRange, error) {
	if plainOff < 0 || plainLen < 0 {
		return CipherRange{}, i18n.Error("invalid decryption range (negative)")
	}
	if plainLen == 0 {
		return CipherRange{}, nil
	}
	const bs = int64(AESBlockSize)
	startBlock := plainOff / bs
	skipLead := int(plainOff % bs)
	endBlock := (plainOff + plainLen + bs - 1) / bs
	numBlocks := endBlock - startBlock

	if startBlock == 0 {
		return CipherRange{
			Offset:         int64(HeaderSize),
			Length:         numBlocks * bs,
			SkipLead:       skipLead,
			PlainLength:    plainLen,
			HasPrependedIV: false,
		}, nil
	}
	return CipherRange{
		Offset:         int64(HeaderSize) + (startBlock-1)*bs,
		Length:         (numBlocks + 1) * bs,
		SkipLead:       skipLead,
		PlainLength:    plainLen,
		HasPrependedIV: true,
	}, nil
}

// SubrangeDecryptReader streams decrypted plaintext for an arbitrary subrange
// of an OpenSSL AES-256-CBC stream using constant RAM (~64 KiB).
type SubrangeDecryptReader struct {
	src         io.Reader
	mode        cipher.BlockMode
	ctRemaining int64
	plainRem    int64
	skipLead    int
	buf         []byte
	off         int
	end         int
}

// NewSubrangeDecryptReader constructs a streaming decryptor for the ciphertext
// bytes described by cr. src MUST be positioned at cr.Offset and yield at least
// cr.Length bytes.
func NewSubrangeDecryptReader(src io.Reader, km KeyMaterial, cr CipherRange) (*SubrangeDecryptReader, error) {
	if cr.PlainLength == 0 {
		return &SubrangeDecryptReader{}, nil
	}
	if cr.Length <= 0 || cr.Length%int64(AESBlockSize) != 0 {
		return nil, ErrInvalidPadding
	}
	block, err := aes.NewCipher(km.Key)
	if err != nil {
		return nil, err
	}

	ctRem := cr.Length
	iv := km.IV
	if cr.HasPrependedIV {
		if ctRem < int64(AESBlockSize*2) {
			return nil, ErrInvalidPadding
		}
		var ivBuf [AESBlockSize]byte
		if _, err := io.ReadFull(src, ivBuf[:]); err != nil {
			return nil, err
		}
		iv = ivBuf[:]
		ctRem -= int64(AESBlockSize)
	}

	const subBufSize = 64 * 1024 // multiple of 16 bytes
	return &SubrangeDecryptReader{
		src:         src,
		mode:        cipher.NewCBCDecrypter(block, iv),
		ctRemaining: ctRem,
		plainRem:    cr.PlainLength,
		skipLead:    cr.SkipLead,
		buf:         make([]byte, subBufSize),
	}, nil
}

func (r *SubrangeDecryptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.off == r.end {
		if r.plainRem <= 0 {
			return 0, io.EOF
		}
		if r.ctRemaining <= 0 {
			return 0, io.ErrUnexpectedEOF
		}
		want := int64(len(r.buf))
		if want > r.ctRemaining {
			want = r.ctRemaining
		}
		if _, err := io.ReadFull(r.src, r.buf[:want]); err != nil {
			return 0, err
		}
		r.ctRemaining -= want
		r.mode.CryptBlocks(r.buf[:want], r.buf[:want])

		start := 0
		if r.skipLead > 0 {
			start = r.skipLead
			r.skipLead = 0
		}
		avail := int64(int(want) - start)
		if avail > r.plainRem {
			avail = r.plainRem
		}
		r.off = start
		r.end = start + int(avail)
	}
	n := copy(p, r.buf[r.off:r.end])
	r.off += n
	r.plainRem -= int64(n)
	return n, nil
}

// RandomAccessDecryptor provides concurrency-safe io.ReaderAt random-access
// decryption over any OpenSSL AES-256-CBC ciphertext io.ReaderAt (local file,
// memory buffer, or remote HTTP Range/rclone source).
type RandomAccessDecryptor struct {
	ra         io.ReaderAt
	cipherSize int64
	plainSize  int64
	km         KeyMaterial
	block      cipher.Block
}

// NewRandomAccessDecryptor reads the 16-byte OpenSSL salt header and the final
// AES block(s) to verify PKCS#7 padding and compute the exact plaintext length.
func NewRandomAccessDecryptor(ra io.ReaderAt, cipherSize int64, password string) (*RandomAccessDecryptor, error) {
	if cipherSize < int64(HeaderSize+AESBlockSize) {
		return nil, ErrInvalidHeader
	}
	ctLen := cipherSize - int64(HeaderSize)
	if ctLen%int64(AESBlockSize) != 0 {
		return nil, ErrInvalidPadding
	}

	var hdr [HeaderSize]byte
	if err := readFullAt(ra, hdr[:], 0); err != nil {
		return nil, i18n.Errorf("read encrypted header: %w", err)
	}
	km, err := ParseOpenSSLHeader(hdr[:], password)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(km.Key)
	if err != nil {
		return nil, err
	}

	// Verify final PKCS#7 padding block to determine exact plaintext size and catch wrong passwords early.
	numBlocks := ctLen / int64(AESBlockSize)
	var (
		lastIV    [AESBlockSize]byte
		lastCT    [AESBlockSize]byte
		lastPlain [AESBlockSize]byte
	)
	if numBlocks == 1 {
		copy(lastIV[:], km.IV)
		if err := readFullAt(ra, lastCT[:], int64(HeaderSize)); err != nil {
			return nil, i18n.Errorf("read last encrypted block: %w", err)
		}
	} else {
		var tail [AESBlockSize * 2]byte
		if err := readFullAt(ra, tail[:], cipherSize-int64(len(tail))); err != nil {
			return nil, i18n.Errorf("read last encrypted blocks: %w", err)
		}
		copy(lastIV[:], tail[:AESBlockSize])
		copy(lastCT[:], tail[AESBlockSize:])
	}
	cipher.NewCBCDecrypter(block, lastIV[:]).CryptBlocks(lastPlain[:], lastCT[:])
	unpadded, err := pkcs7Unpad(lastPlain[:])
	if err != nil {
		return nil, ErrInvalidPadding
	}
	padLen := int64(AESBlockSize - len(unpadded))
	plainSize := ctLen - padLen

	return &RandomAccessDecryptor{
		ra:         ra,
		cipherSize: cipherSize,
		plainSize:  plainSize,
		km:         km,
		block:      block,
	}, nil
}

// NewRandomAccessDecryptorWithKey constructs a RandomAccessDecryptor using
// pre-verified key material and plaintext length (skipping redundant header/tail
// round-trips and PBKDF2 key derivation).
func NewRandomAccessDecryptorWithKey(ra io.ReaderAt, cipherSize, plainSize int64, km KeyMaterial) (*RandomAccessDecryptor, error) {
	if ra == nil {
		return nil, i18n.Error("nil ReaderAt in RandomAccessDecryptor")
	}
	if cipherSize < int64(HeaderSize+AESBlockSize) {
		return nil, ErrInvalidHeader
	}
	ctLen := cipherSize - int64(HeaderSize)
	if ctLen%int64(AESBlockSize) != 0 {
		return nil, ErrInvalidPadding
	}
	if plainSize < 0 || plainSize > ctLen {
		return nil, ErrInvalidPadding
	}
	if len(km.Key) != 32 || len(km.IV) != AESBlockSize {
		return nil, i18n.Error("invalid key material")
	}
	block, err := aes.NewCipher(km.Key)
	if err != nil {
		return nil, err
	}
	return &RandomAccessDecryptor{
		ra:         ra,
		cipherSize: cipherSize,
		plainSize:  plainSize,
		km:         km,
		block:      block,
	}, nil
}

func (d *RandomAccessDecryptor) PlainSize() int64         { return d.plainSize }
func (d *RandomAccessDecryptor) CipherSize() int64        { return d.cipherSize }
func (d *RandomAccessDecryptor) KeyMaterial() KeyMaterial { return d.km }

func (d *RandomAccessDecryptor) ReadAt(p []byte, off int64) (int, error) {
	return d.ReadAtContext(context.Background(), p, off)
}

func (d *RandomAccessDecryptor) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if off < 0 {
		return 0, i18n.Error("negative offset in RandomAccessDecryptor")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= d.plainSize {
		return 0, io.EOF
	}
	want := len(p)
	hitEOF := false
	if off+int64(want) > d.plainSize {
		want = int(d.plainSize - off)
		hitEOF = true
	}

	cr, err := CipherRangeForPlain(off, int64(want))
	if err != nil {
		return 0, err
	}
	raw := make([]byte, cr.Length)
	if err := readFullAtContext(ctx, d.ra, raw, cr.Offset); err != nil {
		return 0, err
	}

	var (
		iv []byte
		ct []byte
	)
	if cr.HasPrependedIV {
		iv = raw[:AESBlockSize]
		ct = raw[AESBlockSize:]
	} else {
		iv = d.km.IV
		ct = raw
	}
	cipher.NewCBCDecrypter(d.block, iv).CryptBlocks(ct, ct)
	copy(p[:want], ct[cr.SkipLead:cr.SkipLead+want])
	if hitEOF && want < len(p) {
		return want, io.EOF
	}
	return want, nil
}

// TarEntryMeta describes one file or directory discovered inside an encrypted
// tar archive, including the exact plaintext tar byte offset of its payload.
type TarEntryMeta struct {
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	ModTime    time.Time `json:"mod_time"`
	IsDir      bool      `json:"is_dir"`
	DataOffset int64     `json:"data_offset"`
	// Part says which file of a container in parts holds the entry: 0 for the
	// container itself, n for its n-th added part.
	Part int `json:"part,omitempty"`
	// Was is the path that it came with, if it was moved inside the container
	// since. What has it at that path has the same file.
	Was string `json:"was,omitempty"`
}

// PeekEncryptedTar walks all tar headers of an OpenSSL AES-256-CBC .tar.enc
// archive using sparse random-access seeks, jumping over file payloads so only
// tiny header windows (~8 KiB per file) are read from ra.
func PeekEncryptedTar(
	ctx context.Context,
	ra io.ReaderAt,
	cipherSize int64,
	password string,
	onEntry func(TarEntryMeta),
) ([]TarEntryMeta, int64, KeyMaterial, error) {
	if ctx.Err() != nil {
		return nil, 0, KeyMaterial{}, ctx.Err()
	}
	dec, err := NewRandomAccessDecryptor(ra, cipherSize, password)
	if err != nil {
		return nil, 0, KeyMaterial{}, err
	}
	entries, err := PeekEncryptedTarWithDecryptor(ctx, dec, onEntry)
	if err != nil {
		return nil, 0, KeyMaterial{}, err
	}
	return entries, dec.PlainSize(), dec.KeyMaterial(), nil
}

// PeekEncryptedTarWithDecryptor walks tar headers using an already-opened
// RandomAccessDecryptor (avoids redundant header/tail reads when checking caches).
// If the archive begins with an embedded AniCLI PAX global index header, all
// entries are returned in O(1) without seeking across file payloads!
func PeekEncryptedTarWithDecryptor(
	ctx context.Context,
	dec *RandomAccessDecryptor,
	onEntry func(TarEntryMeta),
) ([]TarEntryMeta, error) {
	entries, _, err := PeekEncryptedTarWithDecryptorMeta(ctx, dec, onEntry)
	return entries, err
}

// PeekEncryptedTarWithDecryptorMeta is identical to PeekEncryptedTarWithDecryptor
// and also reports whether the index came from an O(1) embedded PAX global header.
func PeekEncryptedTarWithDecryptorMeta(
	ctx context.Context,
	dec *RandomAccessDecryptor,
	onEntry func(TarEntryMeta),
) ([]TarEntryMeta, bool, error) {
	return ResumeEncryptedTarPeek(ctx, dec, nil, onEntry)
}

// ResumeEncryptedTarPeek goes on after the entries that an earlier walk of the
// same archive found. onEntry is only called for the new ones.
func ResumeEncryptedTarPeek(
	ctx context.Context,
	dec *RandomAccessDecryptor,
	found []TarEntryMeta,
	onEntry func(TarEntryMeta),
) ([]TarEntryMeta, bool, error) {
	bs := newBufferedReadSeeker(ctx, dec, dec.PlainSize(), 8*1024)
	entries := slices.Clone(found)
	if n := len(entries); n > 0 {
		last := entries[n-1]
		if _, err := bs.Seek(last.DataOffset+(last.Size+511)/512*512, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	tr := tar.NewReader(bs)

	for {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			// Catch the ~1/256 PKCS#7 false positive on wrong password when tar header #0 fails.
			if len(entries) == 0 && errors.Is(err, tar.ErrHeader) {
				return nil, false, ErrInvalidPadding
			}
			return nil, false, i18n.Errorf("read tar header: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			if len(entries) == 0 {
				// archive/tar's parsePAX reads exact PAX payload bytes without yet
				// consuming the trailing 512-byte block padding (deferred to next Next()).
				// Round up to the 512-byte tar block boundary for the exact start of entry #0.
				baseOff := ((bs.Offset() + 511) / 512) * 512
				if fastEntries, ok := DecodeArchiveIndexPAX(hdr, baseOff); ok {
					for _, m := range fastEntries {
						if onEntry != nil {
							onEntry(m)
						}
					}
					return fastEntries, true, nil
				}
			}
			continue
		}
		if hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		cleanPath := strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./")
		cleanPath = strings.TrimLeft(cleanPath, "/")
		if cleanPath == "" {
			continue
		}
		isDir := hdr.Typeflag == tar.TypeDir || strings.HasSuffix(cleanPath, "/")
		cleanPath = strings.TrimRight(cleanPath, "/")
		if cleanPath == "" {
			continue
		}
		meta := TarEntryMeta{
			Path:       cleanPath,
			Size:       hdr.Size,
			ModTime:    hdr.ModTime,
			IsDir:      isDir,
			DataOffset: bs.Offset(),
		}
		if isDir {
			meta.Size = 0
		}
		entries = append(entries, meta)
		if onEntry != nil {
			onEntry(meta)
		}
	}
	return entries, false, nil
}

// bufferedReadSeeker adapts an io.ReaderAt into an io.ReadSeeker with a small
// read-ahead cache window. Because tar.Reader discards unread file payloads via
// Seek(n-1, SeekCurrent) + 1-byte read followed immediately by the next 512-byte
// tar header, a 16 KiB window fetches BOTH the verification byte and the entire
// next PAX+USTAR tar header in a single underlying ReadAt call!
type bufferedReadSeeker struct {
	ctx      context.Context
	ra       io.ReaderAt
	size     int64
	pos      int64
	buf      []byte
	bufStart int64
	bufEnd   int64
}

func newBufferedReadSeeker(ctx context.Context, ra io.ReaderAt, size int64, window int) *bufferedReadSeeker {
	if window < 4096 {
		window = 4096
	}
	return &bufferedReadSeeker{
		ctx:  ctx,
		ra:   ra,
		size: size,
		buf:  make([]byte, window),
	}
}

func (b *bufferedReadSeeker) Offset() int64 { return b.pos }

func (b *bufferedReadSeeker) Read(p []byte) (int, error) {
	if b.ctx != nil && b.ctx.Err() != nil {
		return 0, b.ctx.Err()
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.pos >= b.size {
		return 0, io.EOF
	}
	if b.pos < b.bufStart || b.pos >= b.bufEnd {
		want := int64(len(b.buf))
		if b.pos+want > b.size {
			want = b.size - b.pos
		}
		if want <= 0 {
			return 0, io.EOF
		}
		// Pass the context down when the source supports it, so cancelling a
		// peek aborts the in-flight remote range read instead of waiting it out.
		var (
			n   int
			err error
		)
		if cra, ok := b.ra.(ContextReaderAt); ok && b.ctx != nil {
			n, err = cra.ReadAtContext(b.ctx, b.buf[:want], b.pos)
		} else {
			n, err = b.ra.ReadAt(b.buf[:want], b.pos)
		}
		if n > 0 {
			b.bufStart = b.pos
			b.bufEnd = b.pos + int64(n)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			if n == 0 {
				return 0, err
			}
		}
		if n == 0 {
			return 0, io.EOF
		}
	}
	avail := b.buf[b.pos-b.bufStart : b.bufEnd-b.bufStart]
	n := copy(p, avail)
	b.pos += int64(n)
	return n, nil
}

func (b *bufferedReadSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = b.pos + offset
	case io.SeekEnd:
		next = b.size + offset
	default:
		return 0, i18n.Error("invalid whence in Seek")
	}
	if next < 0 {
		return 0, i18n.Error("seek before the start of the file")
	}
	b.pos = next
	return next, nil
}

func readFullAt(ra io.ReaderAt, buf []byte, off int64) error {
	return readFullAtContext(context.Background(), ra, buf, off)
}

func readFullAtContext(ctx context.Context, ra io.ReaderAt, buf []byte, off int64) error {
	done := 0
	cra, hasCtx := ra.(ContextReaderAt)
	for done < len(buf) {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		var (
			n   int
			err error
		)
		if hasCtx && ctx != nil {
			n, err = cra.ReadAtContext(ctx, buf[done:], off+int64(done))
		} else {
			n, err = ra.ReadAt(buf[done:], off+int64(done))
		}
		done += n
		if done == len(buf) {
			return nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if n == 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}
