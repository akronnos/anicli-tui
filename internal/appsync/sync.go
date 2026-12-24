package appsync

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/watch"
)

const (
	bundleVersion     = 1
	maxBundleTarBytes = 64 << 20 // 64 MiB safety ceiling for app sync payload
)

type Mode string

const (
	ModeMerge  Mode = "merge"
	ModePush   Mode = "push"
	ModePull   Mode = "pull"
	ModeStatus Mode = "status"
)

type ConflictPolicy string

const (
	ConflictMerge    ConflictPolicy = "merge"
	ConflictLocal    ConflictPolicy = "local"
	ConflictRemote   ConflictPolicy = "remote"
	ConflictKeepBoth ConflictPolicy = "keep-both"
)

type ItemKind string

const (
	KindSettings ItemKind = "settings"
	KindList     ItemKind = "list"
	KindSession  ItemKind = "session"
	KindWatched  ItemKind = "watched"
)

// watchedKey is what was watched: the store of package watch.
const watchedKey = "watched/watch.json"

type ActionKind string

const (
	ActionSame         ActionKind = "same"
	ActionPush         ActionKind = "push"
	ActionPull         ActionKind = "pull"
	ActionMerge        ActionKind = "merge"
	ActionDeleteLocal  ActionKind = "delete_local"
	ActionDeleteRemote ActionKind = "delete_remote"
	ActionConflict     ActionKind = "conflict"
)

type Options struct {
	RemoteOverride  string
	Password        string
	Mode            Mode
	Conflict        ConflictPolicy
	IncludeSettings bool
	IncludeLists    bool
	IncludeSessions bool
	IncludeWatched  bool // what was watched: always added up, whatever Mode and Conflict say
	Force           bool
	DryRun          bool
	RcloneBin       string
	RcloneFlags     []string
	DriveChunkSize  string
	Backend         RemoteBackend

	automatic bool // nobody asked for it: see Automatic
}

func DefaultOptions() Options {
	return Options{
		Mode:            ModeMerge,
		Conflict:        ConflictMerge,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
		IncludeWatched:  true,
	}
}

type PlanItem struct {
	Key    string     `json:"key"`
	Kind   ItemKind   `json:"kind"`
	Action ActionKind `json:"action"`
	Detail string     `json:"detail,omitempty"`
}

type Report struct {
	Mode            Mode       `json:"mode"`
	RemoteTarget    string     `json:"remote_target"`
	RemoteExists    bool       `json:"remote_exists"`
	RemoteUpdatedAt time.Time  `json:"remote_updated_at,omitempty"`
	RemoteHost      string     `json:"remote_host,omitempty"`
	Items           []PlanItem `json:"items"`
	Pushed          bool       `json:"pushed"`
	Pulled          bool       `json:"pulled"`
	DryRun          bool       `json:"dry_run,omitempty"`
	Conflicts       int        `json:"conflicts"`
}

// SummaryCounts summarizes non-no-op actions in r.
func (r Report) SummaryCounts() (push, pull, merge, delLocal, delRemote, same int) {
	for _, it := range r.Items {
		switch it.Action {
		case ActionPush:
			push++
		case ActionPull:
			pull++
		case ActionMerge:
			merge++
		case ActionDeleteLocal:
			delLocal++
		case ActionDeleteRemote:
			delRemote++
		case ActionSame:
			same++
		}
	}
	return
}

type BundleMeta struct {
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Host      string    `json:"host,omitempty"`
}

type Bundle struct {
	Meta        BundleMeta
	Settings    *PortableSettings
	SettingsRaw []byte
	Lists       map[string][]byte // keys: "lists/<name>.txt"
	Sessions    map[string][]byte // keys: "sessions/session.json", "sessions/mal_session.json"
	Watched     []byte            // watch.Store's file
}

type SyncState struct {
	Version      int               `json:"version"`
	RemoteTarget string            `json:"remote_target"`
	LastSyncAt   time.Time         `json:"last_sync_at"`
	BaseSettings json.RawMessage   `json:"base_settings,omitempty"`
	ItemHashes   map[string]string `json:"item_hashes,omitempty"`
	Watched      string            `json:"watched,omitempty"` // hash of what was watched
	Without      []ItemKind        `json:"without,omitempty"` // what the last sync by hand left out
}

func (s *Options) normalize() {
	if s.Mode == "" {
		s.Mode = ModeMerge
	}
	if s.Conflict == "" {
		s.Conflict = ConflictMerge
	}
	if !s.IncludeSettings && !s.IncludeLists && !s.IncludeSessions && !s.IncludeWatched {
		s.IncludeSettings = true
		s.IncludeLists = true
		s.IncludeSessions = true
		s.IncludeWatched = true
	}
}

func ParseConflictPolicy(raw string) (ConflictPolicy, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "merge":
		return ConflictMerge, nil
	case "local":
		return ConflictLocal, nil
	case "remote":
		return ConflictRemote, nil
	case "keep-both", "both":
		return ConflictKeepBoth, nil
	default:
		return "", fmt.Errorf("política de conflito inválida %q (use: merge, local, remote, keep-both)", raw)
	}
}

