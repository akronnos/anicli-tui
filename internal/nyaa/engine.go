package nyaa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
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
	"anicli-tui/internal/paths"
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
}

// Session manages an embedded quiet anacrolix/torrent Client tied to one temp stage dir.
type Session struct {
	Client    *torrent.Client
	Storage   storage.ClientImplCloser
	StageDir  string
	SeedRatio float64
	closedMu  sync.Mutex
	closed    bool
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

func NewSession(stageDir string, opts SessionOptions) (*Session, error) {
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return nil, fmt.Errorf("criar pasta temporária torrent: %w", err)
	}
	slogSilent := silentSlogLogger()
	stor := storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir: stageDir,
		DisableMmap:   true,
		Logger:        slogSilent,
		TorrentDirMaker: func(base string, info *metainfo.Info, ih metainfo.Hash) string {
			return filepath.Join(base, ih.HexString())
		},
		FilePathMaker: func(fopts storage.FilePathMakerOpts) string {
			var segs []string
			if fopts.Info != nil {
				if best := fopts.Info.BestName(); best != "" && best != metainfo.NoName {
					if sb := paths.SafeName(best); sb != "" {
						segs = append(segs, sb)
					}
				}
			}
			if fopts.File != nil {
				for _, p := range fopts.File.BestPath() {
					if sp := paths.SafeName(p); sp != "" {
						segs = append(segs, sp)
					}
				}
			}
			if len(segs) == 0 {
				return "torrent.data"
			}
			return filepath.Join(segs...)
		},
	})

	cfg := BuildClientConfig(stor, opts)

	cl, err := torrent.NewClient(cfg)
	if err != nil {
		_ = stor.Close()
		return nil, fmt.Errorf("iniciar cliente BitTorrent: %w", err)
	}
	return &Session{
		Client:    cl,
		Storage:   stor,
		StageDir:  stageDir,
		SeedRatio: opts.SeedRatio,
	}, nil
}

// ListenAddrs returns the TCP/UTP addresses bound by s.Client for peer connections.
func (s *Session) PeerInfo() []torrent.PeerInfo {
	if s == nil || s.Client == nil {
		return nil
	}
	addrs := s.Client.ListenAddrs()
	out := make([]torrent.PeerInfo, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, torrent.PeerInfo{Addr: a})
	}
	return out
}

func (s *Session) Close(removeStage bool) {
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
	if removeStage && s.StageDir != "" {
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
	info := t.Info()
	if info != nil && !info.IsDir() {
		if sb := paths.SafeName(info.BestName()); sb != "" {
			return filepath.Join(s.StageDir, t.InfoHash().HexString(), sb)
		}
	}
	segs := []string{s.StageDir, t.InfoHash().HexString()}
	for _, p := range strings.Split(strings.Trim(filepath.ToSlash(f.Path()), "/"), "/") {
		if sp := paths.SafeName(p); sp != "" {
			segs = append(segs, sp)
		}
	}
	return filepath.Join(segs...)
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

	t, err := sess.Client.AddMagnet(magnetURI)
	if err != nil {
		return TorrentMeta{}, fmt.Errorf("magnet inválido: %w", err)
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
			return TorrentMeta{}, fmt.Errorf("tempo esgotado buscando metadados de %q", titleHint)
		}
		return TorrentMeta{}, fmt.Errorf("tempo esgotado obtendo metadados do magnet (sem peers ativos)")
	}

	info := t.Info()
	meta := metaFromParsedInfo(info, t.InfoHash().HexString(), magnetURI, rawSource, "")
	return meta, nil
}

type BuildOptions struct {
	Client        *anitsu.Client
	BaseURL       string
	HTTPClient    *http.Client
	Catalog       []catalog.Entry
	IncludeCovers bool
	IncludeOST    bool
	ContainerName string // optional override (used for AnimeRoot when given cleanly without .tar.enc)
	Reencode      transfer.ReencodeOptions
	TempDir       string
	StageFirst    bool
	SeedRatio     float64
	ExtraPeers    []torrent.PeerInfo
	DisableNet    bool // disables DHT/trackers (e.g. local peer tests)
	Tracker       *transfer.Tracker
}

