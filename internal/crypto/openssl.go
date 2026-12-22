package crypto

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// OpenSSLHeaderMagic is the 8-byte prefix written by `openssl enc -salt`.
	OpenSSLHeaderMagic = "Salted__"
	SaltSize           = 8
	HeaderSize         = len(OpenSSLHeaderMagic) + SaltSize // 16 bytes
	PBKDF2Iterations   = 10000                              // OpenSSL default for -pbkdf2
	AES256KeySize      = 32
	AESBlockSize       = aes.BlockSize // 16 bytes
	streamBufSize      = 256 * 1024    // 256 KiB, multiple of 16 bytes
)

var (
	ErrInvalidHeader  = errors.New("cabeçalho OpenSSL inválido (esperado 'Salted__')")
	ErrInvalidPadding = errors.New("falha ao descriptografar: senha incorreta ou arquivo corrompido")
	ErrEmptyPassword  = errors.New("senha de criptografia vazia")
)

// EncryptedSize returns the exact ciphertext byte length for a plaintext stream
// of plainSize bytes using OpenSSL AES-256-CBC with salt header + PKCS#7 padding.
func EncryptedSize(plainSize int64) int64 {
	pad := int64(AESBlockSize) - (plainSize % int64(AESBlockSize))
	return int64(HeaderSize) + plainSize + pad
}

func deriveKeyIV(password string, salt []byte) (key, iv []byte, err error) {
	if password == "" {
		return nil, nil, ErrEmptyPassword
	}
	if len(salt) != SaltSize {
		return nil, nil, fmt.Errorf("tamanho de salt inválido: %d", len(salt))
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, PBKDF2Iterations, AES256KeySize+AESBlockSize)
	if err != nil {
		return nil, nil, fmt.Errorf("derivar chave PBKDF2: %w", err)
	}
	return dk[:AES256KeySize], dk[AES256KeySize:], nil
}

// EncryptWriter streams plaintext through OpenSSL-compatible AES-256-CBC
// (`openssl enc -aes-256-cbc -pbkdf2 -iter 10000 -md sha256 -salt`) with
// zero per-write allocations using a reusable 256 KiB block buffer.
type EncryptWriter struct {
	dst    io.Writer
	mode   cipher.BlockMode
	tail   [AESBlockSize]byte
	tailN  int
	outBuf []byte
	closed bool
}

// NewEncryptWriter writes the 16-byte OpenSSL salt header immediately and
// returns a streaming WriteCloser. Caller MUST call Close() to flush the final
// PKCS#7-padded AES block.
func NewEncryptWriter(dst io.Writer, password string) (*EncryptWriter, error) {
	salt := make([]byte, SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("gerar salt aleatório: %w", err)
	}
	return NewEncryptWriterWithSalt(dst, password, salt)
}

// NewEncryptWriterWithSalt is identical to NewEncryptWriter with a caller-supplied
// 8-byte salt (useful for deterministic interoperability tests).
func NewEncryptWriterWithSalt(dst io.Writer, password string, salt []byte) (*EncryptWriter, error) {
	key, iv, err := deriveKeyIV(password, salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	var hdr [HeaderSize]byte
	copy(hdr[:8], OpenSSLHeaderMagic)
	copy(hdr[8:], salt)
	if _, err := dst.Write(hdr[:]); err != nil {
		return nil, fmt.Errorf("gravar cabeçalho criptografado: %w", err)
	}
	return &EncryptWriter{
		dst:    dst,
		mode:   cipher.NewCBCEncrypter(block, iv),
		outBuf: make([]byte, streamBufSize),
	}, nil
}

func (w *EncryptWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errors.New("escrita em EncryptWriter fechado")
	}
	total := len(p)
	if total == 0 {
		return 0, nil
	}

	// Complete any partial 16-byte tail block first.
	if w.tailN > 0 {
		need := AESBlockSize - w.tailN
		if len(p) < need {
			copy(w.tail[w.tailN:], p)
			w.tailN += len(p)
			return total, nil
		}
		copy(w.tail[w.tailN:], p[:need])
		p = p[need:]
		w.tailN = 0

		w.mode.CryptBlocks(w.outBuf[:AESBlockSize], w.tail[:])
		if _, err := w.dst.Write(w.outBuf[:AESBlockSize]); err != nil {
			return 0, err
		}
	}

	// Encrypt full blocks in large chunks directly into reusable outBuf.
	for len(p) >= AESBlockSize {
		n := (len(p) / AESBlockSize) * AESBlockSize
		if n > len(w.outBuf) {
			n = len(w.outBuf)
		}
		w.mode.CryptBlocks(w.outBuf[:n], p[:n])
		if _, err := w.dst.Write(w.outBuf[:n]); err != nil {
			return 0, err
		}
		p = p[n:]
	}

	// Save leftover (< 16 bytes) for next Write or Close.
	if len(p) > 0 {
		copy(w.tail[:], p)
		w.tailN = len(p)
	}
	return total, nil
}

