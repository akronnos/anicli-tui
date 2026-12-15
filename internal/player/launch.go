package player

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
)

// HandoffGrace: a blocking player that exits sooner than this most likely
// forwarded the URL to an instance that was already running (VLC single
// instance, Celluloid), so callers should keep serving instead of stopping.
const HandoffGrace = 5 * time.Second

// Launcher describes how to open a URL in an external video player.
type Launcher struct {
	Name string   // "mpv", "vlc", "android", ...; "none" never launches
	Path string   // executable
	Args []string // {url}, {mime} and {title} are replaced; without {url} the URL is appended
	// Detach: the command hands the URL to another app/process and returns
	// at once (Android intents, macOS open, IINA), so its exit says nothing
	// about playback having ended.
	Detach bool
	// Playlists: several items open as one M3U queue, so the next episodes
	// follow automatically (players without M3U support are detected by
	// Session.WatchPlaylist and get the episode alone).
	Playlists bool
	// ItemType: announce a playlist with the start item's type instead of
	// audio/x-mpegurl. Android routes intents by type, so the playlist
	// reaches the same video players (or default player) as one episode
	// rather than music apps; players parse the HTTP response's own type.
	ItemType bool
}

// Enabled reports whether the launcher opens anything.
func (l Launcher) Enabled() bool { return l.Path != "" && l.Name != "none" }

// Label is a short human name for UIs.
func (l Launcher) Label() string {
	if !l.Enabled() {
		return "nenhum"
	}
	if l.Name == "android" {
		return "app Android"
	}
	return l.Name
}

var lookPath = exec.LookPath

// IsTermux reports whether aniCLI runs inside Termux on Android.
func IsTermux() bool {
	return os.Getenv("TERMUX_VERSION") != "" || strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

// ResolveLauncher turns the player_cmd setting into a Launcher: "" or "auto"
// detects an installed player (Android "open with" on Termux), "none"
// disables launching (URLs only), "android" forces an Android VIEW intent and
// anything else is a command line such as "mpv --fs" or "vlc {url}".
func ResolveLauncher(spec string) (Launcher, error) {
	s := strings.TrimSpace(spec)
	switch strings.ToLower(s) {
	case "", "auto":
		return detectLauncher(runtime.GOOS, IsTermux()), nil
	case "none", "off", "url", "nenhum", "-":
		return Launcher{Name: "none"}, nil
	case "android", "intent":
		if l, ok := androidLauncher(); ok {
			return l, nil
		}
		return Launcher{}, errors.New("comando `am` não encontrado (requer Termux/Android)")
	}
	fields, err := splitCommand(s)
	if err != nil {
		return Launcher{}, err
	}
	if len(fields) == 0 {
		return Launcher{Name: "none"}, nil
	}
	bin, err := lookPath(fields[0])
	if err != nil {
		return Launcher{}, fmt.Errorf("player %q não encontrado no PATH", fields[0])
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(fields[0])), ".exe")
	return Launcher{Name: name, Path: bin, Args: fields[1:], Detach: detachingCommands[name], Playlists: true}, nil
}

var detachingCommands = map[string]bool{
	"am": true, "open": true, "xdg-open": true, "termux-open": true, "termux-open-url": true,
	"iina": true, "iina-cli": true, "gio": true,
}

type launchCandidate struct {
	name   string
	bin    string
	detach bool
}

