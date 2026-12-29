package queue

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Whatever is brought or sent, its OST comes in the format that was asked for.
func TestRunOSTInOneFormat(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf"))
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	cloud := anitsutest.Serve(t, map[string][]byte{
		"Animes/Letra S/Show/01.mkv":             []byte("episode"),
		"OSTs/Animes/S/Show/Album/01.flac":       []byte("song"),
		"OSTs/Animes/S/Show/Album/MP3/01.mp3":    []byte("so"),
		"OSTs/Animes/S/Show/Album/MP3/Extra.mp3": []byte("ex"),
	})
	env := Env{
		Client:   cloud.Client,
		Settings: config.Settings{RcloneBin: "rclone", BaseURL: cloud.URL},
		Password: "x",
		Catalog:  []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show"}},
	}
	disk := filepath.Join(t.TempDir(), "Show")
	if err := errors.Join(os.Mkdir(disk, 0o755), os.WriteFile(filepath.Join(disk, "01.mkv"), []byte("episode"), 0o644)); err != nil {
		t.Fatal(err)
	}
	backup := ":local:" + t.TempDir()
	if err := Run(t.Context(), Job{Kind: Stream, Targets: []string{paths.FormatLocalTarget(disk)}, RemoteDir: backup}, env, transfer.NewTracker("t", nil)); err != nil {
		t.Fatal(err)
	}
	container := backup + "/Show.tar.enc"
	if _, err := os.Stat(strings.TrimPrefix(container, ":local:")); err != nil {
		container = backup + "/Letra S/Show.tar.enc"
	}

	const cloudShow = "Animes/Letra S/Show"
	for name, j := range map[string]Job{
		"download":                {Kind: Download, Targets: []string{cloudShow}},
		"download from the disk":  {Kind: Download, Targets: []string{paths.FormatLocalTarget(disk)}},
		"download from a remote":  {Kind: Download, Targets: []string{paths.FormatRemotePartialTarget(container, "")}},
		"restore":                 {Kind: Restore, Targets: []string{container}},
		"only the OST":            {Kind: Extras, Targets: []string{cloudShow}},
		"stream":                  {Kind: Stream, Targets: []string{cloudShow}},
		"stream from the disk":    {Kind: Stream, Targets: []string{paths.FormatLocalTarget(disk)}},
		"stream from a container": {Kind: Stream, Targets: []string{paths.FormatRemotePartialTarget(container, "")}},
	} {
		t.Run(name, func(t *testing.T) {
			for format, want := range map[string][]string{
				"":             {"01.flac", "01.mp3", "Extra.mp3"},
				config.OSTFLAC: {"01.flac", "Extra.mp3"},
				config.OSTMP3:  {"01.mp3", "Extra.mp3"},
			} {
				j.OST, j.OSTFormat, j.DestDir = true, format, t.TempDir()
				if j.Kind == Stream {
					j.DestDir, j.RemoteDir = "", ":local:"+t.TempDir()
				}
				if err := Run(t.Context(), j, env, transfer.NewTracker("t", nil)); err != nil {
					t.Fatal(err)
				}
				var got []string
				note := func(p string) {
					if strings.Contains(p, "/OST/") {
						got = append(got, filepath.Base(p))
					}
				}
				if j.Kind == Stream {
					sent, _ := filepath.Glob(filepath.Join(strings.TrimPrefix(j.RemoteDir, ":local:"), "*.tar.enc"))
					more, _ := filepath.Glob(filepath.Join(strings.TrimPrefix(j.RemoteDir, ":local:"), "*", "*.tar.enc"))
					for _, c := range append(sent, more...) {
						idx, err := archive.Peek(t.Context(), ":local:"+c, archive.PeekOptions{Password: "x"})
						if err != nil {
							t.Fatal(err)
						}
						for _, f := range idx.Entries {
							if !f.IsDir {
								note("/" + f.Path)
							}
						}
					}
				} else if err := filepath.WalkDir(j.DestDir, func(p string, d os.DirEntry, err error) error {
					if err == nil && !d.IsDir() {
						note(filepath.ToSlash(p))
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if slices.Sort(got); !slices.Equal(got, want) {
					t.Errorf("as %q it has %q, want %q", format, got, want)
				}
			}
		})
	}
}