// EncodeBundle packs b into a deterministic tar archive encrypted with
// OpenSSL-compatible AES-256-CBC + PBKDF2 SHA-256.
func EncodeBundle(b Bundle, password string) ([]byte, error) {
	if strings.TrimSpace(password) == "" {
		return nil, crypto.ErrEmptyPassword
	}

	now := b.Meta.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC().Truncate(time.Second)
	}
	if b.Meta.Version == 0 {
		b.Meta.Version = bundleVersion
	}
	metaBytes, err := json.MarshalIndent(b.Meta, "", "  ")
	if err != nil {
		return nil, err
	}

	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	writeEntry := func(name string, data []byte) error {
		hdr := &tar.Header{
			Name:     path.Clean(strings.TrimLeft(filepath.ToSlash(name), "/")),
			Mode:     0o600,
			Size:     int64(len(data)),
			ModTime:  now,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	if err := writeEntry("meta.json", metaBytes); err != nil {
		return nil, err
	}
	if len(b.SettingsRaw) > 0 {
		if err := writeEntry("settings/portable.json", b.SettingsRaw); err != nil {
			return nil, err
		}
	} else if b.Settings != nil {
		raw, err := b.Settings.MarshalCanonical()
		if err != nil {
			return nil, err
		}
		if err := writeEntry("settings/portable.json", raw); err != nil {
			return nil, err
		}
	}

	listKeys := sortedMapKeys(b.Lists)
	for _, k := range listKeys {
		if err := writeEntry(k, b.Lists[k]); err != nil {
			return nil, err
		}
	}
	sessKeys := sortedMapKeys(b.Sessions)
	for _, k := range sessKeys {
		if err := writeEntry(k, b.Sessions[k]); err != nil {
			return nil, err
		}
	}
	if len(b.Watched) > 0 {
		if err := writeEntry(watchedKey, b.Watched); err != nil {
			return nil, err
		}
	}

	if err := tw.Close(); err != nil {
		return nil, err
	}

	var encBuf bytes.Buffer
	ew, err := crypto.NewEncryptWriter(&encBuf, password)
	if err != nil {
		return nil, err
	}
	if _, err := ew.Write(tarBuf.Bytes()); err != nil {
		return nil, err
	}
	if err := ew.Close(); err != nil {
		return nil, err
	}
	return encBuf.Bytes(), nil
}

// DecodeBundle decrypts ciphertext and parses the contained app-sync tar payload.
func DecodeBundle(ciphertext []byte, password string) (Bundle, error) {
	if strings.TrimSpace(password) == "" {
		return Bundle{}, crypto.ErrEmptyPassword
	}
	dr, err := crypto.NewDecryptReader(bytes.NewReader(ciphertext), password)
	if err != nil {
		return Bundle{}, err
	}

	limited := io.LimitReader(dr, maxBundleTarBytes)
	tr := tar.NewReader(limited)

	out := Bundle{
		Lists:    make(map[string][]byte),
		Sessions: make(map[string][]byte),
	}

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, crypto.ErrInvalidPadding) || errors.Is(err, tar.ErrHeader) {
				return Bundle{}, fmt.Errorf("senha incorreta ou pacote corrompido: %w", crypto.ErrInvalidPadding)
			}
			return Bundle{}, fmt.Errorf("ler pacote de sync descriptografado: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		name, ok := sanitizeBundleEntryName(hdr.Name)
		if !ok {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBundleTarBytes))
		if err != nil {
			return Bundle{}, fmt.Errorf("ler entrada %s: %w", name, err)
		}

		switch {
		case name == "meta.json":
			if err := json.Unmarshal(data, &out.Meta); err != nil {
				return Bundle{}, fmt.Errorf("decodificar meta.json: %w", err)
			}
		case name == "settings/portable.json":
			var p PortableSettings
			if err := json.Unmarshal(data, &p); err != nil {
				return Bundle{}, fmt.Errorf("decodificar settings/portable.json: %w", err)
			}
			norm := p.Normalize()
			canon, err := norm.MarshalCanonical()
			if err != nil {
				return Bundle{}, err
			}
			out.Settings = &norm
			out.SettingsRaw = canon
		case strings.HasPrefix(name, "lists/"):
			base := path.Base(name)
			if isSafeListFilename(base) {
				out.Lists["lists/"+base] = normalizeTextBytes(data)
			}
		case name == "sessions/session.json" || name == "sessions/mal_session.json":
			out.Sessions[name] = data
		case name == watchedKey:
			out.Watched = data
		}
	}

	if _, err := io.Copy(io.Discard, dr); err != nil {
		if errors.Is(err, crypto.ErrInvalidPadding) {
			return Bundle{}, fmt.Errorf("senha incorreta ou pacote corrompido: %w", crypto.ErrInvalidPadding)
		}
		return Bundle{}, err
	}
	return out, nil
}

// Inspect previews what Run would do without modifying local files or uploading.
func Inspect(ctx context.Context, opts Options) (Report, error) {
	if opts.Mode == "" || opts.Mode == ModeStatus {
		opts.Mode = ModeMerge
	}
	opts.DryRun = true
	return Run(ctx, opts)
}

// syncing is held by the sync that runs in this process: one that nobody asked
// for may be under way when another is asked for.
var syncing = make(chan struct{}, 1)

var sending atomic.Bool

// Sending tells whether a sync is writing to its remote.
func Sending() bool { return sending.Load() }

// Wait waits, up to most, for the sync that is under way to end.
func Wait(most time.Duration) {
	select {
	case syncing <- struct{}{}:
		<-syncing
	case <-time.After(most):
	}
}

// errChanged says that another device wrote while this one was about to, or
// that something was changed here meanwhile.
var errChanged = errors.New("algo mudou durante o sync")

// Run executes app-data synchronization (merge, push, pull, or dry-run/status).
func Run(ctx context.Context, opts Options) (Report, error) {
	opts.normalize()
	select {
	case syncing <- struct{}{}:
		defer func() { <-syncing }()
	case <-ctx.Done():
		return Report{}, ctx.Err()
	}
	for range 2 {
		if rep, err := run(ctx, opts, true); !errors.Is(err, errChanged) {
			return rep, err
		}
	}
	return run(ctx, opts, false) // some remotes give another date each time
}

