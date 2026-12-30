package nyaa

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

const (
	defaultMagnetMetaTimeout = 45 * time.Second
	defaultStreamReadahead   = 32 << 20 // 32 MiB sequential readahead for BitTorrent->tar streaming

	// Router/conntrack-safe defaults: keep TCP throughput high while avoiding UDP/NAT exhaustion.
	defaultEstablishedConnsPerTorrent = 45
	defaultHalfOpenConnsPerTorrent    = 15
	defaultTotalHalfOpenConns         = 25
	defaultTorrentPeersHighWater      = 200
	defaultDialTimeout                = 6 * time.Second
	defaultMinDialTimeout             = 2 * time.Second
	defaultDialRateLimit              = 8
	defaultDialRateBurst              = 4
	defaultDHTRateLimit               = 20
	defaultDHTRateBurst               = 5
)

type GroupedTarget struct {
	Source        string
	SelectPaths   []string
	DestOverride  string
	DestOverrides map[string]string
}

// GroupTargets deduplicates parsed Nyaa targets by NyaaSource while preserving
// order and combining per-file/subfolder selections (empty means whole torrent).
func GroupTargets(raws []paths.ParsedTarget) []GroupedTarget {
	order := make([]string, 0, len(raws))
	bySrc := make(map[string]*GroupedTarget, len(raws))
	for _, r := range raws {
		src := strings.TrimSpace(r.NyaaSource)
		if src == "" {
			continue
		}
		g, ok := bySrc[src]
		if !ok {
			g = &GroupedTarget{Source: src}
			bySrc[src] = g
			order = append(order, src)
		}
		inner := strings.Trim(strings.ReplaceAll(r.InnerPath, "\\", "/"), "/")
		destOvr := paths.CleanDestOverride(r.DestOverride)
		if inner == "" {
			g.SelectPaths = nil
			if destOvr != "" {
				g.DestOverride = destOvr
			}
			continue
		}
		if destOvr != "" {
			if g.DestOverrides == nil {
				g.DestOverrides = make(map[string]string)
			}
			g.DestOverrides[inner] = destOvr
		}
		if len(g.SelectPaths) == 0 && seenWholeTorrent(raws, src) {
			continue
		}
		g.SelectPaths = append(g.SelectPaths, inner)
	}
	out := make([]GroupedTarget, 0, len(order))
	for _, src := range order {
		out = append(out, *bySrc[src])
	}
	return out
}

// mergeGroupSelections folds b's file selection and destination overrides
// into a, for two groups that turned out to name the same torrent. As in
// GroupTargets, a whole-torrent selection (empty SelectPaths) on either side
// wins; a's overrides win over b's.
func mergeGroupSelections(a, b GroupedTarget) GroupedTarget {
	out := a
	if len(a.SelectPaths) == 0 || len(b.SelectPaths) == 0 {
		out.SelectPaths = nil
	} else {
		out.SelectPaths = slices.Clone(a.SelectPaths)
		for _, p := range b.SelectPaths {
			if !slices.Contains(out.SelectPaths, p) {
				out.SelectPaths = append(out.SelectPaths, p)
			}
		}
	}
	if out.DestOverride == "" {
		out.DestOverride = b.DestOverride
	}
	if len(b.DestOverrides) > 0 {
		merged := make(map[string]string, len(a.DestOverrides)+len(b.DestOverrides))
		maps.Copy(merged, b.DestOverrides)
		maps.Copy(merged, a.DestOverrides)
		out.DestOverrides = merged
	}
	return out
}

func seenWholeTorrent(raws []paths.ParsedTarget, src string) bool {
	for _, r := range raws {
		if strings.TrimSpace(r.NyaaSource) == src && strings.TrimSpace(r.InnerPath) == "" {
			return true
		}
	}
	return false
}

type SessionOptions struct {
	ListenPort      int                // 0 = ephemeral OS port (default)
	SeedRatio       float64            // 0 = no post-completion seeding; >0 target ratio; <0 continuous until cancelled
	DisableTrackers bool               // useful for isolated offline tests
	DisableDHT      bool               // forces DHT off even if EnableDHT is true (e.g. isolated offline tests)
	EnableDHT       bool               // enables passive rate-limited DHT (used only for trackerless magnets/torrents)
	EnableUTP       bool               // enables uTP over UDP (off by default to prevent NAT/conntrack exhaustion)
	ExtraPeers      []torrent.PeerInfo // optional direct peers (e.g. unit tests)
	// Resumable keeps each torrent's data in <stageDir>/<infohash> across
	// sessions, so a later download of the same torrent resumes (stage.go).
	Resumable bool
}

// Session manages an embedded quiet anacrolix/torrent Client tied to one temp stage dir.
type Session struct {
	Client    *torrent.Client
	Storage   storage.ClientImplCloser
	StageDir  string
	SeedRatio float64
	closedMu  sync.Mutex
	closed    bool

	// failCtx is cancelled, with the error as its cause, the first time a
	// torrent of the session cannot write to the stage dir.
	failCtx    context.Context
	setFailure context.CancelCauseFunc

	stage   *stageDirs
	layouts *layoutCache
	known   *knownPeers
	skips   *skips
}

// watchStorage makes a failed write on t (disk full, name too long, no
// permission) stop t and fail the session. Left alone, anacrolix only stops
// requesting data and logs to the silenced logger, so downloads, streams and
// players would wait forever for pieces that can never be stored.
func (s *Session) watchStorage(t *torrent.Torrent) {
	t.SetOnWriteChunkError(func(err error) {
		// anacrolix calls this in its own goroutine, without the client lock.
		t.DisallowDataDownload()
		s.failStorage(i18n.Errorf("couldn't write the torrent's data: %w", err))
	})
}

func (s *Session) failStorage(err error) {
	s.setFailure(err) // only the first error is kept
}

// roomDir is the folder to name when what the session stores doesn't fit: a
// resumable stage is in the destination, on the same disk.
func (s *Session) roomDir() string {
	if s.stage != nil && s.stage.resumable {
		return filepath.Dir(s.StageDir)
	}
	return s.StageDir
}

// StorageErr returns the first stage write error of the session, or nil.
func (s *Session) StorageErr() error {
	if s == nil || s.failCtx == nil || s.failCtx.Err() == nil {
		return nil
	}
	return context.Cause(s.failCtx)
}

// readContext derives the context of a torrent reader: it also ends when the
// session fails to store data, so a Read blocked on a piece returns. stop
// releases it.
func (s *Session) readContext(parent context.Context) (ctx context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(parent)
	stopAfter := context.AfterFunc(s.failCtx, func() { cancel(context.Cause(s.failCtx)) })
	return ctx, func() {
		stopAfter()
		cancel(nil)
	}
}

// sessionReader is a torrent reader whose failed reads report why the session
// can't store data, if that is so, rather than a bare context cancellation.
type sessionReader struct {
	torrent.Reader
	why       func() error // the session's StorageErr, or one that knows more
	stop      func()
	onClose   func()
	closeOnce sync.Once
}

func (r *sessionReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		if why := r.why(); why != nil {
			return n, why
		}
	}
	return n, err
}

func (r *sessionReader) Close() error {
	err := r.Reader.Close()
	r.closeOnce.Do(func() {
		r.stop()
		if r.onClose != nil {
			r.onClose()
		}
	})
	return err
}

// newSessionReader opens a reader on f that ends with the session's storage
// error if the session fails while it waits for data.
func (s *Session) newSessionReader(ctx context.Context, f *torrent.File) *sessionReader {
	rctx, stop := s.readContext(ctx)
	r := f.NewReader()
	r.SetContext(rctx)
	return &sessionReader{Reader: r, why: s.StorageErr, stop: stop}
}

