package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"golang.org/x/term"

	"anicli-tui/internal/i18n"
)

const (
	AppName                = "anicli-tui"
	EnvPasswordVar         = "ANICLI_PASSWORD"
	EnvMALClientID         = "ANICLI_MAL_CLIENT_ID"
	EnvMALClientSecret     = "ANICLI_MAL_CLIENT_SECRET"
	DefaultBaseURL         = "https://nuvem.twicestans.moe"
	DefaultWorldsubBase    = "https://cloud.worldsub.workers.dev"
	DefaultWorldfansubBase = "https://worldfansub.xyz"
	DefaultMALRedirect     = "http://localhost:3001/mal/callback"
	DefaultNyaaURL         = "https://nyaa.si"
)

// Settings stores all user preferences, including optional default encryption
// password, default rclone remote path, and MAL API v2 OAuth client settings.
// Saved with 0600 permissions.
type Settings struct {
	DownloadDir   string   `json:"download_dir"`
	DefaultRemote string   `json:"default_remote"`
	ExtraRemotes  []string `json:"extra_remotes,omitempty"` // the backup is on these too, see Remotes
	SyncRemote    string   `json:"sync_remote,omitempty"`
	// SecondCopy is where containers of the backup may be copied to besides: a
	// folder of another remote, or of this device, such as one of an external
	// disk (SetSecondCopy). Each device has its own: it is never synced.
	SecondCopy          string   `json:"second_copy,omitempty"`
	DefaultPassword     string   `json:"default_password,omitempty"`
	IncludeCovers       bool     `json:"include_covers"`
	ShowCovers          bool     `json:"show_covers"`                 // TUI cover art (details panel, preview, V); absent = on
	CoverHalfBlocks     bool     `json:"cover_half_blocks,omitempty"` // draw covers with half blocks only (fonts without the other block elements)
	CoverGraphics       string   `json:"cover_graphics,omitempty"`    // real-image covers: "" (auto-detect), off, sixel, iterm2, kitty
	IncludeOST          bool     `json:"include_ost"`
	OSTFormat           string   `json:"ost_format,omitempty"` // OSTFLAC or OSTMP3: of albums that have both. "" = both
	TempDir             string   `json:"temp_dir,omitempty"`
	TempRemote          string   `json:"temp_remote,omitempty"`
	FFmpegBin           string   `json:"ffmpeg_bin,omitempty"`
	FFmpegReencode      bool     `json:"ffmpeg_reencode"`
	FFmpegHTTPInput     bool     `json:"ffmpeg_http_input"`
	FFmpegSkipSameCodec bool     `json:"ffmpeg_skip_same_codec"`
	FFmpegSkipCodecs    []string `json:"ffmpeg_skip_codecs,omitempty"`
	FFmpegCodec         string   `json:"ffmpeg_codec,omitempty"`
	FFmpegCRF           int      `json:"ffmpeg_crf"`
	FFmpegPreset        string   `json:"ffmpeg_preset,omitempty"`
	FFmpegThreads       int      `json:"ffmpeg_threads"`
	FFmpegAudio         string   `json:"ffmpeg_audio,omitempty"`
	FFmpegExtraArgs     string   `json:"ffmpeg_extra_args,omitempty"`
	Threads             int      `json:"threads"`
	Concurrency         int      `json:"concurrency"`
	ChunkSizeMB         int      `json:"chunk_size_mb"`
	RAMBufferMB         int      `json:"ram_buffer_mb"`
	DriveChunkSize      string   `json:"drive_chunk_size"`
	RcloneFlags         []string `json:"rclone_flags,omitempty"`
	RcloneBin           string   `json:"rclone_bin"`
	BaseURL             string   `json:"base_url"`
	NyaaBaseURL         string   `json:"nyaa_base_url,omitempty"`
	NyaaCategory        string   `json:"nyaa_category,omitempty"`
	NyaaFilter          string   `json:"nyaa_filter,omitempty"`
	TorrentSeedRatio    float64  `json:"torrent_seed_ratio,omitempty"`
	MALClientID         string   `json:"mal_client_id,omitempty"`
	MALClientSecret     string   `json:"mal_client_secret,omitempty"`
	MALRedirectURI      string   `json:"mal_redirect_uri,omitempty"`

	// What Google knows aniCLI as when it makes a remote (gdrive.Client).
	GoogleClientID     string `json:"google_client_id,omitempty"`
	GoogleClientSecret string `json:"google_client_secret,omitempty"`
	// PlayerCmd selects the external video player for `anicli play` / the
	// TUI P key: "" or "auto" (detect; Android "open with" on Termux),
	// "none" (only print/copy URLs), "android" or a command line such as
	// "mpv --fs" ({url}, {mime} and {title} are substituted).
	PlayerCmd string `json:"player_cmd,omitempty"`
	// PlayerBind: "" (this device only) or "lan" (TVs/phones on the network).
	PlayerBind string `json:"player_bind,omitempty"`
	// PlayerPort fixes the playback server port (0 = random free port).
	PlayerPort int `json:"player_port,omitempty"`
	// PlayerShareIP is the address put in the URLs for other devices when
	// PlayerBind is "lan" ("" = the default-route address); PlayerShareIface
	// is the interface it was on, used when that interface's address changed
	// (DHCP). Both describe this device's network, so they are never synced.
	PlayerShareIP    string `json:"player_share_ip,omitempty"`
	PlayerShareIface string `json:"player_share_iface,omitempty"`
	// PlayerFirst has transfers slow down while a player waits for data
	// (package traffic); absent = on.
	PlayerFirst bool `json:"player_first"`
	// SongCovers puts the cover of their album inside the songs that players
	// get, if they have none (player.Streams.CoverSongs); absent = on. Never
	// synced.
	SongCovers bool `json:"song_covers"`
	// Language is that of what aniCLI says, "" for English (package i18n).
	// Each device has its own: it is never synced.
	Language string `json:"language,omitempty"`
	// Sound is made when a transfer ends (package notify); absent = on.
	// Each device has its own: it is never synced.
	Sound bool `json:"sound"`
	// AutoSync has the app sync done without asking, once it was done by
	// hand on this device (appsync.Automatic); absent = on. Never synced.
	AutoSync bool `json:"auto_sync"`
	// ReleaseChecks has aniCLI look by itself, while it is open, for the
	// releases that are waited for (package releases); absent = on. Never
	// synced.
	ReleaseChecks bool `json:"release_checks"`
	// LibraryEnabled turns the library for phones and TVs (package library)
	// on with the TUI. LibraryPort is its port (0 = the usual one) and
	// LibraryPassword what apps sign in with, made when it is first turned
	// on. They belong to this device's network, so they are never synced.
	LibraryEnabled  bool   `json:"library_enabled,omitempty"`
	LibraryPort     int    `json:"library_port,omitempty"`
	LibraryPassword string `json:"library_password,omitempty"`
	// MuxPresets are the saved ways of choosing tracks for a merge, and
	// MuxPreset the one the TUI's mux window starts with ("" = none).
	MuxPresets []MuxPreset `json:"mux_presets,omitempty"`
	MuxPreset  string      `json:"mux_preset,omitempty"`
	MuxUpload  bool        `json:"mux_upload,omitempty"` // that window's last output: upload instead of saving
	// MuxTag takes the place of the release's group in the names of merged
	// files ("" = no tag).
	MuxTag string `json:"mux_tag,omitempty"`
}