func detectLauncher(goos string, termux bool) Launcher {
	if termux || goos == "android" {
		// Termux has no desktop: hand the URL to an Android player app
		// (VLC, MX Player, mpv-android, Just Player...).
		if l, ok := androidLauncher(); ok {
			return l
		}
	}
	var cands []launchCandidate
	switch goos {
	case "darwin":
		cands = []launchCandidate{
			{"mpv", "mpv", false},
			{"iina", "iina", true},
			{"vlc", "vlc", false},
			{"iina", "/Applications/IINA.app/Contents/MacOS/iina-cli", true},
			{"vlc", "/Applications/VLC.app/Contents/MacOS/VLC", false},
		}
	case "windows":
		cands = []launchCandidate{{"mpv", "mpv", false}, {"vlc", "vlc", false}}
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
			if pf := os.Getenv(env); pf != "" {
				cands = append(cands, launchCandidate{"vlc", filepath.Join(pf, "VideoLAN", "VLC", "vlc.exe"), false})
			}
		}
		cands = append(cands, launchCandidate{"mpc-hc", "mpc-hc64", false}, launchCandidate{"potplayer", "PotPlayerMini64", false})
	default:
		cands = []launchCandidate{
			{"mpv", "mpv", false},
			{"vlc", "vlc", false},
			{"celluloid", "celluloid", false},
			{"haruna", "haruna", false},
			{"smplayer", "smplayer", false},
			{"mplayer", "mplayer", false},
			{"totem", "totem", false},
		}
	}
	for _, c := range cands {
		if p, err := lookPath(c.bin); err == nil {
			return Launcher{Name: c.name, Path: p, Detach: c.detach, Playlists: true}
		}
	}
	return Launcher{Name: "none"}
}

// androidLauncher mirrors termux-open-url but adds the media type, so Android
// offers video players instead of the browser.
func androidLauncher() (Launcher, bool) {
	am, err := lookPath("am")
	if err != nil {
		return Launcher{}, false
	}
	user := os.Getenv("TERMUX__USER_ID")
	if user == "" || strings.Trim(user, "0123456789") != "" {
		user = "0"
	}
	return Launcher{
		Name:      "android",
		Path:      am,
		Args:      []string{"start", "--user", user, "-a", "android.intent.action.VIEW", "-d", "{url}", "-t", "{mime}"},
		Detach:    true,
		Playlists: true,
		ItemType:  true,
	}, true
}

// ExpandArgs returns the arguments for opening u.
func (l Launcher) ExpandArgs(u, mime, title string) []string {
	r := strings.NewReplacer("{url}", u, "{mime}", mime, "{title}", title)
	out := make([]string, 0, len(l.Args)+1)
	hasURL := false
	for _, a := range l.Args {
		if strings.Contains(a, "{url}") {
			hasURL = true
		}
		out = append(out, r.Replace(a))
	}
	if !hasURL {
		out = append(out, u)
	}
	return out
}

// Process is a launched player.
type Process struct {
	cmd     *exec.Cmd
	detach  bool
	started time.Time
	done    chan struct{}

	mu    sync.Mutex
	ended time.Time
	err   error
}

// Launch starts the player for u. With attach the player shares this
// terminal (CLI: mpv keys and status line work); otherwise its stdio goes to
// the null device so a TUI stays intact.
func (l Launcher) Launch(u, mime, title string, attach bool) (*Process, error) {
	if !l.Enabled() {
		return nil, errors.New("nenhum player configurado (player_cmd)")
	}
	cmd := exec.Command(l.Path, l.ExpandArgs(u, mime, title)...)
	if attach && !l.Detach {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("abrir %s: %w", l.Label(), err)
	}
	p := &Process{cmd: cmd, detach: l.Detach, started: time.Now(), done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.err, p.ended = err, time.Now()
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

// Done is closed when the launched command exits.
func (p *Process) Done() <-chan struct{} { return p.done }

// Err is the exit error once Done is closed.
func (p *Process) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// Ran is how long the command ran (so far, if still running).
func (p *Process) Ran() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended.IsZero() {
		return time.Since(p.started)
	}
	return p.ended.Sub(p.started)
}

// HandedOff reports whether the exited command only passed the URL on (a
// detaching launcher, or a player that quit within HandoffGrace): playback
// may still be going on in another process, so keep serving.
func (p *Process) HandedOff() bool {
	return p.detach || p.Ran() < HandoffGrace
}

// Kill stops a still running player (e.g. when the session is stopped).
func (p *Process) Kill() {
	select {
	case <-p.done:
		return
	default:
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

// splitCommand splits a command line on whitespace honoring single and
// double quotes (no backslash escapes, so Windows paths survive).
func splitCommand(s string) ([]string, error) {
	var (
		out   []string
		cur   strings.Builder
		quote rune
		has   bool
	)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, has = r, true
		case unicode.IsSpace(r):
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if quote != 0 {
		return nil, errors.New("aspas não fechadas no comando do player")
	}
	if has {
		out = append(out, cur.String())
	}
	return out, nil
}