func run(ctx context.Context, opts Options, careful bool) (Report, error) {
	settings, err := config.Load()
	if err != nil {
		return Report{}, err
	}
	backend := opts.Backend
	if backend == nil {
		backend = NewRcloneBackend(settings, opts.RcloneBin, opts.RcloneFlags, opts.DriveChunkSize)
	}

	remoteTarget, before, remoteExists, err := ProbeSyncTarget(ctx, backend, settings, opts.RemoteOverride)
	if err != nil {
		return Report{}, err
	}
	wasThere := remoteExists

	password := opts.Password
	if password == "" {
		password = effectivePassword(settings)
	}
	if password == "" {
		return Report{}, crypto.ErrEmptyPassword
	}

	var remoteBundle *Bundle
	kept := false // the remote still has what is known already
	if remoteExists {
		cipher, err := os.ReadFile(config.SyncBundlePath())
		if kept = err == nil && md5Hex(cipher) == before.MD5; !kept {
			cipher, err = backend.Download(ctx, remoteTarget)
		}
		if err != nil {
			if errors.Is(err, ErrRemoteNotFound) {
				remoteExists = false
			} else {
				return Report{}, err
			}
		} else {
			decoded, derr := DecodeBundle(cipher, password)
			if derr != nil {
				if !(opts.Mode == ModePush && opts.Force) {
					return Report{}, derr
				}
				// Push --force allows intentionally rotating password on overwrite.
				remoteExists = false
			} else {
				remoteBundle = &decoded
				if !kept {
					_ = config.WriteFileSecure(config.SyncBundlePath(), cipher)
				}
			}
		}
	}
	// What was changed while the remote answered counts too.
	if settings, err = config.Load(); err != nil {
		return Report{}, err
	}

	if opts.Mode == ModePull && !remoteExists {
		return Report{}, fmt.Errorf("nenhum pacote de sync encontrado em %s (faça um `anicli sync push` primeiro)", remoteTarget)
	}

	localBundle, settingsModTime, err := collectLocalBundle(settings)
	if err != nil {
		return Report{}, err
	}

	prevState := loadSyncState()
	hasBaseline := prevState.RemoteTarget == remoteTarget && len(prevState.ItemHashes) > 0

	// Guard against accidental overwrites in explicit Push / Pull modes unless --force.
	if !opts.Force {
		switch opts.Mode {
		case ModePush:
			if remoteBundle != nil && !opts.DryRun {
				if reason := checkRemoteDriftBeforePush(opts, *remoteBundle, localBundle, prevState, hasBaseline); reason != "" {
					return Report{}, errors.New(reason)
				}
			}
		case ModePull:
			if remoteBundle != nil && !opts.DryRun {
				if reason := checkLocalDriftBeforePull(opts, *remoteBundle, localBundle, prevState, hasBaseline); reason != "" {
					return Report{}, errors.New(reason)
				}
			}
		}
	}

	plan, err := computeExecutionPlan(opts, settings, settingsModTime, localBundle, remoteBundle, prevState, hasBaseline)
	if err != nil {
		return Report{}, err
	}

	rep := Report{
		Mode:         opts.Mode,
		RemoteTarget: remoteTarget,
		RemoteExists: remoteExists,
		Items:        plan.reportItems,
		DryRun:       opts.DryRun,
		Conflicts:    plan.conflicts,
	}
	if remoteBundle != nil {
		rep.RemoteUpdatedAt = remoteBundle.Meta.UpdatedAt
		rep.RemoteHost = remoteBundle.Meta.Host
	}

	if opts.DryRun || opts.Mode == ModeStatus {
		return rep, nil
	}

	upload := plan.uploadBundle != nil && (!remoteExists || plan.remoteChanged && !bundlesEqualForUpload(*plan.uploadBundle, remoteBundle))
	if upload && careful && !kept { // reading it took a while
		now, err := backend.Stat(ctx, remoteTarget)
		if err != nil && !errors.Is(err, ErrRemoteNotFound) {
			return rep, err
		}
		if isThere := err == nil; isThere != wasThere || isThere && !now.same(before) {
			return rep, errChanged
		}
		// That took a while too.
		s, err := config.Load()
		if err != nil {
			return rep, err
		}
		if b, _, err := collectLocalBundle(s); err != nil || !bundlesEqualForUpload(b, &localBundle) {
			return rep, cmp.Or(err, errChanged)
		}
	}

	if plan.localChanged {
		if err := applyLocalPlan(opts, settings, plan); err != nil {
			return rep, err
		}
		rep.Pulled = true
	}

	if upload {
		cipher, err := EncodeBundle(*plan.uploadBundle, password)
		if err != nil {
			return rep, err
		}
		sending.Store(true)
		err = backend.Upload(ctx, remoteTarget, cipher)
		sending.Store(false)
		if err != nil {
			return rep, err
		}
		_ = config.WriteFileSecure(config.SyncBundlePath(), cipher)
		rep.Pushed = true
	}

	nextState := buildNextSyncState(remoteTarget, opts, prevState, plan)
	if err := saveSyncState(nextState); err != nil {
		return rep, err
	}
	return rep, nil
}

type plannedExecution struct {
	reportItems     []PlanItem
	conflicts       int
	localChanged    bool
	remoteChanged   bool
	finalSettings   *PortableSettings
	finalSetRaw     []byte
	finalLists      map[string][]byte // desired lists on disk & remote (for enabled scope)
	deletedLists    []string          // basenames or "lists/..." keys to delete locally
	finalSessions   map[string][]byte
	deletedSessions []string
	finalWatched    []byte
	uploadBundle    *Bundle
}