// The formats of an OST that can be chosen, for the albums that the cloud has in
// both.
const (
	OSTFLAC = "flac"
	OSTMP3  = "mp3"
)

// OSTFormats are what ost_format can be, and in what order the TUI shows it.
var OSTFormats = []string{"all", OSTFLAC, OSTMP3}

// ParseOSTFormat gives one of the formats, or "" for all.
func ParseOSTFormat(s string) (format string, ok bool) {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case OSTFLAC, OSTMP3:
		return s, true
	case "", "all", "both":
		return "", true
	}
	return "", false
}

func DefaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", "downloads")
	}
	return filepath.Join(home, "Downloads", "Anitsu")
}

func DefaultSettings() Settings {
	return Settings{
		DownloadDir:         DefaultDownloadDir(),
		DefaultRemote:       "",
		IncludeCovers:       true,
		ShowCovers:          true,
		PlayerFirst:         true,
		SongCovers:          true,
		Sound:               true,
		AutoSync:            true,
		ReleaseChecks:       true,
		IncludeOST:          false,
		FFmpegBin:           "ffmpeg",
		FFmpegReencode:      false,
		FFmpegHTTPInput:     true,
		FFmpegSkipSameCodec: true,
		FFmpegCodec:         "libx265",
		FFmpegCRF:           24,
		FFmpegPreset:        "medium",
		FFmpegThreads:       0,
		FFmpegAudio:         "copy",
		Threads:             6,
		Concurrency:         3,
		ChunkSizeMB:         8,
		RAMBufferMB:         64,
		DriveChunkSize:      "64M",
		RcloneFlags:         nil,
		RcloneBin:           "rclone",
		BaseURL:             DefaultBaseURL,
		NyaaBaseURL:         DefaultNyaaURL,
		NyaaCategory:        "1_0",
		NyaaFilter:          "0",
		MALRedirectURI:      DefaultMALRedirect,
	}
}