func selectedBytes(selections []loadedTorrentSelection) int64 {
	var total int64
	for _, sel := range selections {
		for _, f := range sel.selectedFiles {
			total += f.Length()
		}
	}
	return total
}

func silentSlogLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// BuildClientConfig builds a router-friendly, high-throughput BitTorrent client
// configuration. uTP and DHT stay disabled unless explicitly needed so canceled
// downloads/streams do not leave congested NAT/UDP conntrack state behind.
func BuildClientConfig(stor storage.ClientImpl, opts SessionOptions) *torrent.ClientConfig {
	useDHT := opts.EnableDHT && !opts.DisableDHT
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenPort = opts.ListenPort
	cfg.NoDefaultPortForwarding = true
	cfg.Seed = opts.SeedRatio != 0
	cfg.NoUpload = false
	cfg.DisableTrackers = opts.DisableTrackers
	cfg.DisableUTP = !opts.EnableUTP
	cfg.NoDHT = !useDHT
	cfg.PeriodicallyAnnounceTorrentsToDht = useDHT && opts.SeedRatio != 0
	if useDHT {
		cfg.ConfigureAnacrolixDhtServer = func(sc *dht.ServerConfig) {
			sc.Passive = true
			sc.SendLimiter = rate.NewLimiter(defaultDHTRateLimit, defaultDHTRateBurst)
		}
	}
	cfg.DisableAcceptRateLimiting = false
	cfg.Slogger = silentSlogLogger()
	cfg.DefaultStorage = stor
	cfg.EstablishedConnsPerTorrent = defaultEstablishedConnsPerTorrent
	cfg.HalfOpenConnsPerTorrent = defaultHalfOpenConnsPerTorrent
	cfg.TotalHalfOpenConns = defaultTotalHalfOpenConns
	cfg.TorrentPeersHighWater = defaultTorrentPeersHighWater
	cfg.NominalDialTimeout = defaultDialTimeout
	cfg.MinDialTimeout = defaultMinDialTimeout
	cfg.FailedAnnounceMinInterval = 2 * time.Minute
	cfg.DialRateLimiter = rate.NewLimiter(defaultDialRateLimit, defaultDialRateBurst)
	cfg.MaxPendingIncomingHandshakes = 32
	cfg.MaxPendingIncomingHandshakesPerIp = 4
	return cfg
}

// heldCompletion remembers which pieces are complete, also after the storage
// is closed. anacrolix lets go of the storage before it notes a piece that it
// has just checked, and panics, which ends the program, if a session closed in
// that moment has made it forget the others.
type heldCompletion struct {
	storage.PieceCompletion
	storage.PieceCompletionGetRanger
}

func newHeldCompletion() heldCompletion {
	m := storage.NewMapPieceCompletion()
	return heldCompletion{m, m.(storage.PieceCompletionGetRanger)}
}

func (heldCompletion) Close() error     { return nil }
func (heldCompletion) Persistent() bool { return false }

var fileStorage = storage.NewFileOpts // tests replace it

// NoSwarms keeps sessions that would look for peers on the network from
// starting. Tests set it, as what they make up is nobody else's business.
var NoSwarms bool

func NewSession(stageDir string, opts SessionOptions) (*Session, error) {
	if NoSwarms && !(opts.DisableTrackers && opts.DisableDHT) {
		return nil, i18n.Error("no torrent network here")
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return nil, i18n.Errorf("create temporary torrent folder: %w", err)
	}
	slogSilent := silentSlogLogger()
	stage := newStageDirs(stageDir, opts.Resumable)
	layouts := &layoutCache{}
	stor := dropStorage{fileStorage(storage.NewFileClientOpts{
		ClientBaseDir: stageDir,
		DisableMmap:   true,
		// Without this, anacrolix makes each finished file read-only (0444)
		// when it renames it from its .part file, and the placed files keep
		// that mode.
		KeepFileModes:   true,
		PieceCompletion: newHeldCompletion(),
		Logger:          slogSilent,
		TorrentDirMaker: func(base string, info *metainfo.Info, ih metainfo.Hash) string {
			return stage.torrentDir(ih)
		},
		// Every file's path comes from the torrent's layout, so long or
		// odd names that SafeName makes equal stay apart (layout.go).
		FilePathMaker: func(fopts storage.FilePathMakerOpts) string {
			if fopts.Info == nil || fopts.File == nil {
				return "torrent.data"
			}
			segs := layouts.get(fopts.Info).segments(fopts.File.TorrentOffset, fopts.File.Length, fopts.File.BestPath())
			if len(segs) == 0 {
				return "torrent.data"
			}
			return filepath.Join(segs...)
		},
	})}

	cfg := BuildClientConfig(stor, opts)
	cfg.DialForPeerConns = opts.EnableUTP // which has dialers of its own (dial.go)
	known, skips := newKnownPeers(cfg), newSkips(cfg)

	cl, err := torrent.NewClient(cfg)
	if err != nil {
		_ = stor.Close()
		stage.release(false, true)
		return nil, i18n.Errorf("start BitTorrent client: %w", err)
	}
	if !cfg.DialForPeerConns {
		for _, d := range peerDialers() {
			cl.AddDialer(d)
		}
	}
	failCtx, setFailure := context.WithCancelCause(context.Background())
	return &Session{
		Client:     cl,
		Storage:    stor,
		StageDir:   stageDir,
		SeedRatio:  opts.SeedRatio,
		failCtx:    failCtx,
		setFailure: setFailure,
		stage:      stage,
		layouts:    layouts,
		known:      known,
		skips:      skips,
	}, nil
}

// PeerInfo is where others on this computer reach s, for tests. anacrolix calls
// 0.0.0.0, where it listens, twice, and hangs up on one of them: when it is
// called itself, it takes that for an attack and refuses all that follow.
func (s *Session) PeerInfo() []torrent.PeerInfo {
	return []torrent.PeerInfo{{Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: s.Client.LocalPort()}}}
}

// Close ends the session. removeStage deletes its stage: pass it once the
// job is done with the data. Without it, the stage stays on disk.
func (s *Session) Close(removeStage bool) {
	s.close(removeStage, !removeStage)
}

// Abort ends the session after a failure or a cancel. A resumable stage keeps
// what it downloaded for the next run; a temporary stage is deleted.
func (s *Session) Abort() {
	s.close(false, false)
}

func (s *Session) close(finished, keepTemp bool) {
	if s == nil {
		return
	}
	s.closedMu.Lock()
	if s.closed {
		s.closedMu.Unlock()
		return
	}
	s.closed = true
	s.closedMu.Unlock()

	if s.Client != nil {
		for _, t := range s.Client.Torrents() {
			t.Drop()
		}
		_ = s.Client.Close()
	}
	if s.Storage != nil {
		_ = s.Storage.Close()
	}
	if s.stage != nil {
		s.stage.release(finished, keepTemp)
	} else if finished && s.StageDir != "" {
		removeStageDir(s.StageDir)
	}
}

func removeStageDir(stageDir string) {
	if stageDir == "" {
		return
	}
	_ = os.RemoveAll(stageDir)
	parent := filepath.Dir(stageDir)
	if filepath.Base(parent) == ".anicli-torrents" {
		_ = os.Remove(parent)
	}
}

// LocalDiskPath returns the exact path on disk where storage placed file f.
func (s *Session) LocalDiskPath(t *torrent.Torrent, f *torrent.File) string {
	dir := ""
	if s.stage != nil {
		dir, _ = s.stage.lookup(t.InfoHash())
	}
	if dir == "" {
		dir = filepath.Join(s.StageDir, t.InfoHash().HexString())
	}
	segs := s.layouts.get(t.Info()).fileSegments(fileOf(f))
	if len(segs) == 0 {
		return filepath.Join(dir, "torrent.data")
	}
	return filepath.Join(append([]string{dir}, segs...)...)
}

