package cli

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/transfer"
)

func TestUploadResultSaysWhatWasCompared(t *testing.T) {
	said := func(res transfer.StreamResult) string {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stdout
		os.Stdout = w
		printUpload(res)
		os.Stdout = old
		_ = w.Close()
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	res := transfer.StreamResult{RemoteTarget: "g:A/Show.tar.enc", ContainerName: "Show.tar.enc", CipherBytes: 10 << 20, FilesCount: 1, Duration: 2 * time.Second}
	if got := said(res); strings.Contains(got, "MD5") {
		t.Errorf("nothing was compared: %q", got)
	}
	res.SameMD5 = true
	if got := said(res); !strings.HasPrefix(got, "Concluído: g:A/Show.tar.enc (") || !strings.HasSuffix(got, " • MD5 conferido)") {
		t.Errorf("a new one: %q", got)
	}
	res.AddedTo = "g:A/Show.tar.enc"
	if got := said(res); !strings.HasPrefix(got, "Adicionado(s) 1 arquivo(s) a g:A/Show.tar.enc") || !strings.HasSuffix(got, " • MD5 conferido)") {
		t.Errorf("a part: %q", got)
	}
}