func (s Settings) Clamped() Settings {
	def := DefaultSettings()
	if strings.TrimSpace(s.DownloadDir) == "" {
		s.DownloadDir = def.DownloadDir
	}
	s.TempDir = strings.TrimSpace(s.TempDir)
	s.TempRemote = strings.TrimSpace(s.TempRemote)
	if mode, ok := NormalizeCoverGraphics(s.CoverGraphics); !ok || mode == "auto" {
		s.CoverGraphics = "" // auto-detect (and unknown values)
	} else {
		s.CoverGraphics = mode
	}
	s.OSTFormat, _ = ParseOSTFormat(s.OSTFormat)
	s.FFmpegSkipCodecs = ParseSkipCodecs(s.FFmpegSkipCodecs...)
	s.DefaultRemote = strings.TrimSpace(s.DefaultRemote)
	s.ExtraRemotes = cleanRemotes(s.DefaultRemote, s.ExtraRemotes)
	if s.DefaultRemote == "" && len(s.ExtraRemotes) > 0 {
		s.DefaultRemote, s.ExtraRemotes = s.ExtraRemotes[0], s.ExtraRemotes[1:]
	}
	s.SyncRemote = strings.TrimSpace(s.SyncRemote)
	s.SecondCopy = strings.TrimSpace(s.SecondCopy)
	s.FFmpegBin = strings.TrimSpace(s.FFmpegBin)
	if s.FFmpegBin == "" {
		s.FFmpegBin = def.FFmpegBin
	}
	codecUnset := strings.TrimSpace(s.FFmpegCodec) == ""
	s.FFmpegCodec = strings.TrimSpace(s.FFmpegCodec)
	if s.FFmpegCodec == "" {
		s.FFmpegCodec = def.FFmpegCodec
	}
	if codecUnset && s.FFmpegCRF == 0 {
		s.FFmpegCRF = def.FFmpegCRF
	} else if s.FFmpegCRF < 0 {
		s.FFmpegCRF = 0
	} else if s.FFmpegCRF > 51 {
		s.FFmpegCRF = 51
	}
	s.FFmpegPreset = strings.TrimSpace(s.FFmpegPreset)
	if s.FFmpegPreset == "" {
		s.FFmpegPreset = def.FFmpegPreset
	}
	if s.FFmpegThreads < 0 {
		s.FFmpegThreads = 0
	} else if s.FFmpegThreads > 64 {
		s.FFmpegThreads = 64
	}
	s.FFmpegAudio = strings.TrimSpace(s.FFmpegAudio)
	if s.FFmpegAudio == "" {
		s.FFmpegAudio = def.FFmpegAudio
	}
	s.FFmpegExtraArgs = strings.TrimSpace(s.FFmpegExtraArgs)
	if s.Threads < 1 {
		s.Threads = 1
	} else if s.Threads > 16 {
		s.Threads = 16
	}
	if s.Concurrency < 1 {
		s.Concurrency = 1
	} else if s.Concurrency > 12 {
		s.Concurrency = 12
	}
	if s.ChunkSizeMB < 1 {
		s.ChunkSizeMB = 1
	} else if s.ChunkSizeMB > 32 {
		s.ChunkSizeMB = 32
	}
	if s.RAMBufferMB < 8 {
		s.RAMBufferMB = 8
	} else if s.RAMBufferMB > 1024 {
		s.RAMBufferMB = 1024
	}
	if strings.TrimSpace(s.DriveChunkSize) == "" {
		s.DriveChunkSize = def.DriveChunkSize
	}
	if strings.TrimSpace(s.RcloneBin) == "" {
		s.RcloneBin = def.RcloneBin
	}
	if strings.TrimSpace(s.BaseURL) == "" {
		s.BaseURL = def.BaseURL
	}
	s.BaseURL = strings.TrimRight(s.BaseURL, "/")
	s.NyaaBaseURL = strings.TrimRight(strings.TrimSpace(s.NyaaBaseURL), "/")
	if s.NyaaBaseURL == "" {
		s.NyaaBaseURL = def.NyaaBaseURL
	}
	s.NyaaCategory = strings.TrimSpace(s.NyaaCategory)
	if s.NyaaCategory == "" {
		s.NyaaCategory = def.NyaaCategory
	}
	s.NyaaFilter = strings.TrimSpace(s.NyaaFilter)
	switch s.NyaaFilter {
	case "0", "1", "2":
	default:
		s.NyaaFilter = def.NyaaFilter
	}
	if s.TorrentSeedRatio < -1 {
		s.TorrentSeedRatio = -1
	} else if s.TorrentSeedRatio > 100 {
		s.TorrentSeedRatio = 100
	}
	s.MALClientID = strings.TrimSpace(s.MALClientID)
	s.MALClientSecret = strings.TrimSpace(s.MALClientSecret)
	s.MALRedirectURI = strings.TrimSpace(s.MALRedirectURI)
	if s.MALRedirectURI == "" {
		s.MALRedirectURI = DefaultMALRedirect
	}
	s.PlayerCmd = strings.TrimSpace(s.PlayerCmd)
	if strings.EqualFold(s.PlayerCmd, "auto") {
		s.PlayerCmd = ""
	}
	s.PlayerBind = strings.TrimSpace(s.PlayerBind)
	switch strings.ToLower(s.PlayerBind) {
	case "local", "localhost", "loopback", "127.0.0.1":
		s.PlayerBind = ""
	case "lan", "0.0.0.0", "all", "*":
		s.PlayerBind = "lan"
	}
	if s.PlayerPort < 0 || s.PlayerPort > 65535 {
		s.PlayerPort = 0
	}
	if s.LibraryPort < 0 || s.LibraryPort > 65535 {
		s.LibraryPort = 0
	}
	s.LibraryPassword = strings.TrimSpace(s.LibraryPassword)
	s.MuxPresets = cleanMuxPresets(s.MuxPresets)
	s.MuxPreset = strings.TrimSpace(s.MuxPreset)
	s.MuxTag = strings.TrimSpace(strings.Trim(strings.TrimSpace(s.MuxTag), "[]"))
	s.PlayerShareIP = strings.Trim(strings.TrimSpace(s.PlayerShareIP), "[]")
	s.PlayerShareIface = strings.TrimSpace(s.PlayerShareIface)
	switch ip := net.ParseIP(s.PlayerShareIP); {
	case strings.EqualFold(s.PlayerShareIP, "auto"):
		s.PlayerShareIP, s.PlayerShareIface = "", ""
	case ip != nil:
		s.PlayerShareIP = ip.String()
	case s.PlayerShareIP != "": // an interface name typed into the IP field
		if s.PlayerShareIface == "" {
			s.PlayerShareIface = s.PlayerShareIP
		}
		s.PlayerShareIP = ""
	}
	return s
}