func metaInfoHasTrackers(mi *metainfo.MetaInfo) bool {
	if mi == nil {
		return false
	}
	if strings.TrimSpace(mi.Announce) != "" {
		return true
	}
	for _, tier := range mi.AnnounceList {
		for _, tr := range tier {
			if strings.TrimSpace(tr) != "" {
				return true
			}
		}
	}
	return false
}

func magnetNeedsDHT(magnetURI string) bool {
	m, err := metainfo.ParseMagnetUri(magnetURI)
	if err != nil {
		return true
	}
	return len(m.Trackers) == 0
}

func fetchMagnetMetaViaSwarm(ctx context.Context, magnetURI, titleHint, rawSource string, timeout time.Duration) (TorrentMeta, error) {
	if timeout <= 0 {
		timeout = defaultMagnetMetaTimeout
	}
	spec, err := torrent.TorrentSpecFromMagnetUri(magnetURI)
	if err != nil {
		return TorrentMeta{}, i18n.Errorf("invalid magnet: %w", err)
	}
	tmpDir, err := os.MkdirTemp("", "anicli-nyaa-meta-")
	if err != nil {
		return TorrentMeta{}, err
	}
	sess, err := NewSession(tmpDir, SessionOptions{
		EnableDHT: magnetNeedsDHT(magnetURI),
	})
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return TorrentMeta{}, err
	}
	defer sess.Close(true)

	t, _, err := sess.Client.AddTorrentSpec(spec)
	if err != nil {
		return TorrentMeta{}, i18n.Errorf("invalid magnet: %w", err)
	}

	mctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case <-t.GotInfo():
	case <-mctx.Done():
		if ctx.Err() != nil {
			return TorrentMeta{}, ctx.Err()
		}
		if titleHint != "" {
			return TorrentMeta{}, i18n.Errorf("timed out fetching the metadata of %q", titleHint)
		}
		return TorrentMeta{}, i18n.Errorf("timed out getting the magnet's metadata (no active peers)")
	}

	info := t.Info()
	meta := metaFromParsedInfo(info, t.InfoHash().HexString(), magnetURI, rawSource, "")
	// With the .torrent bytes the engine adds the torrent at once instead of
	// asking the swarm for the metadata again; the cache serves later runs.
	meta.TorrentData = rememberSwarmMeta(t)
	return meta, nil
}

type BuildOptions struct {
	Client        *anitsu.Client
	BaseURL       string
	HTTPClient    *http.Client
	Catalog       []catalog.Entry
	IncludeCovers bool
	IncludeOST    bool
	OSTFormat     string // see transfer.PlanExtrasOptions
	ContainerName string // optional override (used for AnimeRoot when given cleanly without .tar.enc)
	Reencode      transfer.ReencodeOptions
	TempDir       string
	StageFirst    bool
	SeedRatio     float64
	ExtraPeers    []torrent.PeerInfo
	DisableNet    bool // disables DHT/trackers (e.g. local peer tests)
	Tracker       *transfer.Tracker
	// SkipFile, for downloads, reports whether a selected file is already at
	// its destination (its RelPath and Size are set). Such a file is neither
	// downloaded nor placed. nil downloads every file (--force).
	SkipFile func(item paths.PlannedItem) bool
	// Has, for downloads, reports whether there is any file at an item's
	// destination. Releases go on in the folder that they are in already.
	Has func(item paths.PlannedItem) bool
	// Also is what the job brings to the same disk besides the torrents, for
	// downloads. If all of it doesn't fit, nothing is fetched, or with
	// WhatFits only the files that do.
	Also     int64
	WhatFits bool

	taken bool // it is brought or sent, so SeaDex is asked what to know of it
}

type PreparedTorrentPlan struct {
	Plan           paths.Plan
	AnimeRoot      string
	Session        *Session
	Torrents       []*torrent.Torrent
	SelectedBytes  int64
	MoveReadyPaths map[string]string // item.RelPath -> local disk staged file for O(1) move when it isn't re-encoded
	// Skipped lists the selected files left out because they are already at
	// their destination (BuildOptions.SkipFile).
	Skipped          []paths.PlannedItem
	LeftOut          int64 // bytes of the files that didn't fit (BuildOptions.WhatFits)
	waitSeedAndClose func(ctx context.Context) error
}

func (p *PreparedTorrentPlan) FinishAndCleanup(ctx context.Context, tracker *transfer.Tracker) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if p.waitSeedAndClose != nil {
		return p.waitSeedAndClose(ctx)
	}
	if p.Session != nil {
		p.Session.Close(true)
	}
	return nil
}

type loadedTorrentSelection struct {
	group           GroupedTarget
	meta            TorrentMeta
	torrent         *torrent.Torrent
	selectedFiles   []*torrent.File
	selectedEntries []FileEntry
	animeRoot       string
	matchedCat      *catalog.Entry
	layout          *torrentLayout
	deband          bool // the player should smooth its gradients: its folder says so
}

type resolvedGroupInput struct {
	group    GroupedTarget
	spec     SourceSpec
	meta     TorrentMeta
	mi       *metainfo.MetaInfo
	needsDHT bool
}

// resolveGroupInputs fetches HTTP/local .torrent metadata before creating a
// BitTorrent session so canceled requests never allocate sockets and DHT is only
// turned on if any target lacks trackers.
func resolveGroupInputs(
	ctx context.Context,
	groups []GroupedTarget,
	opts BuildOptions,
) ([]resolvedGroupInput, bool, error) {
	if opts.Tracker != nil {
		opts.Tracker.SetStage(transfer.StageScanning, i18n.F("Getting the metadata of %d torrent(s)...", len(groups)))
	}
	out := make([]resolvedGroupInput, 0, len(groups))
	needsDHT := false

	for _, grp := range groups {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		spec, serr := ParseSource(grp.Source, opts.BaseURL)
		if serr != nil {
			return nil, false, serr
		}
		entry := resolvedGroupInput{
			group: grp,
			spec:  spec,
		}
		if spec.Kind != SourceMagnet {
			fetched, ferr := FetchTorrentMeta(ctx, grp.Source, MetaOptions{
				BaseURL:    opts.BaseURL,
				HTTPClient: opts.HTTPClient,
			})
			if ferr != nil {
				return nil, false, ferr
			}
			entry.meta = fetched
			if len(fetched.TorrentData) > 0 {
				mi, merr := metainfo.Load(bytes.NewReader(fetched.TorrentData))
				if merr != nil {
					return nil, false, merr
				}
				entry.mi = mi
				entry.needsDHT = !metaInfoHasTrackers(mi)
			} else if fetched.Magnet != "" {
				entry.needsDHT = magnetNeedsDHT(fetched.Magnet)
			}
		} else if m, mi, known := knownMagnet(spec, grp.Source); known {
			withMagnetTrackers(mi, spec.Magnet)
			entry.meta = m
			entry.mi = mi
			entry.needsDHT = !metaInfoHasTrackers(mi)
		} else {
			entry.needsDHT = magnetNeedsDHT(spec.Magnet)
		}
		if entry.needsDHT {
			needsDHT = true
		}
		out = append(out, entry)
	}
	return out, needsDHT, nil
}

