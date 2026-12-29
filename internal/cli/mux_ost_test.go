package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

// "mux" takes the OST along with --ost or include_ost, when somebody is signed
// in to Anitsu, even if the episodes come from elsewhere.
func TestMuxTakesTheOST(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	dir := t.TempDir()
	show := filepath.Join(dir, "Show")
	if err := os.Mkdir(show, 0o755); err != nil {
		t.Fatal(err)
	}
	video, subs := filepath.Join(show, "Show - 01.mkv"), filepath.Join(dir, "Show - 01.por.srt")
	if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-f", "lavfi", "-i", "sine=d=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", video).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.WriteFile(subs, []byte("1\n00:00:00,100 --> 00:00:00,900\none\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloud := anitsutest.Serve(t, map[string][]byte{"OSTs/Animes/S/Show/01.mp3": make([]byte, 2048)})
	entries := []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show"}}
	settings := config.Settings{BaseURL: cloud.URL, DownloadDir: t.TempDir()}
	for _, err := range []error{catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries), config.Save(settings)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	mux := func(args ...string) (said string, saved []string) {
		t.Helper()
		out := t.TempDir()
		said = printed(t, func() {
			root := NewRootCmd(nil)
			root.SetArgs(append([]string{"mux", "download", "--video", "local:" + show, "--subs", "local:" + subs, "-o", out}, args...))
			if err := root.ExecuteContext(t.Context()); err != nil {
				t.Errorf("%q: %v", args, err)
			}
		})
		found, _ := filepath.Glob(filepath.Join(out, "Show", "OST", "*"))
		for _, f := range found {
			saved = append(saved, filepath.Base(f))
		}
		return said, saved
	}

	const about = "OST: 1 file, 2.0 KiB"
	if said, saved := mux("--ost"); !strings.Contains(said, "The OST doesn't go along: it needs a login to Anitsu\n") || len(saved) > 0 {
		t.Errorf("without a login: %q, saved %q", said, saved)
	}
	if err := auth.SaveSession(auth.Session{"access_token": "x", "expires_at": int64(4102444800)}); err != nil {
		t.Fatal(err)
	}
	if said, saved := mux(); strings.Contains(said, "OST:") || len(saved) > 0 {
		t.Errorf("not asked for: %q, saved %q", said, saved)
	}
	if said, saved := mux("--ost", "--dry-run"); !strings.Contains(said, about) || len(saved) > 0 {
		t.Errorf("--dry-run: %q, saved %q", said, saved)
	}
	if said, saved := mux("--ost"); !strings.Contains(said, about) || !slices.Equal(saved, []string{"01.mp3"}) {
		t.Errorf("--ost: %q, saved %q", said, saved)
	}
	settings.IncludeOST = true
	if err := config.Save(settings); err != nil {
		t.Fatal(err)
	}
	if said, saved := mux(); !strings.Contains(said, about) || !slices.Equal(saved, []string{"01.mp3"}) {
		t.Errorf("include_ost: %q, saved %q", said, saved)
	}
	if said, saved := mux("--no-ost"); strings.Contains(said, "OST:") || len(saved) > 0 {
		t.Errorf("--no-ost: %q, saved %q", said, saved)
	}

	// In one format: --ost-format wins over the settings, and is enough.
	cloud.Put("OSTs/Animes/S/Show/01.flac", make([]byte, 4096))
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	settings.IncludeOST, settings.OSTFormat = false, config.OSTMP3
	if err := errors.Join(config.Save(settings), catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args, saved []string
		about       string
	}{
		{nil, nil, ""},
		{[]string{"--ost"}, []string{"01.mp3"}, "OST: 1 file, 2.0 KiB, without 4.0 KiB of the same songs in other versions"},
		{[]string{"--ost-format", "FLAC"}, []string{"01.flac"}, "OST: 1 file, 4.0 KiB, without 2.0 KiB of the same songs in MP3"},
		{[]string{"--ost-format", "all"}, []string{"01.flac", "01.mp3"}, "OST: 2 files, 6.0 KiB\n"},
		{[]string{"--ost-format", "flac", "--no-ost"}, nil, ""},
	} {
		if said, saved := mux(c.args...); !strings.Contains(said+"\n", c.about) || !slices.Equal(saved, c.saved) {
			t.Errorf("%q: %q, saved %q", c.args, said, saved)
		}
	}
}