func (s Settings) EffectiveMALClientID() string {
	if env := strings.TrimSpace(os.Getenv(EnvMALClientID)); env != "" {
		return env
	}
	return strings.TrimSpace(s.MALClientID)
}

func (s Settings) EffectiveMALClientSecret() string {
	if env := strings.TrimSpace(os.Getenv(EnvMALClientSecret)); env != "" {
		return env
	}
	return strings.TrimSpace(s.MALClientSecret)
}

func ConfigDir() string {
	if v := strings.TrimSpace(os.Getenv("ANICLI_CONFIG_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); v != "" {
		return filepath.Join(v, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), AppName, "config")
	}
	return filepath.Join(home, ".config", AppName)
}

func DataDir() string {
	if v := strings.TrimSpace(os.Getenv("ANICLI_DATA_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); v != "" {
		return filepath.Join(v, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), AppName, "data")
	}
	return filepath.Join(home, ".local", "share", AppName)
}

func CacheDir() string {
	if v := strings.TrimSpace(os.Getenv("ANICLI_CACHE_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); v != "" {
		return filepath.Join(v, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), AppName, "cache")
	}
	return filepath.Join(home, ".cache", AppName)
}

func SettingsPath() string {
	return filepath.Join(ConfigDir(), "settings.json")
}