func startSessionAndOpenGroups(
	ctx context.Context,
	stageDir string,
	resumable bool,
	groups []GroupedTarget,
	opts BuildOptions,
) (*Session, []loadedTorrentSelection, error) {
	discardStage := func() {
		if resumable {
			_ = os.Remove(stageDir) // shared with other runs: only when empty
			return
		}
		removeStageDir(stageDir)
	}
	resolved, needsDHT, err := resolveGroupInputs(ctx, groups, opts)
	if err != nil {
		discardStage()
		return nil, nil, err
	}
	enableDHT := !opts.DisableNet && needsDHT && len(opts.ExtraPeers) == 0
	sess, err := NewSession(stageDir, SessionOptions{
		SeedRatio:       opts.SeedRatio,
		DisableTrackers: opts.DisableNet,
		DisableDHT:      opts.DisableNet,
		EnableDHT:       enableDHT,
		ExtraPeers:      opts.ExtraPeers,
		Resumable:       resumable,
	})
	if err != nil {
		discardStage()
		return nil, nil, err
	}
	selections, err := openTorrentsForGroups(ctx, sess, resolved, opts)
	if err != nil {
		sess.Abort()
		return nil, nil, err
	}
	if traffic.MayTransfer(ctx) {
		sess.standBack(ctx)
	}
	go sess.callAgain(callEvery)
	return sess, selections, nil
}

// standBack has the session, that of the transfer of ctx, go slowly whenever
// players need the network, until it is closed. Its peers stay, and go on at
// once then.
func (s *Session) standBack(ctx context.Context) {
	const block = 16 << 10
	down, up := rate.NewLimiter(rate.Inf, block/4), rate.NewLimiter(rate.Inf, block)
	look := func() {
		if traffic.IsTransfer(ctx) && traffic.StandingBack() {
			down.SetLimit(rate.Limit(traffic.Little()))
			up.SetLimit(block)
		} else if down.Limit() != rate.Inf {
			down.SetLimit(rate.Inf)
			up.SetLimit(rate.Inf)
		}
	}
	look()
	for _, t := range s.Client.Torrents() {
		t.SetRateLimiters(down, up)
	}
	go func() {
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-s.Client.Closed():
				return
			case <-tick.C:
				look()
			}
		}
	}()
}

func openTorrentsForGroups(
	ctx context.Context,
	sess *Session,
	groups []resolvedGroupInput,
	opts BuildOptions,
) ([]loadedTorrentSelection, error) {
	type openedTorrent struct {
		group GroupedTarget
		meta  TorrentMeta
		t     *torrent.Torrent
	}
	opened := make([]openedTorrent, 0, len(groups))
	byTorrent := make(map[*torrent.Torrent]int, len(groups))

	for _, item := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		grp := item.group
		meta := item.meta
		var t *torrent.Torrent

		if item.mi != nil {
			var merr error
			t, merr = sess.Client.AddTorrent(item.mi)
			if merr != nil {
				return nil, merr
			}
		}
		if t == nil {
			mag := meta.Magnet
			if mag == "" {
				mag = item.spec.Magnet
			}
			var addErr error
			t, addErr = sess.Client.AddMagnet(mag)
			if addErr != nil {
				return nil, i18n.Errorf("add magnet %s: %w", grp.Source, addErr)
			}
			if len(opts.ExtraPeers) > 0 {
				t.AddPeers(opts.ExtraPeers)
			}
			mctx, cancel := context.WithTimeout(ctx, defaultMagnetMetaTimeout)
			select {
			case <-t.GotInfo():
				cancel()
			case <-mctx.Done():
				cancel()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, i18n.Errorf("timed out getting the metadata of %s", grp.Source)
			}
			if len(meta.Files) == 0 {
				meta = metaFromParsedInfo(t.Info(), t.InfoHash().HexString(), mag, grp.Source, meta.TorrentURL)
			}
			rememberSwarmMeta(t)
		} else if len(opts.ExtraPeers) > 0 {
			t.AddPeers(opts.ExtraPeers)
		}
		sess.watchStorage(t)

		if len(SelectMetaFiles(meta, grp.SelectPaths)) == 0 {
			return nil, i18n.Errorf("no matching file found in %q", meta.Title)
		}
		// One torrent can arrive through several sources: a Nyaa ID and its
		// magnet, a .torrent URL and a saved copy, a Nyaa release and its
		// AnimeTosho mirror. anacrolix returns the torrent it already has, so
		// fold the selection into the earlier group; selecting the same files
		// twice would place each of them twice.
		if prev, dup := byTorrent[t]; dup {
			opened[prev].group = mergeGroupSelections(opened[prev].group, grp)
			continue
		}
		byTorrent[t] = len(opened)
		opened = append(opened, openedTorrent{group: grp, meta: meta, t: t})
	}

	hashes := make([]string, len(opened))
	for i, item := range opened {
		hashes[i] = item.t.InfoHash().HexString()
	}
	deband := opts.toDeband(ctx, hashes)

	out := make([]loadedTorrentSelection, 0, len(opened))
	for i, item := range opened {
		grp, meta, t := item.group, item.meta, item.t

		// Ensure no pieces are requested until explicitly enabled per selected file.
		allFiles := t.Files()
		for _, f := range allFiles {
			f.SetPriority(torrent.PiecePriorityNone)
		}

		sel := selectionOf(grp, meta, len(opened) == 1, opts)
		sel.torrent, sel.layout, sel.deband = t, sess.layouts.get(t.Info()), deband[hashes[i]]
		for _, fe := range sel.selectedEntries {
			if fe.Index >= 0 && fe.Index < len(allFiles) {
				sel.selectedFiles = append(sel.selectedFiles, allFiles[fe.Index])
			}
		}
		out = append(out, sel)
	}
	return out, nil
}

func (opts BuildOptions) toDeband(ctx context.Context, hashes []string) map[string]bool {
	if !opts.taken {
		return nil
	}
	out, warning := ToDeband(ctx, hashes)
	if warning != "" && opts.Tracker != nil {
		opts.Tracker.Warn(warning)
	}
	return out
}

// ToDeband tells which torrents, by their hashes, SeaDex says to watch with the
// player's deband filter: their folders get a note (paths.Note). Without its
// answer they go without one, and the warning says so.
func ToDeband(ctx context.Context, hashes []string) (deband map[string]bool, warning string) {
	said, err := seadex.Torrents(ctx, hashes)
	if err != nil && ctx.Err() == nil {
		warning = i18n.T("SeaDex didn't answer: if the release needs the player's deband filter, its folder doesn't say so")
	}
	deband = make(map[string]bool)
	for h, s := range said {
		if s.Deband() {
			deband[h] = true
		}
	}
	return deband, warning
}

// selectionOf is what grp chooses of the torrent of meta, and the folder of
// the anime that it goes to. alone tells that no other torrent comes with it.
func selectionOf(grp GroupedTarget, meta TorrentMeta, alone bool, opts BuildOptions) loadedTorrentSelection {
	root := ""
	if alone {
		root = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(opts.ContainerName), ".enc"), ".tar")
		if strings.ContainsAny(root, "/\\") {
			root = ""
		}
	}
	files := make([]string, len(meta.Files)) // not only what was chosen: an episode of a series alone looks like a film
	for i, f := range meta.Files {
		files[i] = f.Path
	}
	animeRoot, matchedCat := ResolveAnimeRoot(meta.Title, root, files, opts.Catalog)
	return loadedTorrentSelection{
		group:           grp,
		meta:            meta,
		selectedEntries: SelectMetaFiles(meta, grp.SelectPaths),
		animeRoot:       animeRoot,
		matchedCat:      matchedCat,
	}
}