func computeExecutionPlan(
	opts Options,
	localFull config.Settings,
	settingsMod time.Time,
	local Bundle,
	remote *Bundle,
	base SyncState,
	hasBaseline bool,
) (plannedExecution, error) {
	execPlan := plannedExecution{
		finalLists:    make(map[string][]byte),
		finalSessions: make(map[string][]byte),
	}

	localNewer := true
	if remote != nil && !remote.Meta.UpdatedAt.IsZero() && !settingsMod.IsZero() {
		localNewer = settingsMod.After(remote.Meta.UpdatedAt)
	}

	// The baseline describes the last bundle both sides agreed on. Once that
	// bundle is gone (deleted or moved on the remote) it says nothing about
	// what was deleted: using it would turn every unchanged local list and
	// session into "deleted remotely" and wipe them. Treat a missing bundle as
	// a new remote instead, so local data is kept and pushed back up.
	if remote == nil {
		hasBaseline = false
	}

	baseHashes := base.ItemHashes
	if !hasBaseline {
		baseHashes = nil
	}

	// 1. Settings
	if opts.IncludeSettings {
		remSettings := []byte(nil)
		if remote != nil {
			remSettings = remote.SettingsRaw
		}
		locSettings := local.SettingsRaw
		baseSet := []byte(nil)
		if hasBaseline {
			baseSet = base.BaseSettings
		}

		action, chosenRaw, chosenStruct, confCount, err := planSettings(
			opts, baseHashes["settings"], baseSet, locSettings, remSettings, localNewer,
		)
		if err != nil {
			return execPlan, err
		}
		execPlan.conflicts += confCount
		if chosenRaw != nil {
			execPlan.finalSetRaw = chosenRaw
			execPlan.finalSettings = chosenStruct
		}
		if len(chosenRaw) > 0 && !bytes.Equal(chosenRaw, locSettings) {
			execPlan.localChanged = true
		}
		if len(chosenRaw) > 0 && !bytes.Equal(chosenRaw, remSettings) {
			execPlan.remoteChanged = true
		}
		execPlan.reportItems = append(execPlan.reportItems, PlanItem{
			Key:    "settings",
			Kind:   KindSettings,
			Action: action,
			Detail: settingsActionDetail(action, confCount),
		})
	} else if remote != nil && len(remote.SettingsRaw) > 0 {
		execPlan.finalSetRaw = remote.SettingsRaw
		execPlan.finalSettings = remote.Settings
	}

	// 2. Lists
	if opts.IncludeLists {
		listKeys := collectAllKeys(baseHashes, "lists/", local.Lists, remoteLists(remote))
		for _, k := range listKeys {
			locData, hasLoc := local.Lists[k]
			var remData []byte
			var hasRem bool
			if remote != nil {
				remData, hasRem = remote.Lists[k]
			}
			baseHash := ""
			if baseHashes != nil {
				baseHash = baseHashes[k]
			}
			res := resolveListItem(opts, k, baseHash, locData, hasLoc, remData, hasRem, remoteHostOrTS(remote))
			execPlan.reportItems = append(execPlan.reportItems, res.item)
			execPlan.conflicts += res.conflicts

			if res.extraKey != "" && len(res.extraData) > 0 {
				execPlan.finalLists[res.extraKey] = res.extraData
				execPlan.localChanged = true
				execPlan.remoteChanged = true
			}
			if res.writeLocal {
				execPlan.localChanged = true
			}
			if res.deleteLocal {
				execPlan.deletedLists = append(execPlan.deletedLists, k)
				execPlan.localChanged = true
			}
			if res.writeRemote {
				execPlan.remoteChanged = true
			}
			if res.deleteRemote {
				execPlan.remoteChanged = true
			}
			if res.finalPresent {
				execPlan.finalLists[k] = res.finalData
			}
		}
	} else if remote != nil {
		for k, v := range remote.Lists {
			execPlan.finalLists[k] = v
		}
	}

	// 3. Sessions
	if opts.IncludeSessions {
		sessKeys := []string{"sessions/session.json", "sessions/mal_session.json"}
		for _, k := range sessKeys {
			locData, hasLoc := local.Sessions[k]
			var remData []byte
			var hasRem bool
			if remote != nil {
				remData, hasRem = remote.Sessions[k]
			}
			baseHash := ""
			if baseHashes != nil {
				baseHash = baseHashes[k]
			}
			if !hasLoc && !hasRem && baseHash == "" {
				continue
			}
			res := resolveSessionItem(opts, k, baseHash, locData, hasLoc, remData, hasRem, remote)
			execPlan.reportItems = append(execPlan.reportItems, res.item)
			execPlan.conflicts += res.conflicts
			if res.writeLocal {
				execPlan.localChanged = true
			}
			if res.deleteLocal {
				execPlan.deletedSessions = append(execPlan.deletedSessions, k)
				execPlan.localChanged = true
			}
			if res.writeRemote || res.deleteRemote {
				execPlan.remoteChanged = true
			}
			if res.finalPresent {
				execPlan.finalSessions[k] = res.finalData
			}
		}
	} else if remote != nil {
		for k, v := range remote.Sessions {
			execPlan.finalSessions[k] = v
		}
	}

	// 4. What was watched
	var theirs []byte
	if remote != nil {
		theirs = remote.Watched
	}
	execPlan.finalWatched = theirs
	if opts.IncludeWatched && len(local.Watched)+len(theirs) > 0 {
		item, both, err := planWatched(opts, local.Watched, theirs)
		if err != nil {
			return execPlan, err
		}
		execPlan.finalWatched = both
		execPlan.localChanged = execPlan.localChanged || opts.Mode != ModePush && !bytes.Equal(both, local.Watched)
		execPlan.remoteChanged = execPlan.remoteChanged || !bytes.Equal(both, theirs)
		execPlan.reportItems = append(execPlan.reportItems, item)
	}

	// Prepare upload bundle payload.
	host, _ := os.Hostname()
	up := Bundle{
		Meta: BundleMeta{
			Version:   bundleVersion,
			UpdatedAt: time.Now().UTC().Truncate(time.Second),
			Host:      strings.TrimSpace(host),
		},
		Settings:    execPlan.finalSettings,
		SettingsRaw: execPlan.finalSetRaw,
		Lists:       execPlan.finalLists,
		Sessions:    execPlan.finalSessions,
		Watched:     execPlan.finalWatched,
	}
	if !opts.IncludeSettings && (remote == nil || len(remote.SettingsRaw) == 0) {
		up.Settings = nil
		up.SettingsRaw = nil
	}
	// The bundle holds every final item, changed or not. A pull only updates
	// local data: leave uploadBundle nil so nothing is pushed, even when the
	// remote bundle is missing.
	if opts.Mode == ModePull {
		execPlan.remoteChanged = false
	} else {
		execPlan.uploadBundle = &up
	}

	// Keep order clean in report.
	sort.SliceStable(execPlan.reportItems, func(i, j int) bool {
		if execPlan.reportItems[i].Kind != execPlan.reportItems[j].Kind {
			return kindOrder(execPlan.reportItems[i].Kind) < kindOrder(execPlan.reportItems[j].Kind)
		}
		return execPlan.reportItems[i].Key < execPlan.reportItems[j].Key
	})

	_ = localFull
	return execPlan, nil
}

func kindOrder(k ItemKind) int {
	switch k {
	case KindSettings:
		return 0
	case KindList:
		return 1
	case KindSession:
		return 2
	default:
		return 3
	}
}

// planWatched adds up what was watched on both sides. Neither loses anything,
// so there is no conflict: a push gives this device's to the others, a pull
// theirs to this one, and a merge does both.
func planWatched(opts Options, ours, theirs []byte) (PlanItem, []byte, error) {
	item := PlanItem{Key: "watched", Kind: KindWatched, Action: ActionSame}
	both, err := watch.Merge(ours, theirs)
	if err != nil && opts.Mode == ModePush && opts.Force {
		both, err = watch.Merge(ours, nil) // theirs can't be read: replaced
	}
	if err != nil {
		return item, nil, fmt.Errorf("%w (`anicli sync push --force` o substitui, `--no-watched` o deixa de fora)", err)
	}
	pull := opts.Mode != ModePush && !bytes.Equal(both, ours)
	push := opts.Mode != ModePull && !bytes.Equal(both, theirs)
	var news []string
	if n := watch.News(ours, both); pull && n > 0 {
		news = append(news, fmt.Sprintf("%d de outros dispositivos", n))
	}
	if n := watch.News(theirs, both); push && n > 0 {
		news = append(news, fmt.Sprintf("%d deste", n))
	}
	switch {
	case pull && push:
		item.Action = ActionMerge
	case pull:
		item.Action = ActionPull
	case push:
		item.Action = ActionPush
	}
	if len(news) > 0 {
		item.Detail = "episódios: " + strings.Join(news, ", ")
	}
	return item, both, nil
}

