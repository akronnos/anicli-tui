package releasestest

import (
	"encoding/binary"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/transfer"
)

// MKV is how a Matroska file with a video begins, with room for other things
// before what it says of its tracks.
func MKV(codecID string, height, room int) []byte {
	el := func(id []byte, body []byte) []byte {
		size := binary.BigEndian.AppendUint32([]byte{}, 0x10000000|uint32(len(body)))
		return slices.Concat(id, size, body)
	}
	video := el([]byte{0xE0}, slices.Concat(el([]byte{0xB0}, []byte{0x07, 0x80}), el([]byte{0xBA}, binary.BigEndian.AppendUint16(nil, uint16(height)))))
	track := slices.Concat(el([]byte{0xD7}, []byte{1}), el([]byte{0x83}, []byte{1}), el([]byte{0x86}, []byte(codecID)), video)
	return slices.Concat(el([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte{0x42, 0x86, 0x81, 0x01}),
		[]byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, // Segment, of any size
		el([]byte{0xEC}, make([]byte, room)), el([]byte{0x16, 0x54, 0xAE, 0x6B}, el([]byte{0xAE}, track)))
}

// Container sends files, by their paths in it, to a folder of this device as a
// container of the backup.
func Container(t testing.TB, name, password string, files map[string][]byte) backup.Container {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	src, remote := t.TempDir(), ":local:"+t.TempDir()
	c := backup.Container{Name: name + ".tar.enc", Read: true}
	var tops []string
	for _, p := range slices.Sorted(maps.Keys(files)) {
		at := filepath.Join(src, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, files[p], 0o644); err != nil {
			t.Fatal(err)
		}
		c.Files = append(c.Files, backup.File{Path: p, Size: int64(len(files[p]))})
		if top, _, _ := strings.Cut(p, "/"); !slices.Contains(tops, filepath.Join(src, top)) {
			tops = append(tops, filepath.Join(src, top))
		}
	}
	plan, err := transfer.BuildLocalPlan(tops)
	if err != nil {
		t.Fatal(err)
	}
	res, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote, ContainerName: name, Password: password, DriveChunkSize: "8M"}, archive.IfExistsAdd)
	if err != nil {
		t.Fatal(err)
	}
	c.Target = res.RemoteTarget
	return c
}