// PrepareDownload downloads selected Nyaa torrent files to a staging directory
// at full rarest-first swarm speed, attaches optional covers/OST, and returns a
// PreparedTorrentPlan whose items map directly onto disk paths.
//
// With baseDestOrTmp (and no opts.TempDir), the stage is resumable: each
// torrent's data stays in <baseDestOrTmp>/<infohash> when the download fails
// or is cancelled, and the next download of that torrent picks it up.
func PrepareDownload(ctx context.Context, groups []GroupedTarget, baseDestOrTmp string, opts BuildOptions) (*PreparedTorrentPlan, error) {
	if len(groups) == 0 {
		return &PreparedTorrentPlan{}, nil
	}
	stageDir := opts.TempDir
	resumable := false
	if stageDir == "" && baseDestOrTmp != "" {
		if err := os.MkdirAll(baseDestOrTmp, 0o755); err == nil {
			stageDir = baseDestOrTmp
			resumable = true
		}
	}
	if stageDir == "" {
		d, _, err := transfer.CreateReencodeTempDir(opts.Reencode, "anicli-nyaa-")
		if err != nil {
			return nil, err
		}
		stageDir = d
	}

	opts.taken = true
	sess, selections, err := startSessionAndOpenGroups(ctx, stageDir, resumable, groups, opts)
	if err != nil {
		return nil, err
	}
	settle(selections, opts.Has)
	selections, skipped := skipExistingFiles(selections, opts.SkipFile)
	if err := waitStageChecks(ctx, sess, selections, opts.Tracker); err != nil {
		sess.Abort()
		return nil, err
	}
	// All of them stay in the stage until the session closes.
	var leftOut int64
	need := bytesLeft(selections)
	if !opts.WhatFits {
		need += opts.Also
	}
	if err := transfer.CheckRoom(sess.roomDir(), need); err != nil {
		some := false
		if opts.WhatFits {
			selections, leftOut, some = whatFits(selections, transfer.RoomAt(sess.roomDir()))
		}
		if !some {
			sess.Abort()
			return nil, err
		}
	}

	if err := downloadSelectedSwarmFiles(ctx, sess, selections, skipped, opts.Tracker); err != nil {
		sess.Abort()
		return nil, err
	}

	plan, err := assembleStagedPlan(ctx, sess, selections, skipped, opts, true)
	if plan != nil {
		plan.LeftOut = leftOut
	}
	return plan, err
}

// whatFits keeps the files that fit in room, and tells what the others take
// and whether there are any left.
func whatFits(selections []loadedTorrentSelection, room transfer.Room) (kept []loadedTorrentSelection, leftOut int64, some bool) {
	type file struct{ sel, i int }
	var all []file
	for s, sel := range selections {
		sel.selectedFiles, sel.selectedEntries = nil, nil
		kept = append(kept, sel)
		for i := range selections[s].selectedFiles {
			all = append(all, file{s, i})
		}
	}
	fit, leftOut := transfer.WhatFits(all, room, func(f file) transfer.Writing {
		tf := selections[f.sel].selectedFiles[f.i]
		return transfer.Writing{Size: max(0, tf.Length()-tf.BytesCompleted())}
	})
	for _, f := range fit {
		k, from := &kept[f.sel], selections[f.sel]
		k.selectedFiles = append(k.selectedFiles, from.selectedFiles[f.i])
		if f.i < len(from.selectedEntries) {
			k.selectedEntries = append(k.selectedEntries, from.selectedEntries[f.i])
		}
	}
	return kept, leftOut, len(fit) > 0
}

// settle has releases go on where some of them is already, with the note on the
// folder or without it: see paths.Settled.
func settle(selections []loadedTorrentSelection, has func(paths.PlannedItem) bool) {
	if has == nil {
		return
	}
	for i := range selections {
		sel := &selections[i]
		if !sel.deband {
			continue
		}
		var items []paths.PlannedItem
		for at, f := range sel.selectedFiles {
			items = append(items, sel.item(fileOf(f), sel.entry(at)))
		}
		at := paths.Settled(items, func(p string) bool { return has(paths.PlannedItem{RelPath: p}) })
		sel.deband = slices.ContainsFunc(at, func(it paths.PlannedItem) bool { return it.Plain != "" })
	}
}

func (sel loadedTorrentSelection) entry(i int) (e FileEntry) {
	if i < len(sel.selectedEntries) {
		e = sel.selectedEntries[i]
	}
	return e
}

// item is a file of the torrent as it is planned: where it goes.
func (sel loadedTorrentSelection) item(f inTorrent, e FileEntry) paths.PlannedItem {
	rel, preserve := resolveNyaaSelectedRelPath(sel, f, e)
	it := paths.PlannedItem{RelPath: rel, PreserveRelPath: preserve, Size: f.length}
	switch {
	case !sel.deband:
	case preserve: // the user's own folders stay as they are
		_, dest := chosenDest(sel, f, e)
		folder, _, _ := strings.Cut(sel.layout.filePath(f), "/")
		segs := strings.Split(rel, "/")
		if at := strings.Count(paths.CleanDestOverride(dest), "/") + 1; at < len(segs)-1 && segs[at] == folder && paths.Note(folder) != folder {
			segs[at] = paths.Note(folder)
			it.RelPath, it.Plain = strings.Join(segs, "/"), rel
		}
	default:
		it.RelPath, it.Plain = NotedRelPath(sel.animeRoot, sel.layout.filePath(f)), rel
	}
	return it
}

// skipExistingFiles drops the selected files that skip reports as already at
// their destination, and returns them as plan items.
func skipExistingFiles(selections []loadedTorrentSelection, skip func(paths.PlannedItem) bool) ([]loadedTorrentSelection, []skippedFile) {
	if skip == nil {
		return selections, nil
	}
	var skipped []skippedFile
	out := make([]loadedTorrentSelection, 0, len(selections))
	for _, sel := range selections {
		kept := sel
		kept.selectedFiles = nil
		kept.selectedEntries = nil
		for idx, f := range sel.selectedFiles {
			entry := sel.entry(idx)
			item := sel.item(fileOf(f), entry)
			if skip(item) {
				skipped = append(skipped, skippedFile{item: item, sel: sel})
				continue
			}
			kept.selectedFiles = append(kept.selectedFiles, f)
			kept.selectedEntries = append(kept.selectedEntries, entry)
		}
		out = append(out, kept)
	}
	return out, skipped
}

// skippedFile is a selected file already at its destination.
type skippedFile struct {
	item paths.PlannedItem
	sel  loadedTorrentSelection
}