func planSettings(
	opts Options,
	baseHash string,
	baseRaw, locRaw, remRaw []byte,
	localNewer bool,
) (ActionKind, []byte, *PortableSettings, int, error) {
	switch opts.Mode {
	case ModePush:
		var p PortableSettings
		_ = json.Unmarshal(locRaw, &p)
		norm := p.Normalize()
		if len(remRaw) > 0 && bytes.Equal(locRaw, remRaw) {
			return ActionSame, locRaw, &norm, 0, nil
		}
		return ActionPush, locRaw, &norm, 0, nil

	case ModePull:
		if len(remRaw) == 0 {
			var p PortableSettings
			_ = json.Unmarshal(locRaw, &p)
			norm := p.Normalize()
			return ActionSame, locRaw, &norm, 0, nil
		}
		var p PortableSettings
		_ = json.Unmarshal(remRaw, &p)
		norm := p.Normalize()
		if bytes.Equal(locRaw, remRaw) {
			return ActionSame, remRaw, &norm, 0, nil
		}
		return ActionPull, remRaw, &norm, 0, nil

	default: // ModeMerge / ModeStatus
		if len(remRaw) == 0 {
			var p PortableSettings
			_ = json.Unmarshal(locRaw, &p)
			norm := p.Normalize()
			return ActionPush, locRaw, &norm, 0, nil
		}
		if bytes.Equal(locRaw, remRaw) {
			var p PortableSettings
			_ = json.Unmarshal(locRaw, &p)
			norm := p.Normalize()
			return ActionSame, locRaw, &norm, 0, nil
		}
		locHash := sha256Hex(locRaw)
		remHash := sha256Hex(remRaw)
		if baseHash != "" && locHash == baseHash && remHash != baseHash {
			var p PortableSettings
			_ = json.Unmarshal(remRaw, &p)
			norm := p.Normalize()
			return ActionPull, remRaw, &norm, 0, nil
		}
		if baseHash != "" && remHash == baseHash && locHash != baseHash {
			var p PortableSettings
			_ = json.Unmarshal(locRaw, &p)
			norm := p.Normalize()
			return ActionPush, locRaw, &norm, 0, nil
		}
		mergedStruct, mergedRaw, conflicts, err := mergePortableSettings(baseRaw, locRaw, remRaw, localNewer, opts.Conflict)
		if err != nil {
			return "", nil, nil, 0, err
		}
		act := ActionMerge
		switch {
		case bytes.Equal(mergedRaw, locRaw) && !bytes.Equal(mergedRaw, remRaw):
			act = ActionPush
		case bytes.Equal(mergedRaw, remRaw) && !bytes.Equal(mergedRaw, locRaw):
			act = ActionPull
		case bytes.Equal(mergedRaw, locRaw) && bytes.Equal(mergedRaw, remRaw):
			act = ActionSame
		}
		return act, mergedRaw, &mergedStruct, conflicts, nil
	}
}

type itemResolution struct {
	item         PlanItem
	finalPresent bool
	finalData    []byte
	writeLocal   bool
	deleteLocal  bool
	writeRemote  bool
	deleteRemote bool
	extraKey     string
	extraData    []byte
	conflicts    int
}

func resolveListItem(
	opts Options,
	key, baseHash string,
	locData []byte, hasLoc bool,
	remData []byte, hasRem bool,
	conflictSuffix string,
) itemResolution {
	switch opts.Mode {
	case ModePush:
		if hasLoc {
			if hasRem && bytes.Equal(locData, remData) {
				return itemResolution{
					item:         PlanItem{Key: key, Kind: KindList, Action: ActionSame},
					finalPresent: true, finalData: locData,
				}
			}
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionPush},
				finalPresent: true, finalData: locData, writeRemote: true,
			}
		}
		if hasRem {
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionDeleteRemote},
				deleteRemote: true,
			}
		}
		return itemResolution{item: PlanItem{Key: key, Kind: KindList, Action: ActionSame}}

	case ModePull:
		if hasRem {
			if hasLoc && bytes.Equal(locData, remData) {
				return itemResolution{
					item:         PlanItem{Key: key, Kind: KindList, Action: ActionSame},
					finalPresent: true, finalData: remData,
				}
			}
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionPull},
				finalPresent: true, finalData: remData, writeLocal: true,
			}
		}
		if hasLoc && (baseHash != "" || opts.Force) {
			return itemResolution{
				item:        PlanItem{Key: key, Kind: KindList, Action: ActionDeleteLocal},
				deleteLocal: true,
			}
		}
		if hasLoc {
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionSame, Detail: "mantida localmente"},
				finalPresent: false,
			}
		}
		return itemResolution{item: PlanItem{Key: key, Kind: KindList, Action: ActionSame}}
	}

	// ModeMerge / ModeStatus (3-way)
	lh := hashIfPresent(locData, hasLoc)
	rh := hashIfPresent(remData, hasRem)

	if lh == rh {
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionSame},
			finalPresent: hasLoc, finalData: locData,
		}
	}

	// Deletion propagation when untouched on the opposite side.
	if baseHash != "" && lh == baseHash && !hasRem {
		return itemResolution{
			item:        PlanItem{Key: key, Kind: KindList, Action: ActionDeleteLocal},
			deleteLocal: true,
		}
	}
	if baseHash != "" && rh == baseHash && !hasLoc {
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionDeleteRemote},
			deleteRemote: true,
		}
	}

	// Clean one-sided add or update.
	if (hasRem && !hasLoc && baseHash == "") || (baseHash != "" && lh == baseHash && hasRem) {
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionPull},
			finalPresent: true, finalData: remData, writeLocal: true,
		}
	}
	if (hasLoc && !hasRem && baseHash == "") || (baseHash != "" && rh == baseHash && hasLoc) {
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionPush},
			finalPresent: true, finalData: locData, writeRemote: true,
		}
	}

	// Deletion-vs-modification conflict.
	if !hasLoc && hasRem {
		if opts.Conflict == ConflictLocal {
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionDeleteRemote, Detail: "local removeu (conflito)"},
				deleteRemote: true, conflicts: 1,
			}
		}
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionPull, Detail: "preservada versão remota modificada"},
			finalPresent: true, finalData: remData, writeLocal: true, conflicts: 1,
		}
	}
	if hasLoc && !hasRem {
		if opts.Conflict == ConflictRemote {
			return itemResolution{
				item:        PlanItem{Key: key, Kind: KindList, Action: ActionDeleteLocal, Detail: "remoto removeu (conflito)"},
				deleteLocal: true, conflicts: 1,
			}
		}
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionPush, Detail: "preservada versão local modificada"},
			finalPresent: true, finalData: locData, writeRemote: true, conflicts: 1,
		}
	}

	// Both sides edited the same list differently.
	switch opts.Conflict {
	case ConflictLocal:
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionPush, Detail: "venceu local"},
			finalPresent: true, finalData: locData, writeRemote: true, conflicts: 1,
		}
	case ConflictRemote:
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionPull, Detail: "venceu remoto"},
			finalPresent: true, finalData: remData, writeLocal: true, conflicts: 1,
		}
	case ConflictKeepBoth:
		extraKey := conflictListKey(key, conflictSuffix)
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionMerge, Detail: "cópia salva como " + path.Base(extraKey)},
			finalPresent: true, finalData: locData, writeRemote: true,
			extraKey: extraKey, extraData: remData, conflicts: 1,
		}
	default: // ConflictMerge: union-merge target lines
		mergedBytes, count, merr := mergeListBytes(locData, remData)
		if merr != nil {
			// Fallback safely to keep-both if unparseable
			extraKey := conflictListKey(key, conflictSuffix)
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionMerge, Detail: "salvas ambas as versões"},
				finalPresent: true, finalData: locData, writeRemote: true,
				extraKey: extraKey, extraData: remData, conflicts: 1,
			}
		}
		if bytes.Equal(mergedBytes, locData) && bytes.Equal(mergedBytes, remData) {
			return itemResolution{
				item:         PlanItem{Key: key, Kind: KindList, Action: ActionSame},
				finalPresent: true, finalData: mergedBytes,
			}
		}
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindList, Action: ActionMerge, Detail: fmt.Sprintf("linhas mescladas (%d itens)", count)},
			finalPresent: true, finalData: mergedBytes,
			writeLocal:  !bytes.Equal(mergedBytes, locData),
			writeRemote: !bytes.Equal(mergedBytes, remData),
		}
	}
}

