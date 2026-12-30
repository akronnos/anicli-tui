package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/tosho"
)

// Models keep what they do in the data folder (the queue, what was
// watched): tests keep theirs away from the real one.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-tui-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir) // nothing goes to the user's folders
	os.Setenv("ANICLI_DATA_DIR", filepath.Join(dir, "data"))
	os.Setenv("ANICLI_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Setenv("ANICLI_CACHE_DIR", filepath.Join(dir, "cache"))
	// Keys delete things: never on the user's remotes...
	os.Setenv("RCLONE_CONFIG", filepath.Join(dir, "rclone.conf"))
	if err := os.WriteFile(filepath.Join(dir, "rclone.conf"), nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// ...nor on this device, but for what a test put in its own folder.
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	removeAll = func(p string) error {
		real, err := filepath.EvalSymlinks(filepath.Dir(p)) // no way out through a link either
		if err != nil || filepath.Clean(p) != p || !strings.HasPrefix(real+"/", tmp+"/Test") {
			panic("a test would delete " + p)
		}
		return os.RemoveAll(p)
	}
	clock = func(_ time.Duration, f func(time.Time) tea.Msg) tea.Cmd { return tea.Tick(time.Millisecond, f) }
	seasons.APIURL = "http://127.0.0.1:1" // tests that look seasons up serve them
	albums.APIURL = "http://127.0.0.1:1"
	catalog.WorkerURL = "http://127.0.0.1:1"
	// The same goes for the sites that have releases.
	tosho.FeedURL, releases.ArmURL, releases.AniZipURL, seadex.URL = seasons.APIURL, seasons.APIURL, seasons.APIURL, seasons.APIURL
	nyaa.NoSwarms = true // nobody on the network is asked for what tests make up
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// inEveryLanguage runs f in each language of aniCLI: their texts differ in
// length, so a window with room for those of one may cut those of the other.
func inEveryLanguage(t *testing.T, f func(t *testing.T)) {
	t.Cleanup(func() { i18n.Use("") }) // once the variable is as it was
	for _, lang := range i18n.Langs {
		t.Run(lang, func(t *testing.T) {
			t.Setenv(i18n.EnvVar, lang) // it wins, should a test save the settings
			i18n.Use("")
			f(t)
		})
	}
}

// inEnglish reports whether the screens are in the language that tests expect.
func inEnglish() bool { return i18n.Lang() == i18n.English }