// waitStageChecks waits while anacrolix hashes data an earlier run left in
// the stage. Afterwards each file's BytesCompleted counts what is already
// there, so progress shows only what this run downloads and the space check
// knows what is still missing.
func waitStageChecks(ctx context.Context, sess *Session, selections []loadedTorrentSelection, tracker *transfer.Tracker) error {
	shown := false
	for {
		var pending, total int
		for _, sel := range selections {
			for _, run := range sel.torrent.PieceStateRuns() {
				total += run.Length
				if run.Checking || run.Marking { // it counts only once it is marked
					pending += run.Length
				}
			}
		}
		if pending == 0 {
			return nil
		}
		if tracker != nil {
			if !shown {
				tracker.SetStage(transfer.StageScanning, i18n.T("Checking the data of an earlier download..."))
				shown = true
			}
			tracker.SetActivity(i18n.F("checking %d of %d piece(s)", pending, total))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sess.failCtx.Done():
			return sess.StorageErr()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// bytesLeft sums what the selected files still need from the swarm.
func bytesLeft(selections []loadedTorrentSelection) int64 {
	var left int64
	for _, sel := range selections {
		for _, f := range sel.selectedFiles {
			if n := f.Length() - f.BytesCompleted(); n > 0 {
				left += n
			}
		}
	}
	return left
}

// PrepareStream prepares selected Nyaa torrent files for StreamToRemote:
//   - Direct sequential swarm mode (OpenStream) when !StageFirst && (!Reencode.Enabled || Reencode.HTTPInput)
//   - Pre-staged disk mode (LocalPath) when StageFirst || (Reencode.Enabled && !Reencode.HTTPInput)
func PrepareStream(ctx context.Context, groups []GroupedTarget, opts BuildOptions) (*PreparedTorrentPlan, error) {
	if len(groups) == 0 {
		return &PreparedTorrentPlan{}, nil
	}
	stageDir, _, err := transfer.CreateReencodeTempDir(opts.Reencode, "anicli-nyaa-stream-")
	if err != nil {
		return nil, err
	}
	opts.taken = true
	// Stream uploads always clean up ephemeral torrent stage once finished.
	sess, selections, err := startSessionAndOpenGroups(ctx, stageDir, false, groups, opts)
	if err != nil {
		return nil, err
	}

	stageFirst := opts.StageFirst || (opts.Reencode.Enabled && !opts.Reencode.HTTPInput)
	if stageFirst {
		// Every file stays in the stage until the upload ends.
		if err := transfer.CheckRoom(sess.StageDir, selectedBytes(selections)); err != nil {
			sess.Abort()
			return nil, err
		}
		if err := downloadSelectedSwarmFiles(ctx, sess, selections, nil, opts.Tracker); err != nil {
			sess.Abort()
			return nil, err
		}
		return assembleStagedPlan(ctx, sess, selections, nil, opts, false)
	}

	// Direct zero/minimal-copy sequential swarm stream mode!
	plan, err := buildDirectOpenStreamPlan(ctx, sess, selections, opts)
	if err != nil {
		sess.Abort()
		return nil, err
	}
	return plan, nil
}

func assembleStagedPlan(
	ctx context.Context,
	sess *Session,
	selections []loadedTorrentSelection,
	skipped []skippedFile,
	opts BuildOptions,
	allowSeed bool,
) (*PreparedTorrentPlan, error) {
	var allItems []paths.PlannedItem
	moveMap := make(map[string]string)
	var totalBytes int64
	animeRoots := make(map[string]*catalog.Entry)

	for _, sel := range selections {
		hasDefaultRoot := false
		for idx, f := range sel.selectedFiles {
			it := sel.item(fileOf(f), sel.entry(idx))
			if !it.PreserveRelPath {
				hasDefaultRoot = true
			}
			it.LocalPath = sess.LocalDiskPath(sel.torrent, f)
			totalBytes += it.Size
			allItems = append(allItems, it)
			moveMap[it.RelPath] = it.LocalPath
		}
		if hasDefaultRoot {
			if _, exists := animeRoots[sel.animeRoot]; !exists {
				animeRoots[sel.animeRoot] = sel.matchedCat
			}
		}
	}
	// Files already at their destination still belong to their anime: its
	// cover and OST are attached all the same.
	var skippedItems []paths.PlannedItem
	for _, sk := range skipped {
		skippedItems = append(skippedItems, sk.item)
		if !sk.item.PreserveRelPath {
			if _, exists := animeRoots[sk.sel.animeRoot]; !exists {
				animeRoots[sk.sel.animeRoot] = sk.sel.matchedCat
			}
		}
	}

	commonName := commonAnimeRootNameForItems(selections, append(append([]paths.PlannedItem(nil), allItems...), skippedItems...))
	plan := paths.Plan{
		CommonDirName: commonName,
		Items:         allItems,
	}
	paths.SortPlanned(plan.Items)
	plan = attachExtrasForSelections(ctx, plan, animeRoots, opts)
	if err := ctx.Err(); err != nil {
		sess.Abort()
		return nil, err
	}

	torrents := make([]*torrent.Torrent, 0, len(selections))
	for _, s := range selections {
		torrents = append(torrents, s.torrent)
	}

	prep := &PreparedTorrentPlan{
		Plan:           plan,
		AnimeRoot:      commonName,
		Session:        sess,
		Torrents:       torrents,
		SelectedBytes:  totalBytes,
		MoveReadyPaths: moveMap,
		Skipped:        skippedItems,
	}
	if allowSeed && sess.SeedRatio != 0 {
		prep.waitSeedAndClose = func(wctx context.Context) error {
			defer sess.Close(true)
			return waitTorrentSeedRatio(wctx, torrents, totalBytes, sess.SeedRatio, opts.Tracker)
		}
	} else {
		prep.waitSeedAndClose = func(context.Context) error {
			sess.Close(true)
			return nil
		}
	}
	return prep, nil
}

func buildDirectOpenStreamPlan(
	ctx context.Context,
	sess *Session,
	selections []loadedTorrentSelection,
	opts BuildOptions,
) (*PreparedTorrentPlan, error) {
	type fileStreamEntry struct {
		torrent *torrent.Torrent
		file    *torrent.File
		item    paths.PlannedItem
	}

	var streamOrder []fileStreamEntry
	var totalBytes int64
	animeRoots := make(map[string]*catalog.Entry)

	for _, sel := range selections {
		hasDefaultRoot := false
		for selIdx, f := range sel.selectedFiles {
			it := sel.item(fileOf(f), sel.entry(selIdx))
			if !it.PreserveRelPath {
				hasDefaultRoot = true
			}
			streamOrder = append(streamOrder, fileStreamEntry{torrent: sel.torrent, file: f, item: it})
			totalBytes += f.Length()
		}
		if hasDefaultRoot {
			if _, exists := animeRoots[sel.animeRoot]; !exists {
				animeRoots[sel.animeRoot] = sel.matchedCat
			}
		}
	}

	// The tar sends files in plan order (paths.SortPlanned), not in torrent
	// order. Fetch and warm them in the order they are sent, or the first
	// file sent can be the last one fetched.
	slices.SortStableFunc(streamOrder, func(a, b fileStreamEntry) int {
		return paths.ComparePlanned(paths.PlannedItem{RelPath: a.item.RelPath}, paths.PlannedItem{RelPath: b.item.RelPath})
	})

	// Without re-encoding, the tar reads each file once, in order, so a file
	// leaves the stage once sent: the stage holds the file being sent and the
	// next one, not the whole selection. Re-encoding through HTTP reads files
	// several times (probe, encode, then the tar), so they stay until the end.
	dropSent := !opts.Reencode.Enabled
	need := int64(0)
	for i, e := range streamOrder {
		left := e.file.Length() - e.file.BytesCompleted()
		if !dropSent {
			need += left
			continue
		}
		if i+1 < len(streamOrder) {
			next := streamOrder[i+1].file
			left += next.Length() - next.BytesCompleted()
		}
		need = max(need, left)
	}
	if err := transfer.CheckRoom(sess.StageDir, need); err != nil {
		return nil, err
	}

	allItems := make([]paths.PlannedItem, 0, len(streamOrder))
	for idx, entry := range streamOrder {
		captureIdx := idx
		e := entry
		var stage *paths.Stage
		if !dropSent {
			stage = &paths.Stage{Dir: sess.StageDir, Have: e.file.BytesCompleted}
		}
		allItems = append(allItems, paths.PlannedItem{
			RelPath:         e.item.RelPath,
			Plain:           e.item.Plain,
			PreserveRelPath: e.item.PreserveRelPath,
			Size:            e.file.Length(),
			Stage:           stage,
			Once:            dropSent, // and seeds hang up on who had it all
			OpenStream: func(rctx context.Context) (io.ReadCloser, error) {
				if err := sess.StorageErr(); err != nil {
					return nil, err
				}
				e.file.SetPriority(torrent.PiecePriorityHigh)
				if captureIdx+1 < len(streamOrder) {
					nextF := streamOrder[captureIdx+1].file
					if nextF.Priority() == torrent.PiecePriorityNone {
						nextF.SetPriority(torrent.PiecePriorityNormal)
					}
				}
				r := sess.newSessionReader(rctx, e.file)
				r.SetReadahead(defaultStreamReadahead)
				sr := &swarmFileReader{
					reader:  r,
					file:    e.file,
					torrent: e.torrent,
					rel:     e.item.RelPath,
					tracker: opts.Tracker,
					ctx:     rctx,
				}
				if dropSent {
					sr.onSent = func() {
						sess.dropFileData(e.torrent, e.file, func(o *torrent.File) bool { return o.Priority() != torrent.PiecePriorityNone })
					}
				}
				return sr, nil
			},
		})
	}

	// Start fetching the first 1-2 files at once, so pieces already arrive
	// while the tar headers are planned.
	for i := 0; i < len(streamOrder) && i < 2; i++ {
		if i == 0 {
			streamOrder[i].file.SetPriority(torrent.PiecePriorityHigh)
		} else {
			streamOrder[i].file.SetPriority(torrent.PiecePriorityNormal)
		}
	}

	commonName := commonAnimeRootNameForItems(selections, allItems)
	plan := paths.Plan{
		CommonDirName: commonName,
		Items:         allItems,
	}
	paths.SortPlanned(plan.Items)
	plan = attachExtrasForSelections(ctx, plan, animeRoots, opts)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	torrents := make([]*torrent.Torrent, 0, len(selections))
	for _, s := range selections {
		torrents = append(torrents, s.torrent)
	}

	return &PreparedTorrentPlan{
		Plan:          plan,
		AnimeRoot:     commonName,
		Session:       sess,
		Torrents:      torrents,
		SelectedBytes: totalBytes,
		waitSeedAndClose: func(context.Context) error {
			sess.Close(true)
			return nil
		},
	}, nil
}

type swarmFileReader struct {
	reader   torrent.Reader
	file     *torrent.File
	torrent  *torrent.Torrent
	rel      string
	tracker  *transfer.Tracker
	ctx      context.Context
	lastStat time.Time
	pos      int64
	seeked   bool
	onSent   func() // called on Close once the whole file was read in one pass
}

func (s *swarmFileReader) Read(p []byte) (int, error) {
	if s.tracker != nil && time.Since(s.lastStat) >= 600*time.Millisecond {
		st := s.torrent.Stats()
		s.tracker.SetActivity(fmt.Sprintf("swarm %s: %d seeders · %d peers",
			filepath.Base(s.rel), st.ConnectedSeeders, st.ActivePeers))
		s.lastStat = time.Now()
	}
	n, err := s.reader.Read(p)
	s.pos += int64(n)
	return n, err
}

func (s *swarmFileReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := s.reader.Seek(offset, whence)
	if err == nil {
		s.pos = pos
		s.seeked = true
	}
	return pos, err
}

func (s *swarmFileReader) Close() error {
	err := s.reader.Close()
	s.file.SetPriority(torrent.PiecePriorityNone)
	if s.onSent != nil && !s.seeked && s.pos >= s.file.Length() {
		s.onSent()
	}
	return err
}

// chosenDest is the destination that the user chose for f, if any, and what of
// the torrent they chose it for ("" for all of it).
func chosenDest(sel loadedTorrentSelection, f inTorrent, fe FileEntry) (of, dest string) {
	clean := func(p string) string { return strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/") }
	if len(sel.group.DestOverrides) > 0 {
		fp := cmp.Or(clean(fe.Path), clean(f.path))
		fd := cmp.Or(clean(fe.DisplayPath), fp)
		for candidate, d := range sel.group.DestOverrides {
			c := clean(candidate)
			if c == "" || d == "" {
				continue
			}
			if (fp == c || strings.HasPrefix(fp, c+"/") || fd == c || strings.HasPrefix(fd, c+"/")) && len(c) > len(of) {
				of, dest = c, d
			}
		}
	}
	if dest == "" {
		dest = sel.group.DestOverride
	}
	return of, dest
}

func resolveNyaaSelectedRelPath(sel loadedTorrentSelection, f inTorrent, fe FileEntry) (string, bool) {
	of, dest := chosenDest(sel, f, fe)
	if dest == "" {
		return FormatBundleRelPath(sel.animeRoot, sel.layout.filePath(f)), false
	}
	base := cmp.Or(fe.Path, strings.Trim(strings.ReplaceAll(f.path, "\\", "/"), "/"))
	return uniqueOverrideRel(sel, f, paths.RebaseRelPathWithOverride(base, of, dest)), true
}

// uniqueOverrideRel gives a file placed through a destination override the
// unique name the torrent's layout gave it, when its plain name collides with
// another file's. A file the override renames keeps the override's name.
func uniqueOverrideRel(sel loadedTorrentSelection, f inTorrent, rel string) string {
	plain, unique := sel.layout.renamedBase(f)
	if plain == unique || path.Base(rel) != plain {
		return rel
	}
	return path.Join(path.Dir(rel), unique)
}

func commonAnimeRootNameForItems(selections []loadedTorrentSelection, items []paths.PlannedItem) string {
	if len(items) > 0 {
		allOverride := true
		firstRoot := ""
		sameRoot := true
		for _, it := range items {
			if !it.PreserveRelPath {
				allOverride = false
			}
			rel := strings.Trim(strings.ReplaceAll(it.RelPath, "\\", "/"), "/")
			seg := rel
			if idx := strings.IndexByte(rel, '/'); idx >= 0 {
				seg = rel[:idx]
			}
			if firstRoot == "" {
				firstRoot = seg
			} else if !strings.EqualFold(seg, firstRoot) {
				sameRoot = false
			}
		}
		if allOverride && sameRoot && firstRoot != "" {
			return firstRoot
		}
	}
	return commonAnimeRootName(selections)
}

func commonAnimeRootName(selections []loadedTorrentSelection) string {
	if len(selections) == 0 {
		return ""
	}
	first := selections[0].animeRoot
	for _, s := range selections[1:] {
		if !strings.EqualFold(s.animeRoot, first) {
			return "Nyaa-Selecao"
		}
	}
	return first
}

func attachExtrasForSelections(
	ctx context.Context,
	plan paths.Plan,
	animeRoots map[string]*catalog.Entry,
	opts BuildOptions,
) paths.Plan {
	if (!opts.IncludeCovers && !opts.IncludeOST) || len(animeRoots) == 0 {
		return plan
	}
	catEntries := opts.Catalog
	if len(catEntries) == 0 {
		catEntries, _ = catalog.LoadOrFetch(ctx, false, nil)
	}
	extrasOpts := transfer.PlanExtrasOptions{
		Client:        opts.Client,
		Catalog:       catEntries,
		IncludeCovers: opts.IncludeCovers,
		IncludeOST:    opts.IncludeOST,
		OSTFormat:     opts.OSTFormat,
		OnStatus: func(msg string) {
			if opts.Tracker != nil {
				opts.Tracker.SetActivity(msg)
			}
		},
		OnMissing: transfer.WarnOfOST(opts.Tracker),
	}
	for root, matched := range animeRoots {
		plan = transfer.AttachCatalogExtrasToPlan(ctx, plan, root, matched, extrasOpts)
	}
	return plan
}

// roomEvery is how often a download looks whether the rest still fits.
var roomEvery = 10 * time.Second

func downloadSelectedSwarmFiles(
	ctx context.Context,
	sess *Session,
	selections []loadedTorrentSelection,
	skipped []skippedFile,
	tracker *transfer.Tracker,
) error {
	var allFiles []*torrent.File
	var allNames []string
	var allSizes []int64
	var totalBytes int64
	fileRels := make(map[*torrent.File]string)
	prevCompleted := make(map[*torrent.File]int64)

	// Data an earlier run left in the stage (already checked by
	// waitStageChecks) is not downloaded again, so it counts neither towards
	// this run's total nor its speed.
	for _, sel := range selections {
		for idx, f := range sel.selectedFiles {
			rel := sel.item(fileOf(f), sel.entry(idx)).RelPath
			have := min(f.BytesCompleted(), f.Length())
			allFiles = append(allFiles, f)
			allNames = append(allNames, rel)
			allSizes = append(allSizes, f.Length())
			totalBytes += f.Length() - have
			fileRels[f] = rel
			prevCompleted[f] = have
		}
	}
	for _, sk := range skipped {
		allNames = append(allNames, sk.item.RelPath)
		allSizes = append(allSizes, sk.item.Size)
	}
	if len(allNames) == 0 {
		return nil
	}

	if tracker != nil {
		tracker.ResetTransferPhase(allNames, allSizes, totalBytes)
		msg := i18n.F("Downloading torrent (%d file(s))...", len(allFiles))
		if len(skipped) > 0 {
			msg = i18n.F("Downloading torrent (%d file(s), %d already there)...", len(allFiles), len(skipped))
		}
		tracker.SetStage(transfer.StageRunning, msg)
		for _, sk := range skipped {
			tracker.UpdateFile(sk.item.RelPath, sk.item.Size, sk.item.Size, "skipped", "")
			tracker.IncDoneFiles()
		}
	}
	if len(allFiles) == 0 {
		return nil
	}

	enablePriorities := func() {
		for _, f := range allFiles {
			f.Download()
		}
	}
	pausePriorities := func() {
		for _, f := range allFiles {
			f.SetPriority(torrent.PiecePriorityNone)
		}
	}

	enablePriorities()

	markedDone := make(map[*torrent.File]bool, len(allFiles))
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	looked := time.Now() // at the disk

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := sess.StorageErr(); err != nil {
			return err
		}
		if time.Since(looked) > roomEvery { // it takes hours, and other things use the disk
			looked = time.Now()
			room := transfer.RoomAt(sess.roomDir())
			if left := bytesLeft(selections); !room.Fits(left - left/64) {
				return &transfer.NoRoomError{Dir: sess.roomDir(), Need: left, Room: room, Begun: true}
			}
		}
		if tracker != nil && tracker.IsPaused() {
			pausePriorities()
			if !tracker.WaitIfPaused(ctx.Done()) {
				return context.Canceled
			}
			enablePriorities()
		}

		allDone := true
		var delta int64
		for _, f := range allFiles {
			cur := f.BytesCompleted()
			length := f.Length()
			if cur > length {
				cur = length
			}
			if d := cur - prevCompleted[f]; d > 0 {
				delta += d
				prevCompleted[f] = cur
			}
			if tracker != nil {
				status := "running"
				if cur >= length {
					status = "ok"
					if !markedDone[f] {
						markedDone[f] = true
						tracker.IncDoneFiles()
					}
				}
				tracker.UpdateFile(fileRels[f], cur, length, status, "")
			}
			if cur < length {
				allDone = false
			}
		}
		if tracker != nil {
			if delta > 0 {
				tracker.AddBytes(delta)
			}
			var seeders, active, totalPeers int
			for _, sel := range selections {
				st := sel.torrent.Stats()
				seeders += st.ConnectedSeeders
				active += st.ActivePeers
				totalPeers += st.TotalPeers
			}
			tracker.SetActivity(fmt.Sprintf("swarm: %d seeders · %d/%d peers", seeders, active, totalPeers))
		}

		if allDone && !slices.ContainsFunc(allFiles, func(f *torrent.File) bool { return !settled(f.State()) }) {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sess.failCtx.Done():
		case <-ticker.C:
		}
	}
}

// settled reports whether all pieces of a file were checked. BytesCompleted
// counts what has come even before that, and the file has its name only once
// the last of them is noted as complete.
func settled(pieces []torrent.FilePieceState) bool {
	return !slices.ContainsFunc(pieces, func(p torrent.FilePieceState) bool { return !p.Complete || p.Checking || p.Marking })
}

func waitTorrentSeedRatio(
	ctx context.Context,
	torrents []*torrent.Torrent,
	downloadedBytes int64,
	seedRatio float64,
	tracker *transfer.Tracker,
) error {
	if seedRatio == 0 || len(torrents) == 0 || downloadedBytes <= 0 {
		return nil
	}
	targetUp := int64(float64(downloadedBytes) * seedRatio)
	if seedRatio < 0 {
		targetUp = -1
	}
	prevDone := ""
	if tracker != nil {
		if snap := tracker.Snapshot(); snap.Stage == transfer.StageDone {
			prevDone = snap.Message // e.g. where the files were saved
		}
		msg := i18n.F("Seeding torrent (target ratio %.2fx)...", seedRatio)
		if targetUp < 0 {
			msg = i18n.T("Seeding torrent until told otherwise (Ctrl+C or cancel to stop)...")
		}
		tracker.SetStage(transfer.StageStreaming, msg)
	}

	stats := func() (upBytes int64, peers int) {
		for _, t := range torrents {
			st := t.Stats()
			upBytes += st.BytesWrittenData.Int64()
			peers += st.ActivePeers
		}
		return upBytes, peers
	}
	// finish marks the job done. Seeding is the job's last phase, and left in
	// it the job would keep showing as transmitting, its clock running.
	// Cancelling only ends the seeding: the files are already saved.
	finish := func(reached bool) error {
		if tracker == nil {
			return nil
		}
		up, _ := stats()
		summary := i18n.T("seeding stopped")
		if reached {
			summary = i18n.T("seeding finished")
		}
		summary += i18n.F(": %s sent (ratio %.2fx)", transfer.FormatBytes(up), float64(up)/float64(downloadedBytes))
		msg := "S" + summary[1:]
		if prevDone != "" {
			msg = prevDone + " · " + summary
		}
		tracker.SetStage(transfer.StageDone, msg)
		return nil
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return finish(false)
		}
		upBytes, peers := stats()
		if tracker != nil {
			if targetUp > 0 {
				tracker.SetActivity(fmt.Sprintf("seed %s/%s · %d peers",
					transfer.FormatBytes(upBytes), transfer.FormatBytes(targetUp), peers))
			} else {
				tracker.SetActivity(fmt.Sprintf("seed %s · %d peers",
					transfer.FormatBytes(upBytes), peers))
			}
		}
		if targetUp > 0 && upBytes >= targetUp {
			return finish(true)
		}

		select {
		case <-ctx.Done():
			return finish(false)
		case <-ticker.C:
		}
	}
}

// PlaceDownloadedFiles moves or links staged torrent files cleanly to destDir
// according to plan.Items (used for what isn't re-encoded, for 0-copy placement).
func PlaceDownloadedFiles(destDir string, prep *PreparedTorrentPlan, keepSourceForSeed bool, tracker *transfer.Tracker) error {
	if prep == nil {
		return nil
	}
	for _, it := range prep.Plan.Items {
		if it.IsCover || it.IsDir || it.LocalPath == "" {
			continue
		}
		src := it.LocalPath
		dst := filepath.Join(destDir, filepath.FromSlash(it.RelPath))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return i18n.Errorf("create folder %s: %w", filepath.Dir(dst), err)
		}
		if keepSourceForSeed {
			// Hardlink shares the exact blocks (0 extra disk space) while peers continue reading staged file.
			_ = os.Remove(dst)
			if err := os.Link(src, dst); err == nil {
				continue
			}
			if err := copyFileSimple(src, dst); err != nil {
				return err
			}
			continue
		}
		if err := os.Rename(src, dst); err == nil {
			continue
		}
		if err := copyFileSimple(src, dst); err != nil {
			return err
		}
		_ = os.Remove(src)
	}
	if tracker != nil {
		tracker.SetStage(transfer.StageDone, i18n.F("Torrent files saved in %s", destDir))
	}
	return nil
}

func copyFileSimple(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	part := dst + ".part"
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	buf := make([]byte, 256*1024)
	_, cerr := io.CopyBuffer(out, in, buf)
	clerr := out.Close()
	if cerr != nil {
		_ = os.Remove(part)
		return cerr
	}
	if clerr != nil {
		_ = os.Remove(part)
		return clerr
	}
	return os.Rename(part, dst)
}

var _ = errors.Is