// Close writes PKCS#7 padding and encrypts the final AES block. Does not close
// the underlying writer.
func (w *EncryptWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	padVal := byte(AESBlockSize - w.tailN)
	for i := w.tailN; i < AESBlockSize; i++ {
		w.tail[i] = padVal
	}
	var finalBlock [AESBlockSize]byte
	w.mode.CryptBlocks(finalBlock[:], w.tail[:])
	_, err := w.dst.Write(finalBlock[:])
	return err
}

// DecryptReader streams plaintext from an OpenSSL-compatible AES-256-CBC stream.
type DecryptReader struct {
	src      io.Reader
	mode     cipher.BlockMode
	rawBuf   []byte
	plainBuf []byte
	plainOff int
	plainEnd int
	held     [AESBlockSize]byte
	hasHeld  bool
	eof      bool
}

func NewDecryptReader(src io.Reader, password string) (*DecryptReader, error) {
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(src, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, ErrInvalidHeader
		}
		return nil, err
	}
	if string(hdr[:8]) != OpenSSLHeaderMagic {
		return nil, ErrInvalidHeader
	}
	key, iv, err := deriveKeyIV(password, hdr[8:])
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &DecryptReader{
		src:      src,
		mode:     cipher.NewCBCDecrypter(block, iv),
		rawBuf:   make([]byte, streamBufSize),
		plainBuf: make([]byte, streamBufSize+AESBlockSize),
	}, nil
}

func (r *DecryptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.plainOff == r.plainEnd {
		if r.eof {
			return 0, io.EOF
		}
		if err := r.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.plainBuf[r.plainOff:r.plainEnd])
	r.plainOff += n
	return n, nil
}

func (r *DecryptReader) fill() error {
	// Read full AES blocks (up to len(rawBuf)).
	n, err := io.ReadFull(r.src, r.rawBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	atEOF := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)

	if n%AESBlockSize != 0 {
		return ErrInvalidPadding
	}

	r.plainOff = 0
	r.plainEnd = 0

	if n == 0 {
		if !r.hasHeld {
			return ErrInvalidPadding
		}
		// Final held block must contain valid PKCS#7 padding.
		unpadded, perr := pkcs7Unpad(r.held[:])
		if perr != nil {
			return perr
		}
		copy(r.plainBuf, unpadded)
		r.plainEnd = len(unpadded)
		r.hasHeld = false
		r.eof = true
		if r.plainEnd == 0 {
			return io.EOF
		}
		return nil
	}

	// Emit previously held decrypted block first, since we now know it was not final.
	outPos := 0
	if r.hasHeld {
		copy(r.plainBuf[:AESBlockSize], r.held[:])
		outPos = AESBlockSize
		r.hasHeld = false
	}

	r.mode.CryptBlocks(r.plainBuf[outPos:outPos+n], r.rawBuf[:n])
	totalDec := outPos + n

	if atEOF {
		// Last 16 bytes are the final block -> unpad immediately.
		lastBlock := r.plainBuf[totalDec-AESBlockSize : totalDec]
		unpadded, perr := pkcs7Unpad(lastBlock)
		if perr != nil {
			return perr
		}
		r.plainEnd = totalDec - AESBlockSize + len(unpadded)
		r.eof = true
		if r.plainEnd == 0 {
			return io.EOF
		}
		return nil
	}

	// Hold the last 16 decrypted bytes until we know whether more ciphertext follows.
	copy(r.held[:], r.plainBuf[totalDec-AESBlockSize:totalDec])
	r.hasHeld = true
	r.plainEnd = totalDec - AESBlockSize
	return nil
}

