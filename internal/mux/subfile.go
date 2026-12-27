package mux

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/player"
)

// maxSubtitleBytes bounds a bare subtitle file. Text ones stay under a few
// MiB; .sup ones hold pictures.
const maxSubtitleBytes = 256 << 20

// stageSubtitle copies a bare subtitle file into dir. Text that is not UTF-8
// becomes UTF-8: Matroska stores nothing else, and ffmpeg would copy the
// bytes as they are, breaking every accent. Such files are Windows-1252 in
// practice, the encoding Windows editors gave Western text (UTF-16 files
// carry a mark that ffmpeg understands).
func stageSubtitle(ctx context.Context, it player.Item, dir string, n int) (string, error) {
	rc, err := openItem(ctx, it)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxSubtitleBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxSubtitleBytes {
		return "", i18n.Errorf("%s is too large for a subtitle", it.Name)
	}
	if it.Size > 0 && int64(len(data)) != it.Size {
		return "", i18n.Errorf("%s came incomplete (%d of %d bytes)", it.Name, len(data), it.Size)
	}
	ext := strings.ToLower(filepath.Ext(it.Name))
	utf16 := bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff})
	if ext != ".sup" && !utf16 && !utf8.Valid(data) {
		if data, err = charmap.Windows1252.NewDecoder().Bytes(data); err != nil {
			return "", i18n.Errorf("convert %s to UTF-8: %w", it.Name, err)
		}
	}
	p := filepath.Join(dir, fmt.Sprintf("sub-%d%s", n, ext))
	return p, os.WriteFile(p, data, 0o600)
}

func openItem(ctx context.Context, it player.Item) (io.ReadCloser, error) {
	if it.OpenSeeker != nil {
		return it.OpenSeeker(ctx)
	}
	return it.OpenAt(ctx, 0)
}