type PreparedTorrentPlan struct {
	Plan             paths.Plan
	AnimeRoot        string
	Session          *Session
	Torrents         []*torrent.Torrent
	SelectedBytes    int64
	MoveReadyPaths   map[string]string // item.RelPath -> local disk staged file for O(1) move when !Reencode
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
		opts.Tracker.SetStage(transfer.StageScanning, fmt.Sprintf("Obtendo metadados de %d torrent(s)...", len(groups)))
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
	groups []GroupedTarget,
	opts BuildOptions,
) (*Session, []loadedTorrentSelection, error) {
	resolved, needsDHT, err := resolveGroupInputs(ctx, groups, opts)
	if err != nil {
		removeStageDir(stageDir)
		return nil, nil, err
	}
	enableDHT := !opts.DisableNet && needsDHT && len(opts.ExtraPeers) == 0
	sess, err := NewSession(stageDir, SessionOptions{
		SeedRatio:       opts.SeedRatio,
		DisableTrackers: opts.DisableNet,
		DisableDHT:      opts.DisableNet,
		EnableDHT:       enableDHT,
		ExtraPeers:      opts.ExtraPeers,
	})
	if err != nil {
		removeStageDir(stageDir)
		return nil, nil, err
	}
	selections, err := openTorrentsForGroups(ctx, sess, resolved, opts)
	if err != nil {
		sess.Close(true)
		return nil, nil, err
	}
	return sess, selections, nil
}

func openTorrentsForGroups(
	ctx context.Context,
	sess *Session,
	groups []resolvedGroupInput,
	opts BuildOptions,
) ([]loadedTorrentSelection, error) {
	out := make([]loadedTorrentSelection, 0, len(groups))
	rootOverride := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(opts.ContainerName), ".enc"), ".tar")
	if strings.ContainsAny(rootOverride, "/\\") {
		rootOverride = ""
	}
	singleGroup := len(groups) == 1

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
				return nil, fmt.Errorf("adicionar magnet %s: %w", grp.Source, addErr)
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
				return nil, fmt.Errorf("tempo esgotado obtendo metadados de %s", grp.Source)
			}
			if len(meta.Files) == 0 {
				meta = metaFromParsedInfo(t.Info(), t.InfoHash().HexString(), mag, grp.Source, meta.TorrentURL)
			}
		} else if len(opts.ExtraPeers) > 0 {
			t.AddPeers(opts.ExtraPeers)
		}

		// Ensure no pieces are requested until explicitly enabled per selected file.
		allFiles := t.Files()
		for _, f := range allFiles {
			f.SetPriority(torrent.PiecePriorityNone)
		}

		selEntries := SelectMetaFiles(meta, grp.SelectPaths)
		if len(selEntries) == 0 {
			return nil, fmt.Errorf("nenhum arquivo correspondente encontrado em %q", meta.Title)
		}
		selFiles := make([]*torrent.File, 0, len(selEntries))
		for _, fe := range selEntries {
			if fe.Index >= 0 && fe.Index < len(allFiles) {
				selFiles = append(selFiles, allFiles[fe.Index])
			}
		}

		ovr := ""
		if singleGroup && rootOverride != "" {
			ovr = rootOverride
		}
		animeRoot, matchedCat := ResolveAnimeRoot(meta.Title, ovr, opts.Catalog)

		out = append(out, loadedTorrentSelection{
			group:           grp,
			meta:            meta,
			torrent:         t,
			selectedFiles:   selFiles,
			selectedEntries: selEntries,
			animeRoot:       animeRoot,
			matchedCat:      matchedCat,
		})
	}
	return out, nil
}

// PrepareDownload downloads selected Nyaa torrent files to a staging directory
// at full rarest-first swarm speed, attaches optional covers/OST, and returns a
// PreparedTorrentPlan whose items map directly onto disk paths.
func PrepareDownload(ctx context.Context, groups []GroupedTarget, baseDestOrTmp string, opts BuildOptions) (*PreparedTorrentPlan, error) {
	if len(groups) == 0 {
		return &PreparedTorrentPlan{}, nil
	}
	stageDir := opts.TempDir
	if stageDir == "" {
		if baseDestOrTmp != "" {
			if err := os.MkdirAll(baseDestOrTmp, 0o755); err == nil {
				d, merr := os.MkdirTemp(baseDestOrTmp, ".torrent-stage-")
				if merr == nil {
					stageDir = d
				}
			}
		}
		if stageDir == "" {
			d, _, err := transfer.CreateReencodeTempDir(opts.Reencode, "anicli-nyaa-")
			if err != nil {
				return nil, err
			}
			stageDir = d
		}
	}

	sess, selections, err := startSessionAndOpenGroups(ctx, stageDir, groups, opts)
	if err != nil {
		return nil, err
	}

	if err := downloadSelectedSwarmFiles(ctx, sess, selections, opts.Tracker); err != nil {
		sess.Close(true)
		return nil, err
	}

	return assembleStagedPlan(ctx, sess, selections, opts, true)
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
	// Stream uploads always clean up ephemeral torrent stage once finished.
	sess, selections, err := startSessionAndOpenGroups(ctx, stageDir, groups, opts)
	if err != nil {
		return nil, err
	}

	stageFirst := opts.StageFirst || (opts.Reencode.Enabled && !opts.Reencode.HTTPInput)
	if stageFirst {
		if err := downloadSelectedSwarmFiles(ctx, sess, selections, opts.Tracker); err != nil {
			sess.Close(true)
			return nil, err
		}
		return assembleStagedPlan(ctx, sess, selections, opts, false)
	}

	// Direct zero/minimal-copy sequential swarm stream mode!
	plan, err := buildDirectOpenStreamPlan(ctx, sess, selections, opts)
	if err != nil {
		sess.Close(true)
		return nil, err
	}
	return plan, nil
}