func pkcs7Unpad(block []byte) ([]byte, error) {
	if len(block) != AESBlockSize {
		return nil, ErrInvalidPadding
	}
	pad := int(block[AESBlockSize-1])
	if pad < 1 || pad > AESBlockSize {
		return nil, ErrInvalidPadding
	}
	for i := AESBlockSize - pad; i < AESBlockSize; i++ {
		if int(block[i]) != pad {
			return nil, ErrInvalidPadding
		}
	}
	return block[:AESBlockSize-pad], nil
}

// DecryptStream copies decrypted raw bytes (e.g. a tar stream) to dst.
func DecryptStream(ctx context.Context, src io.Reader, dst io.Writer, password string) (int64, error) {
	dr, err := NewDecryptReader(src, password)
	if err != nil {
		return 0, err
	}
	buf := make([]byte, 256*1024)
	var total int64
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, rerr := dr.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

type ExtractStats struct {
	Files int
	Bytes int64
}

// DecryptAndExtractTar decrypts an OpenSSL AES-256-CBC tar stream and safely
// extracts all files under destDir (blocking path traversal / zip-slip).
func DecryptAndExtractTar(
	ctx context.Context,
	src io.Reader,
	password string,
	destDir string,
	onEntry func(name string, size int64),
) (ExtractStats, error) {
	var stats ExtractStats
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return stats, err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return stats, fmt.Errorf("criar destino %s: %w", absDest, err)
	}

	dr, err := NewDecryptReader(src, password)
	if err != nil {
		return stats, err
	}
	tr := tar.NewReader(bufio.NewReaderSize(dr, 256*1024))
	copyBuf := make([]byte, 256*1024)

	for {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return stats, fmt.Errorf("ler tar descriptografado: %w", err)
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}

		target, err := safeJoinExtract(absDest, hdr.Name)
		if err != nil {
			return stats, err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return stats, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return stats, err
			}
			// It gets its name when it is whole: one cut short looks like
			// the file.
			part := target + ".part"
			f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return stats, err
			}
			bw := bufio.NewWriterSize(f, 256*1024)
			n, err := io.CopyBuffer(bw, tr, copyBuf)
			if err != nil {
				err = fmt.Errorf("extrair %s: %w", hdr.Name, err)
			}
			err = cmp.Or(err, bw.Flush())
			err = cmp.Or(err, f.Close())
			if err == nil {
				if !hdr.ModTime.IsZero() {
					_ = os.Chtimes(part, hdr.ModTime, hdr.ModTime)
				}
				err = os.Rename(part, target)
			}
			if err != nil {
				_ = os.Remove(part)
				return stats, err
			}
			stats.Files++
			stats.Bytes += n
			if onEntry != nil {
				onEntry(hdr.Name, n)
			}
		}
	}

	// Drain any remaining bytes from DecryptReader to verify final padding block.
	if _, err := io.Copy(io.Discard, dr); err != nil {
		return stats, err
	}
	return stats, nil
}

func safeJoinExtract(absBase, entryName string) (string, error) {
	cleaned := strings.ReplaceAll(entryName, "\\", "/")
	cleaned = strings.TrimLeft(cleaned, "/")
	parts := strings.Split(cleaned, "/")
	safeParts := make([]string, 0, len(parts)+1)
	safeParts = append(safeParts, absBase)
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("caminho inseguro no arquivo tar: %q", entryName)
		}
		safeParts = append(safeParts, p)
	}
	joined := filepath.Join(safeParts...)
	rel, err := filepath.Rel(absBase, joined)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("caminho escapa o diretório de destino: %q", entryName)
	}
	return joined, nil
}

// VerifyMagic checks if the reader starts with OpenSSL "Salted__".
func VerifyMagic(b []byte) bool {
	return len(b) >= len(OpenSSLHeaderMagic) && bytes.Equal(b[:8], []byte(OpenSSLHeaderMagic))
}