func SessionPath() string {
	return filepath.Join(DataDir(), "session.json")
}

func MALSessionPath() string {
	return filepath.Join(DataDir(), "mal_session.json")
}

func MALRelationsCachePath() string {
	return filepath.Join(CacheDir(), "mal_relations.json")
}

func SyncStatePath() string {
	return filepath.Join(DataDir(), "sync_state.json")
}

// SyncBundlePath is where what the app sync read or sent last is kept, still
// encrypted: while the remote has the same, it needn't be read again.
func SyncBundlePath() string {
	return filepath.Join(DataDir(), "sync_bundle.tar.enc")
}

func CatalogCachePath() string {
	return filepath.Join(CacheDir(), "catalog.json")
}

func SynopsesCachePath() string {
	return filepath.Join(CacheDir(), "synopses.json")
}

func CloudFoldersCachePath() string {
	return filepath.Join(CacheDir(), "cloud_folders.json")
}

func CloudOSTFoldersCachePath() string {
	return filepath.Join(CacheDir(), "cloud_ost_folders.json")
}

// OSTListsCacheDir has a list of the files of each OST that was looked for.
func OSTListsCacheDir() string {
	return filepath.Join(CacheDir(), "osts")
}

func WorldsubCatalogCachePath() string {
	return filepath.Join(CacheDir(), "worldsub_catalog.json")
}

// IsWorldsubBaseURL reports whether base targets a World Cloud (GDI) worker endpoint.
func IsWorldsubBaseURL(base string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(base)), "worldsub")
}

func CoversCacheDir() string {
	return filepath.Join(CacheDir(), "covers")
}

func ListsDir() string {
	return filepath.Join(DataDir(), "lists")
}

func WriteFileSecure(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return i18n.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return i18n.Errorf("create temporary file: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return i18n.Errorf("set permission 0600: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return i18n.Errorf("write file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return i18n.Errorf("sync file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return i18n.Errorf("close file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return i18n.Errorf("move file to %s: %w", path, err)
	}
	return nil
}

// CoverGraphicsModes are the values of cover_graphics, in the TUI's cycle
// order: detect the terminal's protocol, never use one, or force one.
var CoverGraphicsModes = []string{"auto", "off", "sixel", "iterm2", "kitty"}

// NormalizeCoverGraphics validates a cover_graphics value ("" = auto).
func NormalizeCoverGraphics(v string) (string, bool) {
	switch v = strings.ToLower(strings.TrimSpace(v)); v {
	case "":
		v = "auto"
	case "iterm":
		v = "iterm2"
	}
	for _, m := range CoverGraphicsModes {
		if v == m {
			return v, true
		}
	}
	return "", false
}

func Load() (Settings, error) {
	def := DefaultSettings()
	raw, err := os.ReadFile(SettingsPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return def, nil
		}
		return def, i18n.Errorf("read settings: %w", err)
	}
	s := def
	if err := json.Unmarshal(raw, &s); err != nil {
		return def, i18n.Errorf("decode settings: %w", err)
	}
	return s.Clamped(), nil
}

func Save(s Settings) error {
	s = s.Clamped()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return i18n.Errorf("serialize settings: %w", err)
	}
	data = append(data, '\n')
	if _, err := os.Stat(SettingsPath()); errors.Is(err, os.ErrNotExist) {
		// They begin anew. What isn't in them yet would count as changed here since
		// the last sync, and the next one would take that to the other devices.
		_ = os.Remove(SyncStatePath())
	}
	return WriteFileSecure(SettingsPath(), data)
}