func assembleStagedPlan(
	ctx context.Context,
	sess *Session,
	selections []loadedTorrentSelection,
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
			var entry FileEntry
			if idx < len(sel.selectedEntries) {
				entry = sel.selectedEntries[idx]
			}
			rel, preserve := resolveNyaaSelectedRelPath(sel, f, entry)
			if !preserve {
				hasDefaultRoot = true
			}
			diskPath := sess.LocalDiskPath(sel.torrent, f)
			sz := f.Length()
			totalBytes += sz
			allItems = append(allItems, paths.PlannedItem{
				LocalPath:       diskPath,
				RelPath:         rel,
				PreserveRelPath: preserve,
				Size:            sz,
			})
			moveMap[rel] = diskPath
		}
		if hasDefaultRoot {
			if _, exists := animeRoots[sel.animeRoot]; !exists {
				animeRoots[sel.animeRoot] = sel.matchedCat
			}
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
		sess.Close(true)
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
		torrent   *torrent.Torrent
		file      *torrent.File
		rel       string
		animeRoot string
	}

	var streamOrder []fileStreamEntry
	var allItems []paths.PlannedItem
	var totalBytes int64
	animeRoots := make(map[string]*catalog.Entry)

	for _, sel := range selections {
		hasDefaultRoot := false
		for selIdx, f := range sel.selectedFiles {
			var fileEntry FileEntry
			if selIdx < len(sel.selectedEntries) {
				fileEntry = sel.selectedEntries[selIdx]
			}
			idx := len(streamOrder)
			rel, preserve := resolveNyaaSelectedRelPath(sel, f, fileEntry)
			if !preserve {
				hasDefaultRoot = true
			}
			entry := fileStreamEntry{
				torrent:   sel.torrent,
				file:      f,
				rel:       rel,
				animeRoot: sel.animeRoot,
			}
			streamOrder = append(streamOrder, entry)
			totalBytes += f.Length()

			// Pre-capture exact index and slice by reference so OpenStream can warm the next file cleanly.
			captureIdx := idx
			captureTorrent := sel.torrent
			captureFile := f
			allItems = append(allItems, paths.PlannedItem{
				RelPath:         rel,
				PreserveRelPath: preserve,
				Size:            f.Length(),
				OpenStream: func(rctx context.Context) (io.ReadCloser, error) {
					captureFile.SetPriority(torrent.PiecePriorityHigh)
					if captureIdx+1 < len(streamOrder) {
						nextF := streamOrder[captureIdx+1].file
						if nextF.Priority() == torrent.PiecePriorityNone {
							nextF.SetPriority(torrent.PiecePriorityNormal)
						}
					}
					r := captureFile.NewReader()
					r.SetContext(rctx)
					r.SetReadahead(defaultStreamReadahead)
					return &swarmFileReader{
						reader:  r,
						file:    captureFile,
						torrent: captureTorrent,
						rel:     rel,
						tracker: opts.Tracker,
						ctx:     rctx,
					}, nil
				},
			})
		}
		if hasDefaultRoot {
			if _, exists := animeRoots[sel.animeRoot]; !exists {
				animeRoots[sel.animeRoot] = sel.matchedCat
			}
		}
	}

	// Start pre-fetching the first 1-2 files immediately so pieces are already arriving during PAX header planning.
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
}

func (s *swarmFileReader) Read(p []byte) (int, error) {
	if s.tracker != nil && time.Since(s.lastStat) >= 600*time.Millisecond {
		st := s.torrent.Stats()
		s.tracker.SetActivity(fmt.Sprintf("swarm %s: %d seeders · %d peers",
			filepath.Base(s.rel), st.ConnectedSeeders, st.ActivePeers))
		s.lastStat = time.Now()
	}
	return s.reader.Read(p)
}