func resolveSessionItem(
	opts Options,
	key, baseHash string,
	locData []byte, hasLoc bool,
	remData []byte, hasRem bool,
	remote *Bundle,
) itemResolution {
	switch opts.Mode {
	case ModePush:
		if hasLoc {
			if hasRem && bytes.Equal(locData, remData) {
				return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionSame}, finalPresent: true, finalData: locData}
			}
			return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionPush}, finalPresent: true, finalData: locData, writeRemote: true}
		}
		if hasRem {
			return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionDeleteRemote}, deleteRemote: true}
		}
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionSame}}

	case ModePull:
		if hasRem {
			if hasLoc && bytes.Equal(locData, remData) {
				return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionSame}, finalPresent: true, finalData: remData}
			}
			return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionPull}, finalPresent: true, finalData: remData, writeLocal: true}
		}
		if hasLoc && (baseHash != "" || opts.Force) {
			return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionDeleteLocal}, deleteLocal: true}
		}
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionSame}}
	}

	lh := hashIfPresent(locData, hasLoc)
	rh := hashIfPresent(remData, hasRem)
	if lh == rh {
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionSame}, finalPresent: hasLoc, finalData: locData}
	}
	if baseHash != "" && lh == baseHash && !hasRem {
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionDeleteLocal}, deleteLocal: true}
	}
	if baseHash != "" && rh == baseHash && !hasLoc {
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionDeleteRemote}, deleteRemote: true}
	}
	if (hasRem && !hasLoc && baseHash == "") || (baseHash != "" && lh == baseHash && hasRem) {
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionPull}, finalPresent: true, finalData: remData, writeLocal: true}
	}
	if (hasLoc && !hasRem && baseHash == "") || (baseHash != "" && rh == baseHash && hasLoc) {
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionPush}, finalPresent: true, finalData: locData, writeRemote: true}
	}
	if !hasLoc && hasRem {
		if opts.Conflict == ConflictLocal {
			return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionDeleteRemote}, deleteRemote: true, conflicts: 1}
		}
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionPull}, finalPresent: true, finalData: remData, writeLocal: true, conflicts: 1}
	}
	if hasLoc && !hasRem {
		if opts.Conflict == ConflictRemote {
			return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionDeleteLocal}, deleteLocal: true, conflicts: 1}
		}
		return itemResolution{item: PlanItem{Key: key, Kind: KindSession, Action: ActionPush}, finalPresent: true, finalData: locData, writeRemote: true, conflicts: 1}
	}

	// Both sessions rotated/edited independently: prefer higher expires_at unless forced by ConflictLocal/Remote.
	chooseLocal := true
	switch opts.Conflict {
	case ConflictRemote:
		chooseLocal = false
	case ConflictLocal:
		chooseLocal = true
	default:
		locExp := extractExpiresAt(locData)
		remExp := extractExpiresAt(remData)
		if remExp > locExp {
			chooseLocal = false
		} else if remExp == locExp && remote != nil && !remote.Meta.UpdatedAt.IsZero() {
			chooseLocal = true
		}
	}
	if chooseLocal {
		return itemResolution{
			item:         PlanItem{Key: key, Kind: KindSession, Action: ActionPush, Detail: "sessão local mais recente"},
			finalPresent: true, finalData: locData, writeRemote: true,
		}
	}
	return itemResolution{
		item:         PlanItem{Key: key, Kind: KindSession, Action: ActionPull, Detail: "sessão remota mais recente"},
		finalPresent: true, finalData: remData, writeLocal: true,
	}
}

func checkRemoteDriftBeforePush(opts Options, remote, local Bundle, base SyncState, hasBaseline bool) string {
	// If local already matches remote identically across included scopes, push is safe/idempotent.
	if bundlesEqualScopes(opts, local, remote) {
		return ""
	}
	if !hasBaseline {
		return "pacote de sync já existe no remoto sem histórico local; execute `anicli sync` para mesclar ou use `--force` para sobrescrever"
	}
	drifted := false
	if opts.IncludeSettings && len(remote.SettingsRaw) > 0 && sha256Hex(remote.SettingsRaw) != base.ItemHashes["settings"] {
		drifted = true
	}
	if opts.IncludeLists {
		for _, k := range collectAllKeys(base.ItemHashes, "lists/", nil, remote.Lists) {
			rb, ok := remote.Lists[k]
			if hashIfPresent(rb, ok) != base.ItemHashes[k] {
				drifted = true
				break
			}
		}
	}
	if opts.IncludeSessions {
		for _, k := range []string{"sessions/session.json", "sessions/mal_session.json"} {
			rb, ok := remote.Sessions[k]
			if hashIfPresent(rb, ok) != base.ItemHashes[k] {
				drifted = true
				break
			}
		}
	}
	if drifted {
		return "o remoto possui alterações ainda não sincronizadas; execute `anicli sync` (ou `pull`) antes do push, ou use `--force` para sobrescrever"
	}
	return ""
}

