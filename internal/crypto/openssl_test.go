package crypto

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOpenSSLEncryptDecryptRoundtripAndExactSize(t *testing.T) {
	const pass = "s3nha-sup3r-s3creta!"
	sizes := []int{0, 1, 15, 16, 17, 511, 512, 513, 65536, 300001}

	for _, sz := range sizes {
		plain := make([]byte, sz)
		for i := range plain {
			plain[i] = byte((i*31 + 7) % 251)
		}

		var encBuf bytes.Buffer
		ew, err := NewEncryptWriter(&encBuf, pass)
		if err != nil {
			t.Fatalf("sz=%d NewEncryptWriter: %v", sz, err)
		}
		// Write in weird chunk sizes to exercise partial-tail handling.
		for off := 0; off < len(plain); {
			step := 13
			if off%2 == 1 {
				step = 4099
			}
			end := off + step
			if end > len(plain) {
				end = len(plain)
			}
			if _, err := ew.Write(plain[off:end]); err != nil {
				t.Fatalf("sz=%d Write: %v", sz, err)
			}
			off = end
		}
		if err := ew.Close(); err != nil {
			t.Fatalf("sz=%d Close: %v", sz, err)
		}

		if int64(encBuf.Len()) != EncryptedSize(int64(sz)) {
			t.Fatalf("sz=%d ciphertext len=%d, EncryptedSize=%d", sz, encBuf.Len(), EncryptedSize(int64(sz)))
		}
		if !VerifyMagic(encBuf.Bytes()) {
			t.Fatalf("sz=%d missing Salted__ header", sz)
		}

		dr, err := NewDecryptReader(bytes.NewReader(encBuf.Bytes()), pass)
		if err != nil {
			t.Fatalf("sz=%d NewDecryptReader: %v", sz, err)
		}
		got, err := io.ReadAll(dr)
		if err != nil {
			t.Fatalf("sz=%d ReadAll: %v", sz, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("sz=%d roundtrip mismatch (got %d bytes)", sz, len(got))
		}
	}

	// Wrong password must fail padding check. The salt is fixed: with a
	// random one, the garbage the wrong key decrypts to ends in valid PKCS#7
	// padding about once in 256 runs, and this test failed at random.
	var encBuf bytes.Buffer
	ew, err := NewEncryptWriterWithSalt(&encBuf, pass, []byte("anicli01"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ew.Write([]byte("conteudo confidencial de teste para anicli"))
	_ = ew.Close()
	dr, err := NewDecryptReader(bytes.NewReader(encBuf.Bytes()), "senha-errada")
	if err == nil {
		_, err = io.ReadAll(dr)
	}
	if !errors.Is(err, ErrInvalidPadding) {
		t.Fatalf("expected ErrInvalidPadding with wrong password, got: %v", err)
	}
}

func TestOpenSSLCLIInteropBothDirections(t *testing.T) {
	opensslBin, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl binary not available")
	}

	const pass = "aniCLI-interop-2026!"
	plain := make([]byte, 350*1024+13)
	for i := range plain {
		plain[i] = byte((i*17 + 3) % 253)
	}

	// Direction 1: Go EncryptWriter -> OpenSSL CLI decrypt
	var goCipher bytes.Buffer
	ew, err := NewEncryptWriter(&goCipher, pass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ew.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}

	cmdDec := exec.Command(opensslBin, "enc", "-d", "-aes-256-cbc", "-pbkdf2", "-pass", "pass:"+pass)
	cmdDec.Stdin = bytes.NewReader(goCipher.Bytes())
	var openSSLPlain bytes.Buffer
	var decErr bytes.Buffer
	cmdDec.Stdout = &openSSLPlain
	cmdDec.Stderr = &decErr
	if err := cmdDec.Run(); err != nil {
		t.Fatalf("openssl decrypt failed: %v (%s)", err, decErr.String())
	}
	if !bytes.Equal(openSSLPlain.Bytes(), plain) {
		t.Fatalf("Go->OpenSSL mismatch: got %d bytes, want %d", openSSLPlain.Len(), len(plain))
	}

	// Direction 2: OpenSSL CLI encrypt -> Go DecryptReader
	cmdEnc := exec.Command(opensslBin, "enc", "-aes-256-cbc", "-pbkdf2", "-salt", "-pass", "pass:"+pass)
	cmdEnc.Stdin = bytes.NewReader(plain)
	var openSSLCipher bytes.Buffer
	var encErr bytes.Buffer
	cmdEnc.Stdout = &openSSLCipher
	cmdEnc.Stderr = &encErr
	if err := cmdEnc.Run(); err != nil {
		t.Fatalf("openssl encrypt failed: %v (%s)", err, encErr.String())
	}

	dr, err := NewDecryptReader(bytes.NewReader(openSSLCipher.Bytes()), pass)
	if err != nil {
		t.Fatal(err)
	}
	goPlain, err := io.ReadAll(dr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(goPlain, plain) {
		t.Fatalf("OpenSSL->Go mismatch: got %d bytes, want %d", len(goPlain), len(plain))
	}
}

func TestDecryptAndExtractTarAndZipSlipProtection(t *testing.T) {
	const pass = "extract-pass"
	var cipherBuf bytes.Buffer
	ew, err := NewEncryptWriter(&cipherBuf, pass)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	data := []byte("episodio 01 dados")
	if err := tw.WriteHeader(&tar.Header{Name: "Re-Zero/S1/ep01.mkv", Mode: 0o644, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = ew.Close()

	outDir := t.TempDir()
	stats, err := DecryptAndExtractTar(context.Background(), bytes.NewReader(cipherBuf.Bytes()), pass, outDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Files != 1 || stats.Bytes != int64(len(data)) {
		t.Fatalf("unexpected extract stats: %+v", stats)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "Re-Zero", "S1", "ep01.mkv"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("extracted file mismatch: (%q, %v)", string(got), err)
	}

	// Zip-slip traversal must be blocked
	var evilBuf bytes.Buffer
	ew2, _ := NewEncryptWriter(&evilBuf, pass)
	tw2 := tar.NewWriter(ew2)
	_ = tw2.WriteHeader(&tar.Header{Name: "../../evil.txt", Mode: 0o644, Size: 4})
	_, _ = tw2.Write([]byte("evil"))
	_ = tw2.Close()
	_ = ew2.Close()

	if _, err := DecryptAndExtractTar(context.Background(), bytes.NewReader(evilBuf.Bytes()), pass, t.TempDir(), nil); err == nil {
		t.Fatal("expected zip-slip error, got nil")
	}
}