func (s *swarmFileReader) Seek(offset int64, whence int) (int64, error) {
	return s.reader.Seek(offset, whence)
}

func (s *swarmFileReader) Close() error {
	err := s.reader.Close()
	s.file.SetPriority(torrent.PiecePriorityNone)
	return err
}

func resolveNyaaSelectedRelPath(sel loadedTorrentSelection, f *torrent.File, fe FileEntry) (string, bool) {
	rawPath := strings.Trim(strings.ReplaceAll(f.Path(), "\\", "/"), "/")
	bestSel := ""
	bestDest := ""
	if len(sel.group.DestOverrides) > 0 {
		fp := strings.Trim(strings.ReplaceAll(fe.Path, "\\", "/"), "/")
		if fp == "" {
			fp = rawPath
		}
		fd := strings.Trim(strings.ReplaceAll(fe.DisplayPath, "\\", "/"), "/")
		if fd == "" {
			fd = fp
		}
		for candidate, dest := range sel.group.DestOverrides {
			cleanCand := strings.Trim(strings.ReplaceAll(candidate, "\\", "/"), "/")
			if cleanCand == "" || dest == "" {
				continue
			}
			if fp == cleanCand || strings.HasPrefix(fp, cleanCand+"/") || fd == cleanCand || strings.HasPrefix(fd, cleanCand+"/") {
				if len(cleanCand) > len(bestSel) {
					bestSel = cleanCand
					bestDest = dest
				}
			}
		}
	}
	if bestDest != "" {
		base := fe.Path
		if base == "" {
			base = rawPath
		}
		return paths.RebaseRelPathWithOverride(base, bestSel, bestDest), true
	}
	if sel.group.DestOverride != "" {
		base := fe.Path
		if base == "" {
			base = rawPath
		}
		return paths.RebaseRelPathWithOverride(base, "", sel.group.DestOverride), true
	}
	return FormatBundleRelPath(sel.animeRoot, f.Path()), false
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
		OnStatus: func(msg string) {
			if opts.Tracker != nil {
				opts.Tracker.SetActivity(msg)
			}
		},
	}
	for root, matched := range animeRoots {
		if matched == nil && len(catEntries) > 0 {
			if e, ok := MatchCatalogEntry(root, catEntries); ok {
				copyE := e
				matched = &copyE
			}
		}
		plan = transfer.AttachCatalogExtrasToPlan(ctx, plan, root, matched, extrasOpts)
	}
	return plan
}

func downloadSelectedSwarmFiles(
	ctx context.Context,
	sess *Session,
	selections []loadedTorrentSelection,
	tracker *transfer.Tracker,
) error {
	var allFiles []*torrent.File
	var allNames []string
	var allSizes []int64
	var totalBytes int64
	fileRels := make(map[*torrent.File]string)

	for _, sel := range selections {
		for _, f := range sel.selectedFiles {
			rel := FormatBundleRelPath(sel.animeRoot, f.Path())
			allFiles = append(allFiles, f)
			allNames = append(allNames, rel)
			allSizes = append(allSizes, f.Length())
			totalBytes += f.Length()
			fileRels[f] = rel
		}
	}
	if len(allFiles) == 0 {
		return nil
	}

	if tracker != nil {
		tracker.ResetTransferPhase(allNames, allSizes, totalBytes)
		tracker.SetStage(transfer.StageRunning, fmt.Sprintf("Baixando torrent (%d arquivo(s))...", len(allFiles)))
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

	prevCompleted := make(map[*torrent.File]int64, len(allFiles))
	markedDone := make(map[*torrent.File]bool, len(allFiles))
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return ctx.Err()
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
				status := "baixando"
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

		if allDone {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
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
	if tracker != nil {
		msg := fmt.Sprintf("Semeando torrent (ratio alvo %.2fx)...", seedRatio)
		if targetUp < 0 {
			msg = "Semeando torrent continuamente (Ctrl+C ou cancelar para parar)..."
		}
		tracker.SetStage(transfer.StageStreaming, msg)
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return nil // cancelling post-download seeding cleanly ends seeding without failing downloaded files!
		}
		var upBytes int64
		var peers int
		for _, t := range torrents {
			st := t.Stats()
			upBytes += st.BytesWrittenData.Int64()
			peers += st.ActivePeers
		}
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
			return nil
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// PlaceDownloadedFiles moves or links staged torrent files cleanly to destDir
// according to plan.Items (used when Reencode is disabled for 0-copy placement).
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
			return fmt.Errorf("criar pasta %s: %w", filepath.Dir(dst), err)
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
		tracker.SetStage(transfer.StageDone, "Arquivos torrent salvos em "+destDir)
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