func checkLocalDriftBeforePull(opts Options, remote, local Bundle, base SyncState, hasBaseline bool) string {
	if bundlesEqualScopes(opts, local, remote) {
		return ""
	}
	if !hasBaseline {
		// On a fresh device (no lists, no sessions, only factory defaults +/- matching remote config),
		// allow `pull` cleanly without forcing `--force`.
		if opts.IncludeLists && len(local.Lists) > 0 {
			for k := range local.Lists {
				if _, ok := remote.Lists[k]; ok {
					return "existem listas locais que podem conflitar com o remoto; execute `anicli sync` para mesclar ou `anicli sync pull --force` para sobrescrever"
				}
			}
		}
		if opts.IncludeSessions && len(local.Sessions) > 0 {
			return "há sessões locais salvas; execute `anicli sync` para mesclar ou `anicli sync pull --force` para sobrescrever"
		}
		if opts.IncludeSettings && hasCustomPortableDiff(local.Settings, remote.Settings) {
			return "há configurações locais personalizadas; execute `anicli sync` para mesclar ou `anicli sync pull --force` para sobrescrever"
		}
		return ""
	}
	drifted := false
	if opts.IncludeSettings && sha256Hex(local.SettingsRaw) != base.ItemHashes["settings"] {
		drifted = true
	}
	if opts.IncludeLists {
		for _, k := range collectAllKeys(base.ItemHashes, "lists/", local.Lists, nil) {
			lb, ok := local.Lists[k]
			if hashIfPresent(lb, ok) != base.ItemHashes[k] {
				drifted = true
				break
			}
		}
	}
	if opts.IncludeSessions {
		for _, k := range []string{"sessions/session.json", "sessions/mal_session.json"} {
			lb, ok := local.Sessions[k]
			if hashIfPresent(lb, ok) != base.ItemHashes[k] {
				drifted = true
				break
			}
		}
	}
	if drifted {
		return "há alterações locais não sincronizadas; execute `anicli sync` para mesclar ou `anicli sync pull --force` para sobrescrever"
	}
	return ""
}

func hasCustomPortableDiff(localS, remoteS *PortableSettings) bool {
	if localS == nil {
		return false
	}
	def := ToPortableSettings(config.DefaultSettings())
	defMap, err1 := canonicalFieldMapMust(def)
	locMap, err2 := canonicalFieldMapMust(*localS)
	if err1 != nil || err2 != nil {
		return true
	}
	var remMap map[string]json.RawMessage
	if remoteS != nil {
		remMap, _ = canonicalFieldMapMust(*remoteS)
	}
	for k, lv := range locMap {
		dv := defMap[k]
		if bytes.Equal(compactJSON(lv), compactJSON(dv)) {
			continue
		}
		// Allow initial remote connection/password bootstrap values that match remote (or default_remote/sync_remote/default_password).
		if k == "default_remote" || k == "extra_remotes" || k == "sync_remote" || k == "default_password" {
			if remMap == nil || bytes.Equal(compactJSON(lv), compactJSON(remMap[k])) {
				continue
			}
		}
		if remMap != nil && bytes.Equal(compactJSON(lv), compactJSON(remMap[k])) {
			continue
		}
		return true
	}
	return false
}

func canonicalFieldMapMust(p PortableSettings) (map[string]json.RawMessage, error) {
	raw, err := p.MarshalCanonical()
	if err != nil {
		return nil, err
	}
	return canonicalFieldMap(raw)
}

func bundlesEqualScopes(opts Options, a, b Bundle) bool {
	if opts.IncludeSettings && !bytes.Equal(a.SettingsRaw, b.SettingsRaw) {
		return false
	}
	if opts.IncludeLists && !byteMapsEqual(a.Lists, b.Lists) {
		return false
	}
	if opts.IncludeSessions && !byteMapsEqual(a.Sessions, b.Sessions) {
		return false
	}
	return true
}

func bundlesEqualForUpload(up Bundle, remote *Bundle) bool {
	if remote == nil {
		return false
	}
	if !bytes.Equal(up.SettingsRaw, remote.SettingsRaw) {
		return false
	}
	if !byteMapsEqual(up.Lists, remote.Lists) {
		return false
	}
	return byteMapsEqual(up.Sessions, remote.Sessions) && bytes.Equal(up.Watched, remote.Watched)
}

func byteMapsEqual(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !bytes.Equal(va, vb) {
			return false
		}
	}
	return true
}

func collectLocalBundle(settings config.Settings) (Bundle, time.Time, error) {
	var settingsMod time.Time
	if info, err := os.Stat(config.SettingsPath()); err == nil {
		settingsMod = info.ModTime().UTC()
	}
	portable := ToPortableSettings(settings)
	setRaw, err := portable.MarshalCanonical()
	if err != nil {
		return Bundle{}, settingsMod, err
	}

	b := Bundle{
		Settings:    &portable,
		SettingsRaw: setRaw,
		Lists:       make(map[string][]byte),
		Sessions:    make(map[string][]byte),
	}

	// What can't be read isn't gone: taken for deleted, it would be deleted on
	// the other devices too.
	read := func(p string) ([]byte, error) {
		raw, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return raw, err
	}
	listsDir := config.ListsDir()
	entries, err := os.ReadDir(listsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Bundle{}, settingsMod, fmt.Errorf("ler as listas: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !isSafeListFilename(e.Name()) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(listsDir, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted just now
		}
		if err != nil {
			return Bundle{}, settingsMod, fmt.Errorf("ler a lista %s: %w", e.Name(), err)
		}
		b.Lists["lists/"+e.Name()] = normalizeTextBytes(raw)
	}

	for key, p := range map[string]string{"sessions/session.json": config.SessionPath(), "sessions/mal_session.json": config.MALSessionPath()} {
		raw, err := read(p)
		if err != nil {
			return Bundle{}, settingsMod, fmt.Errorf("ler a sessão: %w", err)
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			b.Sessions[key] = normalizeJSONOrRaw(raw)
		}
	}
	if b.Watched, err = watch.Open().Export(); err != nil {
		return Bundle{}, settingsMod, fmt.Errorf("ler o que foi assistido: %w", err)
	}
	return b, settingsMod, nil
}

func applyLocalPlan(opts Options, currentSettings config.Settings, plan plannedExecution) error {
	if opts.IncludeSettings && plan.finalSettings != nil {
		updated := ApplyPortableSettings(currentSettings, *plan.finalSettings)
		if err := config.Save(updated); err != nil {
			return fmt.Errorf("salvar configurações sincronizadas: %w", err)
		}
	}
	if opts.IncludeLists {
		listsDir := config.ListsDir()
		for _, k := range plan.deletedLists {
			base := path.Base(k)
			if isSafeListFilename(base) {
				if err := os.Remove(filepath.Join(listsDir, base)); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remover lista local %s: %w", base, err)
				}
			}
		}
		for k, data := range plan.finalLists {
			base := path.Base(k)
			if !isSafeListFilename(base) {
				continue
			}
			target := filepath.Join(listsDir, base)
			if existing, err := os.ReadFile(target); err == nil && bytes.Equal(normalizeTextBytes(existing), data) {
				continue
			}
			if err := config.WriteFileSecure(target, data); err != nil {
				return fmt.Errorf("gravar lista sincronizada %s: %w", base, err)
			}
		}
	}
	if opts.IncludeSessions {
		for _, k := range plan.deletedSessions {
			if p := sessionDiskPath(k); p != "" {
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remover sessão local %s: %w", k, err)
				}
			}
		}
		for k, data := range plan.finalSessions {
			p := sessionDiskPath(k)
			if p == "" {
				continue
			}
			if existing, err := os.ReadFile(p); err == nil && bytes.Equal(normalizeJSONOrRaw(existing), data) {
				continue
			}
			if err := config.WriteFileSecure(p, data); err != nil {
				return fmt.Errorf("gravar sessão sincronizada %s: %w", k, err)
			}
		}
	}
	if opts.IncludeWatched && len(plan.finalWatched) > 0 {
		// Added to what is there by now: a player may have written meanwhile.
		if err := watch.Open().Import(plan.finalWatched); err != nil {
			return fmt.Errorf("gravar o que foi assistido: %w", err)
		}
	}
	return nil
}