// SaveChanges saves what of s was changed since it was read as was. The other
// settings stay as the file has them by now: a sync or another aniCLI may have
// written there. It returns what is saved.
func SaveChanges(was, s Settings) (Settings, error) {
	now, err := Load()
	if err != nil {
		return s, Save(s) // it can't be read: there is nothing to keep
	}
	was, s = was.Clamped().Clone(), s.Clamped().Clone()
	from, to := reflect.ValueOf(s), reflect.ValueOf(&now).Elem()
	for i := range from.NumField() {
		if f := from.Field(i); !reflect.DeepEqual(f.Interface(), reflect.ValueOf(was).Field(i).Interface()) {
			to.Field(i).Set(f)
		}
	}
	return now, Save(now)
}

// Clone gives a copy that shares nothing with s.
func (s Settings) Clone() (c Settings) {
	raw, err := json.Marshal(s)
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return s // a number that JSON has no way to write: Save fails too
	}
	return c
}

type PasswordOptions struct {
	Override       string
	AskInteractive bool
	FromStdin      bool
	Confirm        bool
	PromptLabel    string
	Stdin          io.Reader
	Stderr         io.Writer
}

// ResolvePassword resolves the encryption/decryption password according to precedence:
// 1. --password-stdin (FromStdin)
// 2. --ask-password (AskInteractive)
// 3. Explicit Override (e.g. TUI modal)
// 4. ANICLI_PASSWORD environment variable
// 5. Saved DefaultPassword in settings.json
// 6. Interactive masked prompt (if TTY)
func ResolvePassword(s Settings, opts PasswordOptions) (string, error) {
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	if opts.FromStdin {
		r := bufio.NewReader(stdin)
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", i18n.Errorf("read password from stdin: %w", err)
		}
		pass := strings.TrimRight(line, "\r\n")
		if pass == "" {
			return "", i18n.Error("empty password received from stdin")
		}
		return pass, nil
	}

	if !opts.AskInteractive {
		if opts.Override != "" {
			return opts.Override, nil
		}
		if env := os.Getenv(EnvPasswordVar); env != "" {
			return env, nil
		}
		if s.DefaultPassword != "" {
			return s.DefaultPassword, nil
		}
	}

	label := opts.PromptLabel
	if label == "" {
		label = i18n.T("Encryption password")
	}
	return PromptPassword(label, opts.Confirm, stderr)
}

func PromptPassword(label string, confirm bool, stderr io.Writer) (string, error) {
	if stderr == nil {
		stderr = os.Stderr
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", i18n.Errorf("not an interactive terminal: set %s, set a default password with `anicli config set-password`, or use `--password-stdin`", EnvPasswordVar)
	}
	fmt.Fprintf(stderr, "%s: ", label)
	b1, err := term.ReadPassword(fd)
	fmt.Fprintln(stderr)
	if err != nil {
		return "", i18n.Errorf("read password: %w", err)
	}
	p1 := string(b1)
	if p1 == "" {
		return "", i18n.Error("the password can't be empty")
	}
	if confirm {
		i18n.Fprintf(stderr, "Confirm %s: ", strings.ToLower(label))
		b2, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		if err != nil {
			return "", i18n.Errorf("read password confirmation: %w", err)
		}
		if p1 != string(b2) {
			return "", i18n.Error("the passwords don't match")
		}
	}
	return p1, nil
}