func sessionDiskPath(key string) string {
	switch key {
	case "sessions/session.json":
		return config.SessionPath()
	case "sessions/mal_session.json":
		return config.MALSessionPath()
	default:
		return ""
	}
}

// loadSyncState gives what the last sync left. Without it, one that can't be
// read included, nothing counts as deleted.
func loadSyncState() SyncState {
	var st SyncState
	if raw, err := os.ReadFile(config.SyncStatePath()); err != nil || json.Unmarshal(raw, &st) != nil {
		st = SyncState{Version: bundleVersion}
	}
	if st.ItemHashes == nil {
		st.ItemHashes = make(map[string]string)
	}
	return st
}

func saveSyncState(st SyncState) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return config.WriteFileSecure(config.SyncStatePath(), raw)
}

func buildNextSyncState(remoteTarget string, opts Options, prev SyncState, plan plannedExecution) SyncState {
	hashes := make(map[string]string)
	if prev.RemoteTarget == remoteTarget {
		for k, v := range prev.ItemHashes {
			hashes[k] = v
		}
	}
	baseSet := prev.BaseSettings
	if opts.IncludeSettings && len(plan.finalSetRaw) > 0 {
		hashes["settings"] = sha256Hex(plan.finalSetRaw)
		baseSet = json.RawMessage(append([]byte(nil), plan.finalSetRaw...))
	}
	if opts.IncludeLists {
		for k := range hashes {
			if strings.HasPrefix(k, "lists/") {
				delete(hashes, k)
			}
		}
		for k, v := range plan.finalLists {
			hashes[k] = sha256Hex(v)
		}
	}
	if opts.IncludeSessions {
		for _, k := range []string{"sessions/session.json", "sessions/mal_session.json"} {
			delete(hashes, k)
			if v, ok := plan.finalSessions[k]; ok {
				hashes[k] = sha256Hex(v)
			}
		}
	}
	next := SyncState{
		Version:      bundleVersion,
		RemoteTarget: remoteTarget,
		LastSyncAt:   time.Now().UTC().Truncate(time.Second),
		BaseSettings: baseSet,
		ItemHashes:   hashes,
		Watched:      prev.Watched,
	}
	if opts.IncludeWatched {
		next.Watched = sha256Hex(plan.finalWatched)
	}
	if opts.automatic {
		next.Without = prev.Without
	} else {
		next.Without = opts.without()
	}
	return next
}

// without lists what opts leaves out.
func (s Options) without() (out []ItemKind) {
	for _, k := range []struct {
		kind ItemKind
		in   bool
	}{{KindSettings, s.IncludeSettings}, {KindList, s.IncludeLists}, {KindSession, s.IncludeSessions}, {KindWatched, s.IncludeWatched}} {
		if !k.in {
			out = append(out, k.kind)
		}
	}
	return out
}

// effectivePassword is the one used when none is given.
func effectivePassword(s config.Settings) string {
	return cmp.Or(os.Getenv(config.EnvPasswordVar), s.DefaultPassword)
}

func mergeListBytes(localData, remoteData []byte) ([]byte, int, error) {
	locItems, err := lists.ParseBytes(localData)
	if err != nil {
		return nil, 0, err
	}
	remItems, err := lists.ParseBytes(remoteData)
	if err != nil {
		return nil, 0, err
	}
	combined := make([]string, 0, len(locItems)+len(remItems))
	combined = append(combined, locItems...)
	combined = append(combined, remItems...)
	formatted, count := lists.FormatBytes(combined)
	return formatted, count, nil
}

func extractExpiresAt(raw []byte) int64 {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return 0
	}
	v, ok := m["expires_at"]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed
	default:
		return 0
	}
}

func sanitizeBundleEntryName(raw string) (string, bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	norm = path.Clean(strings.TrimLeft(norm, "/"))
	if norm == "" || norm == "." || norm == ".." || strings.HasPrefix(norm, "../") {
		return "", false
	}
	return norm, true
}

func isSafeListFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	if strings.ContainsAny(name, "/\\") {
		return false
	}
	return true
}

func normalizeTextBytes(raw []byte) []byte {
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	s = strings.TrimRight(s, "\r\n")
	if s == "" {
		return []byte{}
	}
	return []byte(s + "\n")
}

func normalizeJSONOrRaw(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	canon, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return raw
	}
	return append(canon, '\n')
}

func md5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hashIfPresent(b []byte, ok bool) string {
	if !ok {
		return ""
	}
	return sha256Hex(b)
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func collectAllKeys(baseHashes map[string]string, prefix string, m1, m2 map[string][]byte) []string {
	seen := make(map[string]struct{})
	for k := range baseHashes {
		if strings.HasPrefix(k, prefix) {
			seen[k] = struct{}{}
		}
	}
	for k := range m1 {
		if strings.HasPrefix(k, prefix) {
			seen[k] = struct{}{}
		}
	}
	for k := range m2 {
		if strings.HasPrefix(k, prefix) {
			seen[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func remoteLists(remote *Bundle) map[string][]byte {
	if remote == nil {
		return nil
	}
	return remote.Lists
}

func remoteHostOrTS(remote *Bundle) string {
	if remote != nil {
		if h := paths.SafeName(remote.Meta.Host); h != "" {
			return h
		}
		if !remote.Meta.UpdatedAt.IsZero() {
			return remote.Meta.UpdatedAt.UTC().Format("20060102-150405")
		}
	}
	return time.Now().UTC().Format("20060102-150405")
}

func conflictListKey(key, suffix string) string {
	base := path.Base(key)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if suffix == "" {
		suffix = time.Now().UTC().Format("20060102-150405")
	}
	return fmt.Sprintf("lists/%s.conflict-%s%s", stem, suffix, ext)
}

func settingsActionDetail(act ActionKind, conf int) string {
	if conf > 0 {
		return fmt.Sprintf("%d conflito(s) resolvido(s)", conf)
	}
	switch act {
	case ActionMerge:
		return "campos mesclados"
	default:
		return ""
	}
}
