package tui

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/appsync"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/library"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/notify"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/termimg"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

type Tab int

const (
	TabBrowser Tab = iota
	TabSearch
	TabCatalog
	TabMAL
	TabLists
	TabRemote
	TabLocal
	TabTransfers
	TabSettings
)

const tabCount = 9

type ModalKind int

const (
	ModalNone ModalKind = iota
	ModalHelp
	ModalInspect
	ModalSize
	ModalSelection
	ModalDownload
	ModalStream
	ModalImportList
	ModalExportList
	ModalSaveList
	ModalEditSetting
	ModalMALLogin
	ModalMALEdit
	ModalRemotePeek
	ModalRemoteRestore
	ModalSkipCodecs
	ModalAppSync
	ModalDetails
	ModalPalette
	ModalConfirm
	ModalLeaving
	ModalCatFilter
	ModalPlay
	ModalCover
	ModalMux
	ModalLibrary
	ModalRemotes
	ModalNewRemote
	ModalWatch
	ModalCompare
	ModalBackup
	ModalQueuePass
	ModalDelete
	ModalTrash
	ModalMove
	ModalSecond
	ModalReleases
	ModalStats
)

type TransferJob struct {
	ID      int
	Kind    string // "download", "stream", "upload", "restore", "covers", "mux", "move", "join", "play"
	Label   string
	Tracker *transfer.Tracker
	Cancel  context.CancelFunc
	Running bool
	Done    bool

	// Kept in the queue file, so it survives closing (nil: not kept). The
	// fields below change under jobsMu.
	saved    *queue.Job
	uses     []string          // the targets it reads, when saved doesn't have them
	password string            // the containers' password it runs with; never kept
	srcPass  string            // its sources' password
	retryAt  time.Time         // when it is tried again by itself (zero: not)
	left     bool              // left unfinished by an aniCLI before: runs when asked
	err      error             // how its last run ended (set by the runner)
	replaced []mux.Replaced    // what a merge took the place of
	old      []backup.Leftover // the containers that still have it (leftovers.go)
	oldTold  bool
	meter    tally.Meter
}

type queuedTransferJob struct {
	job *TransferJob
	ctx context.Context
	run func(context.Context, *TransferJob)
}

// --- Async Bubble Tea messages ---

type msgInitDone struct {
	client   *anitsu.Client
	session  auth.Session
	listing  *anitsu.DirectoryListing
	userName string
	err      error
}

type msgDirLoaded struct {
	seq       int
	path      string
	listing   *anitsu.DirectoryListing
	wsEntries []catalog.Entry
	wsLoaded  bool
	err       error
}

type msgCatalogLoaded struct {
	entries []catalog.Entry
	err     error
}

type msgCloudFoldersLoaded struct {
	entries []catalog.Entry
	err     error
}

type msgWorldsubCatalogLoaded struct {
	entries []catalog.Entry
	err     error
}

type msgServerSearchDone struct {
	seq     int
	query   string
	results []anitsu.SearchResult
	err     error
}

type msgSearchDebounce struct {
	seq   int
	query string
}

type msgListsLoaded struct {
	saved []lists.SavedList
	err   error
}

type msgListItemsLoaded struct {
	path  string
	items []string
	err   error
}

type msgLoginStarted struct {
	url      string
	verifier string
	cb       *auth.CallbackServer
	note     string
}

type msgLoginCode struct {
	code string
	err  error
}

type msgLoginComplete struct {
	session auth.Session
	client  *anitsu.Client
	err     error
}

type msgToast struct {
	text  string
	isErr bool
}

type msgInspectDone struct {
	seq           int
	target        string
	archiveTarget string
	archiveIndex  *archive.ArchiveIndex
	info          inspect.VideoInfo
	err           error
}

type msgSizeDone struct {
	seq    int
	window ModalKind // that asked: ModalSize, ModalStream or ModalDownload
	sum    inspect.SizeSummary
	err    error
}

type cachedFolderSize struct {
	Bytes  int64
	Files  int
	Videos int
}

type Model struct {
	ctx      context.Context
	width    int
	height   int
	settings config.Settings
	asSaved  config.Settings // as they were last read or saved

	// Auth state
	loggedIn      bool
	authLoading   bool
	userName      string
	client        *anitsu.Client
	loginURL      string
	loginVerifier string
	loginNote     string
	loginCB       *auth.CallbackServer
	loginInput    textinput.Model

	// Navigation
	tab           Tab
	prevTab       Tab
	modal         ModalKind
	statusMsg     string
	statusIsErr   bool
	statusUntil   time.Time
	filterActive  bool
	filterInput   textinput.Model
	browserFilter string
	catFilter     string

	// Global Search (Search tab: local catalog + Anitsu /api/search)
	gSearchFocused    bool
	gSearchInput      textinput.Model
	searchSource      int // searchAnitsu, searchNyaa or searchTosho
	nyaaSeq           int
	nyaaLoading       bool
	nyaaErr           string
	nyaaItems         []nyaa.TorrentItem
	nyaaCur           int
	nyaaOff           int
	nyaaPage          int
	nyaaHasNext       bool
	nyaaCatIdx        int
	nyaaFilterIdx     int
	nyaaSortIdx       int
	nyaaTitleCache    map[string]string // torrent target -> release title (Nyaa and AnimeTosho)
	tosho             toshoState
	lastTorrentSource int // torrent source 't' opens from the Anitsu search
	streamHasNyaa     bool
	streamStageFirst  bool
	gSearchSeq        int
	gSearchQuery      string
	gSearchLoading    bool
	gSearchErr        string
	gSearchServer     []anitsu.SearchResult
	gSearchHits       []catalog.UnifiedHit
	gSearchCur        int
	gSearchOff        int

	// Browse (Browser)
	curPath             string
	dirLoading          bool
	allFiles            []anitsu.FileInfo
	visFiles            []anitsu.FileInfo
	browserSeq          int
	browserCur          int
	browserOff          int
	browserPendingFocus string            // entry Name to focus when next listing arrives
	browserDirFocus     map[string]string // dirPath -> last entered/focused entry Name
	browserFallback     string            // if listing target as dir fails, open parent focused on leaf
	selLocIdx           int               // cycles selected items when pressing 'o' in Browse
	selected            map[string]bool   // remotePath -> true
	lastClickRow        int
	lastClickY          int
	lastClickAt         time.Time
	lastTap             lastTap

	// Catalog & live Anitsu Cloud folder index
	catLoading   bool
	catLoaded    bool
	catAll       []catalog.Entry
	catVis       []catalog.Entry
	catLetter    rune // 0 = all
	catPicked    catalog.Filter
	catPick      catPick          // the window for that
	synopses     map[int64]string // by catalog.Entry.ID
	catCur       int
	catOff       int
	cloudLoading bool
	cloudLoaded  bool
	cloudFolders []catalog.Entry
	wsLoading    bool
	wsLoaded     bool
	wsAll        []catalog.Entry

	// Lists
	savedLists  []lists.SavedList
	listCur     int
	listOff     int
	listPreview []string
	listPath    string

	// Transfers
	jobsMu       sync.Mutex
	jobsFinished atomic.Int64 // transfer jobs finished so far
	uploadsDone  atomic.Int64 // of them, those that changed what is on a remote
	secondsDone  atomic.Int64 // of them, those that changed what is known of the second copy
	jobs         []*TransferJob
	jobQueue     []*queuedTransferJob
	queueRunning bool
	queueDone    chan struct{}
	nextJobID    int
	transfCur    int
	transfOff    int

	// Settings
	cfgCur int
	cfgOff int

	// Modal scroll, Video Inspector & Size Analyzer
	modalScroll        int
	modalMore          bool // a window with a pinned end has more than it shows
	inspectSeq         int
	inspectReturnModal ModalKind
	inspectLoading     bool
	inspectTarget      string
	inspectInfo        *inspect.VideoInfo
	inspectErr         string

	sizeSeq     int
	sizeLoading bool
	sizeSummary *inspect.SizeSummary
	sizeErr     string
	folderSizes map[string]cachedFolderSize // normalized remote folder -> cached total size

	streamSizeSeq     int
	streamSizeLoading bool
	streamSizeSum     *inspect.SizeSummary

	// Download Options Modal (D)
	dlTargets       []string
	dlBytes         int64 // what they have in all, 0 if that isn't known
	dlLargest       int64 // and their largest video
	dlSizeSeq       int
	dlSizing        bool // that is being added up
	dlFromSelection bool
	dlHasRemote     bool
	dlDestIn        textinput.Model
	dlPassIn        textinput.Model
	dlCovers        bool
	dlOST           bool
	dlReencode      bool
	dlSkipSame      bool
	dlSkipCodecs    []string
	dlFocus         int // 0=dest, 1=covers, 2=ost, 3=reencode, 4=skipCodecs, 5=remotePass

	// Stream Modal inputs
	streamTargets       []string
	streamFromSelection bool
	streamBatches       []backup.Batch // the targets by anime
	streamAuto          string         // the name of the container, once it was looked up
	streamPut           string         // what editAuto put into its field
	apartMemo           apartMemo
	streamApart         bool // each goes to a container of its own: see severalUploads
	streamIfExists      archive.IfExists
	streamCovers        bool
	streamOST           bool
	streamReencode      bool
	streamSkipSame      bool
	streamSkipCodecs    []string
	streamFocus         int // 0=container, 1=remote, 2=pass, 3=covers, 4=ost, 5=reencode, 6=skipCodecs, 7=ifExists, then streamExtraFocusIndices
	streamContainerIn   textinput.Model
	streamRemoteIn      textinput.Model
	streamRemoteChosen  bool // see transfer.StreamOptions.RemoteChosen
	streamPassIn        textinput.Model

	// Local Files browser tab (7Loc / U)
	localDir        string
	localAll        []localDirEntry
	localVis        []localDirEntry
	localCur        int
	localOff        int
	localFilter     string
	localLoaded     bool
	localJobs       int64 // jobsFinished when it was read
	localCovers     int   // how many times the covers of its folders may have changed
	localErr        string
	localAddMode    bool
	localActionMode string // "", "mkdir", "rename"
	localActionCtx  string
	localAddIn      textinput.Model

	// Import / Export List modals
	importSrcIn    textinput.Model
	importNameIn   textinput.Model
	importMerge    bool
	importFocus    int
	exportDestIn   textinput.Model
	exportSrcPath  string
	exportListName string

	// Skip Codecs Picker Modal
	skipReturnModal ModalKind
	skipModalSame   bool
	skipModalSet    map[string]bool
	skipModalOrder  []string
	skipModalCur    int
	skipAddMode     bool
	skipAddIn       textinput.Model

	// Save List Modal input
	saveListTargets       []string
	saveListFromSelection bool
	saveListIn            textinput.Model

	// Edit Setting Modal input
	editSettingKey string
	editSettingIn  textinput.Model

	// Selection Manager Modal
	selCur               int
	selAddMode           bool
	selAddIn             textinput.Model
	selDestMode          bool
	selDestIsFolder      bool
	selDestFolder        string
	selDestTarget        string
	selDestIn            textinput.Model
	selDestSugg          []string
	selDestIdx           int
	selOriginList        string
	selLayoutMode        bool
	selLayoutCur         int
	selLayoutOp          string // "", "mkdir", "rename", "wrap"
	selLayoutOpCtx       string
	selLayoutIn          textinput.Model
	selLayoutReturnModal ModalKind
	selLayoutTargets     []string

	// MyAnimeList (MAL) state & modals
	malConnected          bool
	malLoading            bool
	malTried              bool // the list came, or there is none to be had
	malClient             *mal.Client
	malUser               string
	malRaw                []mal.UserAnimeItem
	malMatched            []mal.MatchedAnime
	malVis                []mal.MatchedAnime
	malIndex              mal.Index
	malRelations          map[int64][]mal.RelatedAnime
	malRelationsResolving bool
	malStatusFilter       string
	malAvailOnly          bool
	malSortMode           int
	malFilter             string
	malCur                int
	malOff                int

	malLoginStep     int // 0=credentials, 1=authorize/paste
	malLoginFocus    int
	malLoginURL      string
	malLoginVerifier string
	malLoginState    string
	malLoginNote     string
	malLoginCB       *mal.CallbackServer
	malClientIDIn    textinput.Model
	malSecretIn      textinput.Model
	malRedirectIn    textinput.Model
	malCodeIn        textinput.Model

	malEditID        int64
	malEditTitle     string
	malEditTotalEps  int
	malEditFocus     int // 0=status, 1=score, 2=eps
	malEditStatusIdx int
	malEditScoreIn   textinput.Model
	malEditEpsIn     textinput.Model

	// Remote Archives (Remote tab + Peek & Restore modals)
	remoteSeq          int
	remoteDir          string
	remoteLoading      bool
	remoteLoaded       bool
	remoteErr          string
	remoteWarn         string // what the listing lacks
	remotes            remotesState
	newRemote          newRemoteState
	rcloneHas          rcloneRemotes
	pick               remotePick
	browser            func(link string) error // opens links; nil for the device's
	watch              *watch.Store            // what was watched (watch.Open)
	releases           releasesState
	stats              statsState
	queue              *queue.Store                                                         // the transfers kept for after closing (nil: none)
	closing            atomic.Bool                                                          // quitting: jobs cancelled now are left, not dropped
	leftOffered        bool                                                                 // the jobs left from before were offered
	runSaved           func(context.Context, queue.Job, queue.Env, *transfer.Tracker) error // queue.Run (tests fake it)
	queuePass          queuePassState
	watchUI            watchState
	compare            compareState
	backup             backupState
	del                deleteState
	trash              trashState
	move               moveState
	second             secondState
	room               roomState
	preview            previewState
	previewWith        func(context.Context, []queue.Job, queue.Env) (*queue.Preview, error) // for tests; nil: queue.PreviewUploads
	deleting           int                                                                   // deletions going on, in the window or not
	remoteSpaceFn      func(ctx context.Context, remote string) (archive.Space, error)       // nil: archive.RemoteSpace (tests swap it)
	remoteEntries      []archive.RemoteEntry
	remoteUploads      int64 // uploadsDone when they were listed
	remoteVis          []archive.RemoteEntry
	remoteFilter       string
	remoteCur          int
	remoteOff          int
	remotePendingFocus string
	remoteShown        string // remoteDirKey of the folder whose entries are shown
	remoteAwait        string // folder being listed ahead whose answer the browser waits for
	remoteLists        remoteListCache
	remoteListFn       func(ctx context.Context, dir string, forget bool) ([]archive.RemoteEntry, error) // nil: archive.ListRemote (tests swap it)
	remotePathEdit     bool
	remoteActionMode   string // "", "mkdir", "rename"
	remoteActionCtx    string
	remotePathIn       textinput.Model
	remotePass         string // session-cached password for remote peek/restore

	peekSeq          int
	peekTarget       string
	peekName         string
	peekSize         int64
	peekLoading      bool
	peekErr          string
	peekNeedPass     bool
	peekPassIn       textinput.Model
	peekIndex        *archive.ArchiveIndex
	peekCache        map[string]*archive.ArchiveIndex
	peekCancel       context.CancelFunc
	peekDiscovered   *atomic.Int64
	peekStartedAt    time.Time
	peekOf           peekKind
	nyaaPeekSource   string           // of a torrent
	peekFolder       compare.Contents // of a folder
	peekLoose        bool             // of a folder of a remote, which isn't downloaded nor sent
	peekFor          []string         // targets to go to in there, once it was read
	peekRows         []peekRow
	peekAlbums       map[string]peekAlbum // of peekAlbumsOf, by folder
	peekAlbumsOf     *archive.ArchiveIndex
	peekHasAlbums    bool              // on the list
	peekBox          *player.Container // the same, open for their covers
	peekSelected     map[string]bool
	peekCurDir       string
	peekPendingFocus string
	peekFilter       string
	peekFilterMode   bool
	peekFilterIn     textinput.Model
	peekCur          int
	peekWas          map[string]string // where the files that were moved in there were
	edit             editState

	restoreTarget     string
	restoreName       string
	restoreSize       int64
	restoreTotal      int64 // with the container's other parts
	restoreIndex      *archive.ArchiveIndex
	restoreSelect     []string
	restorePartial    bool
	restoreForce      bool
	restoreReencode   bool
	restoreSkipSame   bool
	restoreSkipCodecs []string
	restoreHTTPInput  bool
	restoreCovers     bool
	restoreOST        bool
	restoreFromPeek   bool
	restoreFocus      int // 0=dest, 1=pass, 2=force, 3=reencode, 4=skip_codecs, [5+=http_input/covers/ost/partial]
	restoreDestIn     textinput.Model
	restorePassIn     textinput.Model

	// Encrypted rclone app-data sync modal (ModalAppSync)
	syncSeq         int
	syncFocus       int // 0=remote, 1=pass, 2=mode, 3=lists, 4=settings, 5=sessions, 6=watched, 7=releases, 8=stats, 9=conflict/force
	syncModeIdx     int // 0=merge, 1=push, 2=pull, 3=status
	syncConflictIdx int // 0=merge, 1=local, 2=remote, 3=keep-both
	syncLists       bool
	syncSettings    bool
	syncSessions    bool
	syncWatched     bool
	syncReleases    bool
	syncStats       bool
	syncForce       bool
	syncLoading     bool
	syncErr         string
	syncReport      *appsync.Report
	syncRemoteIn    textinput.Model
	syncPassIn      textinput.Model
	syncCtx         context.Context // of all syncs: ends as aniCLI closes
	syncCancel      context.CancelFunc
	auto            autoSync

	// Universal full-text detail modal ('I')
	detailsReturnModal ModalKind
	detailsTitle       string
	detailsLines       []string

	// Chrome: hit zones of the last frame, spinner & adaptive tick chain
	frame     frameInfo
	spinFrame int
	tickGen   int
	tickFast  bool
	loginCur  int // focused option on the login card

	// Command palette (Ctrl+P / ':') and confirmation dialog
	paletteIn    textinput.Model
	paletteCur   int
	paletteOff   int
	paletteItems []paletteEntry
	paletteVis   []paletteEntry
	confirm      confirmState

	// Playback in external players (P): one live session at a time
	play          playState
	playSeq       int
	playWG        sync.WaitGroup // resolve + serve lifetimes (shutdown waits)
	playResolve   func(ctx context.Context, targets []string, opts player.ResolveOptions) (*player.Library, error)
	playLauncher  func(spec string) (player.Launcher, error)
	playLaunch    func(l player.Launcher, url, mime, title string) (playProc, error)
	playLANAddrs  func() []player.ShareAddr // this device's addresses (nil = player.LANAddrs)
	playAutoLabel string                    // cached auto-detected player for the settings row
	clipOut       io.Writer                 // OSC 52 destination (nil = termOut)
	termOut       io.Writer                 // the program's terminal output (nil = stdout)
	sound         func(title, text string)  // made when a transfer ends (nil = none)
	tally         *tally.Store              // what the statistics are told (nil = nothing)
	tallied       time.Time                 // when it was told of what goes on

	// The library for phones and TVs (B)
	library        libraryState
	librarySources atomic.Pointer[library.Sources] // see shareLibrarySources
	libraryBind    string                          // "" = the local network (tests stay on this device)

	more moreKeys // the list of keys of the open window

	backTo ModalKind // the window that Esc shows again, from one that was opened there

	// Merging the tracks of different sources (M)
	mux        muxState
	muxWG      sync.WaitGroup                                                 // checks and the plans they leave open (shutdown waits)
	muxPrepare func(ctx context.Context, opts mux.Options) (*mux.Plan, error) // nil = mux.Prepare

	backupScan    func(ctx context.Context, opts backup.Options) ([]backup.Container, string, error)                                        // nil = backup.Scan
	lookSecond    func(ctx context.Context, root string, anew bool, opts archive.DeleteOptions) (*archive.SecondPlace, error)               // nil = archive.LookAtSecond
	backupList    func(ctx context.Context, folder string) (dirs []string, err error)                                                       // nil = asks Anitsu
	compareRead   func(ctx context.Context, target string, opts compare.Options) compare.Source                                             // nil = compare.Read
	compareSearch func(ctx context.Context, query string, opts compare.SearchOptions) (found []compare.Found, warnings []string, err error) // nil = compare.Search

	// Cover art of the focused anime (details panel, narrow card, V viewer)
	cover      coverState
	coverFetch func(ctx context.Context, ref coverRef, sources [][]catalog.Entry) ([]byte, string, error)
}

func Run(ctx context.Context) error {
	archive.EnableWarmServePool(true)
	archive.EnableRemoteListDaemon(true) // stopped with the pool, by CloseWarmServes
	m := NewModel(ctx)
	// Covers need the real terminal: color depth and cell pixel shape.
	m.cover.mode = detectCoverMode()
	m.cover.queryAspect = func() (float64, bool) { return termimg.CellAspect(os.Stdout.Fd()) }
	m.cover.queryFill = func() termimg.Fill {
		// Termux draws block glyphs straight from ~/.termux/font.ttf, which
		// can be shorter than the row: measure it (again on every resize, so
		// a font changed through Termux:Styling is picked up).
		font, ok := termimg.TermuxBlockFont()
		if !ok {
			return termimg.Fill{}
		}
		_, cellH, _ := termimg.CellPixels(os.Stdout.Fd())
		return font.Fill(cellH)
	}
	// Real-image covers: ask the terminal which graphics protocol it speaks
	// (milliseconds; before Bubble Tea owns the input) and draw through a
	// writer that places images where the covers' cells are.
	var caps termimg.Caps
	if mode, _ := config.NormalizeCoverGraphics(m.settings.CoverGraphics); mode != "off" && termimg.ShouldQuery(os.Getenv) {
		var err error
		caps, err = termimg.QueryTerminal(os.Stdin, os.Stdout, termimg.GraphicsQueries(termimg.QueryKitty(os.Getenv)), time.Second)
		m.cover.queried = err == nil
	}
	m.cover.detected = termimg.ChooseProtocol(caps, os.Getenv)
	m.cover.queryCell = func() (int, int, bool) {
		if w, h, ok := termimg.CellPixels(os.Stdout.Fd()); ok {
			return int(w), int(h), true
		}
		return caps.CellW, caps.CellH, caps.CellW > 0 && caps.CellH > 0
	}
	m.cover.refreshAspect()
	m.cover.gfx = newGfxStore(ctx)
	m.cover.out = newTerminalGfxWriter(os.Stdout, m.cover.gfx)
	m.termOut = m.cover.out
	m.sound = (&notify.Sound{Out: m.termOut}).Tell
	m.tally = tally.Open()
	defer func() {
		m.shutdown(3 * time.Second)
		archive.CloseWarmServes()
		if m.loginCB != nil {
			m.loginCB.Close()
		}
		if m.malLoginCB != nil {
			m.malLoginCB.Close()
		}
	}()
	p := tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
		tea.WithContext(ctx),
		tea.WithOutput(m.cover.out),
	)
	m.cover.gfx.setNotify(func() { go p.Send(msgGfxReady{}) })
	_, err := p.Run()
	return err
}

func NewModel(ctx context.Context) *Model {
	if ctx == nil {
		ctx = context.Background()
	}
	settings, _ := config.Load()
	applySettings(settings)

	loginIn := textinput.New()
	loginIn.CharLimit = 512

	filterIn := textinput.New()
	filterIn.CharLimit = 128
	filterIn.Prompt = "" // labelled by the pane ("Filter")

	gSearchIn := textinput.New()
	gSearchIn.CharLimit = 160
	gSearchIn.Prompt = "" // labelled by the pane ("› Search" / "› Nyaa:" / "› Tosho:")

	scIn := textinput.New()
	scIn.CharLimit = 160

	srIn := textinput.New()
	srIn.Placeholder = "gdrive:Animes/Backups"
	srIn.CharLimit = 256

	spIn := textinput.New()
	spIn.EchoMode = textinput.EchoPassword
	spIn.EchoCharacter = '•'
	spIn.CharLimit = 256

	slIn := textinput.New()
	slIn.CharLimit = 120

	esIn := textinput.New()
	esIn.CharLimit = 4096 // client_secret.json can be pasted

	malCID, malSec, malRedir, malCode, malScore, malEps := newMALInputs()
	remPathIn, peekPassIn, peekFiltIn, restDestIn, restPassIn := newRemoteInputs()
	dlDestIn, dlPassIn, impSrcIn, impNameIn, expDestIn := newDownloadAndListInputs()
	syncRemIn, syncPassIn := newAppSyncInputs()

	skipAdd := textinput.New()
	skipAdd.CharLimit = 128

	m := &Model{
		ctx:               ctx,
		width:             80,
		height:            24,
		settings:          settings,
		asSaved:           settings.Clone(),
		watch:             watch.Open(),
		releases:          releasesState{store: releases.Open()},
		queue:             openQueue(),
		authLoading:       true,
		tab:               TabBrowser,
		selected:          make(map[string]bool),
		skipModalSet:      make(map[string]bool),
		nyaaPage:          1,
		nyaaTitleCache:    make(map[string]string),
		browserDirFocus:   make(map[string]string),
		folderSizes:       make(map[string]cachedFolderSize),
		peekCache:         make(map[string]*archive.ArchiveIndex),
		peekSelected:      make(map[string]bool),
		loginInput:        loginIn,
		filterInput:       filterIn,
		gSearchInput:      gSearchIn,
		dlDestIn:          dlDestIn,
		dlPassIn:          dlPassIn,
		streamContainerIn: scIn,
		streamRemoteIn:    srIn,
		streamPassIn:      spIn,
		localAddIn:        newLocalAddInput(),
		importSrcIn:       impSrcIn,
		importNameIn:      impNameIn,
		exportDestIn:      expDestIn,
		skipAddIn:         skipAdd,
		saveListIn:        slIn,
		editSettingIn:     esIn,
		selAddIn:          newSelectionInput(),
		selDestIn:         newSelectionDestInput(),
		selLayoutIn:       newSelectionLayoutInput(),
		malClientIDIn:     malCID,
		malSecretIn:       malSec,
		malRedirectIn:     malRedir,
		malCodeIn:         malCode,
		malEditScoreIn:    malScore,
		malEditEpsIn:      malEps,
		remotePathIn:      remPathIn,
		peekPassIn:        peekPassIn,
		peekFilterIn:      peekFiltIn,
		edit:              editState{in: newEditInput()},
		restoreDestIn:     restDestIn,
		restorePassIn:     restPassIn,
		syncRemoteIn:      syncRemIn,
		syncPassIn:        syncPassIn,
		syncLists:         true,
		syncSettings:      true,
		syncSessions:      true,
		syncWatched:       true,
		syncReleases:      true,
		syncStats:         true,
		lastClickRow:      -1,
		paletteIn:         newPaletteInput(),
		frame:             newFrameInfo(),
		cover:             newCoverState(),
		mux:               newMuxState(settings.MuxUpload),
		compare:           newCompareState(),
		coverFetch:        fetchCoverData,
	}
	m.writeExamples()
	m.gSearchInput.Placeholder = i18n.T("Name of the anime, manga or folder")
	m.syncCtx, m.syncCancel = context.WithCancel(ctx)
	m.readSyncStatus()
	return m
}

func (m *Model) Init() tea.Cmd {
	if m.settings.LibraryEnabled && !m.startLibrary() {
		m.setToast(i18n.F("Library: %s", m.library.err), true)
	}
	return tea.Batch(
		m.cmdInitAuth(),
		m.cmdInitMAL(),
		m.cmdLoadLists(),
		m.scheduleTick(),
		m.waitWatch(),
	)
}

func (m *Model) allCatalogEntries() []catalog.Entry {
	switch {
	case len(m.wsAll) == 0:
		return m.catAll
	case len(m.catAll) == 0:
		return m.wsAll
	default:
		return catalog.MergeEntries(m.catAll, m.wsAll)
	}
}

func (m *Model) isPublicOnlyMode() bool {
	return m.client == nil || m.client.IsPublicOnly()
}

func (m *Model) cmdInitAuth() tea.Cmd {
	baseURL := m.settings.BaseURL
	ctx := m.ctx
	return func() tea.Msg {
		if config.IsWorldsubBaseURL(baseURL) {
			client := anitsu.NewPublicClient(baseURL)
			return msgInitDone{
				client:   client,
				listing:  &anitsu.DirectoryListing{Path: paths.WorldsubTargetPrefix + "/0:"},
				userName: "World Cloud",
			}
		}
		sess, err := auth.LoadSession()
		if err != nil {
			return msgInitDone{err: err}
		}
		if auth.NeedsRefresh(sess, time.Now().Unix()) {
			if refreshed, rerr := auth.Refresh(ctx, sess); rerr == nil {
				sess = refreshed
				_ = auth.SaveSession(sess)
			}
		}
		client, err := anitsu.NewClientWithSession(baseURL, sess, true)
		if err != nil {
			return msgInitDone{err: err}
		}
		listing, err := client.List(ctx, "")
		if err != nil {
			return msgInitDone{err: err}
		}
		return msgInitDone{
			client:   client,
			session:  sess,
			listing:  listing,
			userName: auth.DisplayUser(sess),
		}
	}
}

func (m *Model) cmdLoadDir(path string) tea.Cmd {
	m.browserSeq++
	seq := m.browserSeq
	client := m.client
	ctx := m.ctx
	norm := path
	if paths.IsWorldsubTarget(path) {
		norm = paths.NormalizeWorldsubTarget(path)
	}
	wsSnap := append([]catalog.Entry(nil), m.wsAll...)
	wsAlreadyLoaded := m.wsLoaded
	return func() tea.Msg {
		if norm == paths.WorldsubTargetPrefix || norm == paths.WorldsubTargetPrefix+"/0:" {
			if wsAlreadyLoaded && len(wsSnap) > 0 {
				return msgDirLoaded{
					seq:     seq,
					path:    paths.WorldsubTargetPrefix + "/0:",
					listing: catalog.WorldsubListing(wsSnap, paths.WorldsubTargetPrefix+"/0:"),
				}
			}
			entries, err := catalog.LoadOrFetchWorldsub(ctx, false, nil)
			if err != nil {
				return msgDirLoaded{seq: seq, path: paths.WorldsubTargetPrefix + "/0:", err: err}
			}
			return msgDirLoaded{
				seq:       seq,
				path:      paths.WorldsubTargetPrefix + "/0:",
				listing:   catalog.WorldsubListing(entries, paths.WorldsubTargetPrefix+"/0:"),
				wsEntries: entries,
				wsLoaded:  true,
			}
		}
		if client == nil {
			return msgDirLoaded{seq: seq, path: path, err: i18n.Error("not signed in")}
		}
		l, err := client.List(ctx, path)
		return msgDirLoaded{seq: seq, path: path, listing: l, err: err}
	}
}

func (m *Model) cmdLoadCatalog(force bool) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		entries, err := catalog.LoadOrFetch(ctx, force, nil)
		return msgCatalogLoaded{entries: entries, err: err}
	}
}

func (m *Model) cmdLoadWorldsubCatalog(force bool) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		entries, err := catalog.LoadOrFetchWorldsub(ctx, force, nil)
		return msgWorldsubCatalogLoaded{entries: entries, err: err}
	}
}

func (m *Model) cmdLoadCloudFolders(force bool) tea.Cmd {
	client := m.client
	ctx := m.ctx
	return func() tea.Msg {
		entries, err := catalog.FetchCloudFolders(ctx, force, transfer.CloudFolders(client))
		return msgCloudFoldersLoaded{entries: entries, err: err}
	}
}

func (m *Model) cmdServerSearch(seq int, query string) tea.Cmd {
	client := m.client
	ctx := m.ctx
	return func() tea.Msg {
		if client == nil {
			return msgServerSearchDone{seq: seq, query: query, err: i18n.Error("not signed in")}
		}
		res, err := client.Search(ctx, query)
		if err != nil {
			return msgServerSearchDone{seq: seq, query: query, err: err}
		}
		return msgServerSearchDone{seq: seq, query: query, results: res.Results}
	}
}

func cmdSearchDebounce(seq int, query string) tea.Cmd {
	return tea.Tick(350*time.Millisecond, func(time.Time) tea.Msg {
		return msgSearchDebounce{seq: seq, query: query}
	})
}

func (m *Model) cmdInspectVideo(seq int, target string) tea.Cmd {
	client := m.client
	ctx := m.ctx
	pt := paths.ParseTarget(target)
	if pt.Kind == paths.TargetNyaa {
		return m.cmdInspectTorrent(seq, target)
	}
	settings := m.settings
	remPass := m.effectiveRemotePassword("")
	var (
		cachedIdx *archive.ArchiveIndex
		knownSize int64
	)
	if pt.Kind == paths.TargetRemotePartial && m.peekCache != nil {
		cachedIdx = m.peekCache[pt.RemoteArchive]
		if cachedIdx != nil && cachedIdx.CipherSize > 0 {
			knownSize = cachedIdx.CipherSize
		}
	}
	if knownSize <= 0 && pt.Kind == paths.TargetRemotePartial {
		for _, re := range m.remoteEntries {
			if re.RemotePath == pt.RemoteArchive && re.Size > 0 {
				knownSize = re.Size
				break
			}
		}
	}
	return func() tea.Msg {
		switch pt.Kind {
		case paths.TargetLocal:
			probeTarget := pt.LocalPath
			if st, serr := os.Stat(probeTarget); serr == nil && st.IsDir() {
				var firstVid string
				_ = filepath.WalkDir(probeTarget, func(cur string, d fs.DirEntry, werr error) error {
					if werr != nil || d.IsDir() {
						return nil
					}
					if transfer.IsVideoFile(cur) {
						firstVid = cur
						return filepath.SkipAll
					}
					return nil
				})
				if firstVid == "" {
					return msgInspectDone{seq: seq, target: target, err: i18n.Error("no video found in the local folder")}
				}
				probeTarget = firstVid
			}
			info, err := inspect.InspectLocalWithFFprobe(ctx, probeTarget, "")
			return msgInspectDone{seq: seq, target: probeTarget, info: info, err: err}
		case paths.TargetRemotePartial:
			if remPass == "" {
				return msgInspectDone{
					seq:    seq,
					target: target,
					err:    i18n.Error("give the password in 6Rem (Peek), ANICLI_PASSWORD or default_password to inspect a remote container"),
				}
			}
			info, idx, err := archive.InspectRemoteEntry(ctx, pt.RemoteArchive, pt.InnerPath, archive.RemoteInspectOptions{
				Password:    remPass,
				Index:       cachedIdx,
				KnownSize:   knownSize,
				FFprobeBin:  settings.FFmpegBin,
				RcloneBin:   settings.RcloneBin,
				RcloneFlags: settings.RcloneFlags,
			})
			return msgInspectDone{
				seq:           seq,
				target:        target,
				archiveTarget: pt.RemoteArchive,
				archiveIndex:  idx,
				info:          info,
				err:           err,
			}
		default:
			if client == nil {
				return msgInspectDone{seq: seq, target: target, err: i18n.Error("not signed in")}
			}
			info, err := inspect.InspectRemote(ctx, client, pt.AnitsuPath)
			return msgInspectDone{seq: seq, target: pt.AnitsuPath, info: info, err: err}
		}
	}
}

func (m *Model) openInspectModal(remotePath string) tea.Cmd {
	return m.openInspectModalFrom(ModalNone, remotePath)
}

func (m *Model) openInspectModalFrom(returnModal ModalKind, remotePath string) tea.Cmd {
	if strings.TrimSpace(remotePath) == "" {
		return nil
	}
	m.inspectSeq++
	m.inspectReturnModal = returnModal
	m.inspectTarget = remotePath
	m.inspectLoading = true
	m.inspectInfo = nil
	m.inspectErr = ""
	m.modalScroll = 0
	m.modal = ModalInspect
	return m.cmdInspectVideo(m.inspectSeq, remotePath)
}

func (m *Model) openInspectPlainRemoteModal(returnModal ModalKind, remotePath string, knownSize int64) tea.Cmd {
	if strings.TrimSpace(remotePath) == "" {
		return nil
	}
	m.inspectSeq++
	seq := m.inspectSeq
	m.inspectReturnModal = returnModal
	m.inspectTarget = remotePath
	m.inspectLoading = true
	m.inspectInfo = nil
	m.inspectErr = ""
	m.modalScroll = 0
	m.modal = ModalInspect
	ctx := m.ctx
	settings := m.settings
	return func() tea.Msg {
		info, err := archive.InspectRemotePlainFile(ctx, remotePath, archive.RemoteInspectOptions{
			KnownSize:   knownSize,
			FFprobeBin:  settings.FFmpegBin,
			RcloneBin:   settings.RcloneBin,
			RcloneFlags: settings.RcloneFlags,
		})
		return msgInspectDone{seq: seq, target: remotePath, info: info, err: err}
	}
}

func (m *Model) cmdComputeSize(seq int, window ModalKind, targets []string) tea.Cmd {
	client := m.client
	ctx := m.ctx
	if window == ModalStream { // which asks for the same folders again, to see what is there already
		ctx = once.With(ctx, m.preview.asked())
	}
	tCopy := append([]string(nil), targets...)
	idxCopy := make(map[string]*archive.ArchiveIndex, len(m.peekCache))
	for k, v := range m.peekCache {
		idxCopy[k] = v
	}
	settings := m.settings
	remPass := m.effectiveRemotePassword("")
	return func() tea.Msg {
		sum, err := archive.ComputeMixedSize(ctx, client, tCopy, idxCopy, settings.RcloneBin, settings.RcloneFlags, remPass)
		return msgSizeDone{seq: seq, window: window, sum: sum, err: err}
	}
}

func (m *Model) openSizeModal(targets []string) tea.Cmd {
	if len(targets) == 0 {
		return nil
	}
	m.sizeSeq++
	m.sizeLoading = true
	m.sizeSummary = nil
	m.sizeErr = ""
	m.modalScroll = 0
	m.modal = ModalSize
	return m.cmdComputeSize(m.sizeSeq, ModalSize, targets)
}

// cacheSizesFromSummary remembers the size of the folders that were added up
// whole: those that were targets, and the ones inside them. The summary lists
// each folder with only the files that are right in it.
func (m *Model) cacheSizesFromSummary(sum inspect.SizeSummary) {
	if m.folderSizes == nil {
		m.folderSizes = make(map[string]cachedFolderSize)
	}
	if len(sum.Targets) == 1 && sum.TotalFiles > 0 {
		k := strings.Trim(sum.Targets[0], "/")
		m.folderSizes[k] = cachedFolderSize{
			Bytes:  sum.TotalBytes,
			Files:  sum.TotalFiles,
			Videos: sum.VideoFiles,
		}
	}
	target := map[string]bool{}
	for _, t := range sum.Targets {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetAnitsu {
			target[strings.Trim(pt.AnitsuPath, "/")] = true
		}
	}
	sizes := map[string]cachedFolderSize{}
	for _, sf := range sum.Subfolders {
		var up []string // the folder and those above it
		whole := 0      // how many of them, from the folder on
		for dir := strings.Trim(sf.Path, "/"); dir != "" && dir != "."; dir = path.Dir(dir) {
			if up = append(up, dir); target[dir] {
				whole = len(up)
			}
		}
		for _, dir := range up[:whole] {
			s := sizes[dir]
			s.Bytes += sf.TotalBytes
			s.Files += sf.Files
			s.Videos += sf.Videos
			sizes[dir] = s
		}
	}
	maps.Copy(m.folderSizes, sizes)
}

func (m *Model) cmdLoadLists() tea.Cmd {
	return func() tea.Msg {
		saved, err := lists.ListSaved()
		return msgListsLoaded{saved: saved, err: err}
	}
}

func (m *Model) cmdLoadListItems(p string) tea.Cmd {
	return func() tea.Msg {
		items, err := lists.Load(p)
		return msgListItemsLoaded{path: p, items: items, err: err}
	}
}

func (m *Model) cmdStartLogin() tea.Cmd {
	return func() tea.Msg {
		verifier, challenge, err := auth.PKCEPair()
		if err != nil {
			return msgToast{text: err.Error(), isErr: true}
		}
		u := auth.AuthorizeURL(challenge)
		cb, cbErr := auth.StartCallbackServer()
		note := i18n.T("Waiting for the return at localhost:3000 (or paste the URL/code below).")
		if cbErr != nil {
			note = cbErr.Error()
		}
		if berr := auth.OpenBrowser(u); berr != nil {
			note = i18n.T("Open the URL in a browser and paste the return below if it doesn't redirect.")
		}
		return msgLoginStarted{url: u, verifier: verifier, cb: cb, note: note}
	}
}

func (m *Model) cmdWaitCallback(cb *auth.CallbackServer) tea.Cmd {
	if cb == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case code := <-cb.CodeChan():
			return msgLoginCode{code: code}
		case err := <-cb.ErrChan():
			return msgLoginCode{err: err}
		case <-time.After(auth.LoginTimeout):
			return msgLoginCode{err: auth.ErrTimeout}
		}
	}
}

func (m *Model) cmdExchangeCode(code, verifier string) tea.Cmd {
	baseURL := m.settings.BaseURL
	ctx := m.ctx
	return func() tea.Msg {
		sess, err := auth.ExchangeCode(ctx, code, verifier)
		if err != nil {
			return msgLoginComplete{err: err}
		}
		if err := auth.SaveSession(sess); err != nil {
			return msgLoginComplete{err: err}
		}
		client, err := anitsu.NewClientWithSession(baseURL, sess, true)
		if err != nil {
			return msgLoginComplete{err: err}
		}
		return msgLoginComplete{session: sess, client: client}
	}
}

// Update wraps update so that, whenever a message starts something that
// animates (a load, a transfer), the slow idle tick chain is swapped for a
// fast one immediately instead of waiting up to a second.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.KeyMsg, tea.MouseMsg:
		m.touch(time.Now())
	}
	model, cmd := m.update(msg)
	archive.SetBackupRemotes(m.settings.Remotes())
	// Whatever changed focus (keys, taps, new listings, tab switches),
	// fetch the newly focused anime's cover.
	if c := m.syncCover(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	// Likewise, list ahead a remote folder the cursor rests on.
	if c := m.syncRemotePrefetch(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	// And see whether what the open window is about to bring fits.
	if c := m.syncRoom(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	// And what the upload it is about would do.
	if c := m.syncPreview(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	if m.library.srv != nil {
		m.shareLibrarySources()
	}
	if _, isTick := msg.(msgTick); !isTick && !m.tickFast && m.isAnimating() {
		cmd = tea.Batch(cmd, m.scheduleTick())
	}
	return model, cmd
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.cover.refreshAspect() // font zoom changes the cell shape
		if m.cover.out != nil {
			m.cover.out.setSize(msg.Width, msg.Height)
		}
		return m, nil

	case msgGfxReady: // a real-image cover is ready: the next frame shows it
		return m, nil

	case msgCoverDebounce:
		return m, m.onCoverDebounce(msg)

	case msgCoverLoaded:
		m.onCoverLoaded(msg)
		return m, nil

	case msgTick:
		if msg.gen != m.tickGen {
			return m, nil // superseded tick chain
		}
		m.spinFrame++
		if m.statusMsg != "" && !m.statusUntil.IsZero() && time.Now().After(m.statusUntil) {
			m.statusMsg = ""
			m.statusUntil = time.Time{}
		}
		m.queueTick(msg.t)
		m.tallyTick(msg.t)
		m.secondTick()
		m.relistLocal()
		return m, tea.Batch(m.backupTick(), m.relistRemote(), m.autoSyncTick(msg.t), m.releasesTick(msg.t), m.betterTick(msg.t), m.suggestTick(), m.statsTick(msg.t), m.scheduleTick())

	case msgToast:
		m.setToast(msg.text, msg.isErr)
		return m, nil

	case msgRoom:
		m.onRoom(msg)
		return m, nil

	case msgPreviewRest:
		if msg.seq != m.preview.seq {
			return m, nil // more was typed
		}
		return m, m.lookAhead()

	case msgPreview:
		m.onPreview(msg)
		return m, nil

	case msgPlayReady:
		return m, m.onPlayReady(msg)

	case msgMuxChecked:
		m.onMuxChecked(msg)
		return m, nil

	case msgPlayerExited:
		m.onPlayerExited(msg)
		return m, nil

	case msgPlaylistIgnored:
		return m, m.onPlaylistIgnored(msg)

	case msgPlayEnded:
		if msg.seq == m.play.seq && m.play.sess != nil {
			// Session closed from outside (job context cancelled).
			ret := m.play.returnModal
			m.stopPlay()
			if m.modal == ModalPlay {
				m.modal = ret
			}
		}
		return m, nil

	case msgInitDone:
		m.authLoading = false
		if msg.err != nil {
			m.loggedIn = false
			if !errors.Is(msg.err, auth.ErrNoSess) {
				m.loginNote = i18n.F("The last session failed: %v", msg.err)
			}
			m.loginInput.Focus()
			return m, nil
		}
		m.loggedIn = true
		m.client = msg.client
		m.userName = msg.userName
		m.applyListing(msg.listing)
		if m.isPublicOnlyMode() {
			m.setToast(i18n.T("World Cloud connected (public mode)"), false)
			m.wsLoading = true
			return m, m.cmdLoadWorldsubCatalog(false)
		}
		m.setToast(i18n.F("Connected as %s", msg.userName), false)
		// Pre-load catalog, live cloud folder index, and World Cloud index in background.
		m.catLoading = true
		m.cloudLoading = true
		m.wsLoading = true
		return m, tea.Batch(m.cmdLoadCatalog(false), m.cmdLoadCloudFolders(false), m.cmdLoadWorldsubCatalog(false))

	case msgLoginStarted:
		if m.loginCB != nil {
			m.loginCB.Close()
		}
		m.loginURL = msg.url
		m.loginVerifier = msg.verifier
		m.loginCB = msg.cb
		m.loginNote = msg.note
		m.loginInput.SetValue("")
		m.loginInput.Focus()
		return m, m.cmdWaitCallback(msg.cb)

	case msgLoginCode:
		if msg.err != nil {
			m.loginNote = i18n.F("Couldn't sign in: %s", msg.err)
			return m, nil
		}
		m.loginNote = i18n.T("Trading the code for a session...")
		return m, m.cmdExchangeCode(msg.code, m.loginVerifier)

	case msgLoginComplete:
		if m.loginCB != nil {
			m.loginCB.Close()
			m.loginCB = nil
		}
		if msg.err != nil {
			m.loginNote = i18n.F("Signing in failed: %s", msg.err)
			return m, nil
		}
		m.loggedIn = true
		m.client = msg.client
		m.userName = auth.DisplayUser(msg.session)
		m.loginURL = ""
		m.loginNote = ""
		m.dirLoading = true
		m.catLoading = true
		m.cloudLoading = true
		m.wsLoading = true
		m.setToast(i18n.T("Signed in!"), false)
		return m, tea.Batch(m.cmdLoadDir(""), m.cmdLoadCatalog(false), m.cmdLoadCloudFolders(false), m.cmdLoadWorldsubCatalog(false))

	case msgDirLoaded:
		if msg.seq != 0 && msg.seq != m.browserSeq {
			return m, nil
		}
		m.dirLoading = false
		if msg.wsLoaded {
			m.wsLoaded = true
			m.wsLoading = false
			m.wsAll = catalog.Borrow(msg.wsEntries, m.catAll)
			m.filterCatalog()
			if m.gSearchQuery != "" {
				m.rebuildGlobalSearch()
			}
		}
		if msg.err != nil {
			if paths.IsWorldsubTarget(msg.path) && len(m.wsAll) > 0 {
				if vlist := catalog.WorldsubListing(m.wsAll, msg.path); vlist != nil && len(vlist.Files) > 0 {
					m.browserFallback = ""
					m.applyListing(vlist)
					return m, nil
				}
			}
			if fb := strings.TrimSpace(m.browserFallback); fb != "" {
				m.browserFallback = ""
				return m, m.openPathLocation(fb)
			}
			m.browserPendingFocus = ""
			m.setToast(i18n.F("Couldn't open the folder: %s", msg.err), true)
			return m, nil
		}
		m.browserFallback = ""
		m.applyListing(msg.listing)
		return m, nil

	case msgCloudFoldersLoaded:
		m.cloudLoading = false
		if msg.err == nil {
			m.cloudLoaded = true
			m.cloudFolders = msg.entries
			if len(m.malRaw) > 0 {
				m.rematchMAL()
				return m, tea.Batch(m.cmdResolveMALRelations(), m.catalogChanged())
			}
			return m, m.catalogChanged()
		}
		return m, nil

	case msgRemoteListDone:
		m.handleRemoteListMsg(msg)
		return m, nil

	case msgRemotePrefetchDwell:
		return m, m.onRemotePrefetchDwell(msg)

	case msgRemotePrefetchDone:
		m.onRemotePrefetchDone(msg)
		return m, nil

	case msgRemoteFsOpDone:
		return m, m.handleRemoteFsOpMsg(msg)

	case msgRemotePeekDone:
		m.handleRemotePeekMsg(msg)
		return m, nil

	case msgCatalogLoaded:
		m.catLoading = false
		if msg.err != nil {
			m.setToast(i18n.F("Catalog not available: %s", msg.err), true)
			return m, nil
		}
		m.catLoaded = true
		m.catAll = msg.entries
		sort.Slice(m.catAll, func(i, j int) bool {
			return strings.ToLower(m.catAll[i].Title) < strings.ToLower(m.catAll[j].Title)
		})
		m.wsAll = catalog.Borrow(m.wsAll, m.catAll)
		m.filterCatalog()
		if len(m.malRaw) > 0 {
			m.rematchMAL()
		}
		if m.gSearchQuery != "" {
			m.rebuildGlobalSearch()
		}
		return m, tea.Batch(m.catalogChanged(), cmdLoadSynopses)

	case msgSynopses:
		m.synopses = msg.byID
		return m, nil

	case msgWorldsubCatalogLoaded:
		m.wsLoading = false
		if msg.err != nil {
			if m.curPath == paths.WorldsubTargetPrefix+"/0:" {
				m.dirLoading = false
				m.setToast("World Cloud: "+msg.err.Error(), true)
			}
			return m, nil
		}
		m.wsLoaded = true
		m.wsAll = catalog.Borrow(msg.entries, m.catAll)
		m.filterCatalog()
		if len(m.malRaw) > 0 {
			m.rematchMAL()
		}
		if m.gSearchQuery != "" {
			m.rebuildGlobalSearch()
		}
		if m.curPath == paths.WorldsubTargetPrefix+"/0:" || m.curPath == paths.WorldsubTargetPrefix {
			m.dirLoading = false
			m.applyListing(catalog.WorldsubListing(m.wsAll, paths.WorldsubTargetPrefix+"/0:"))
		}
		return m, m.catalogChanged()

	case msgMALInitDone:
		m.malLoading, m.malTried = false, true
		if msg.err != nil {
			if msg.client != nil {
				m.malConnected = true
				m.malClient = msg.client
				m.malUser = msg.user
			}
			return m, nil
		}
		m.malConnected = true
		m.malClient = msg.client
		m.malUser = msg.user
		m.malRaw = msg.items
		m.rematchMAL()
		return m, m.cmdResolveMALRelations()

	case msgMALListLoaded:
		m.malLoading = false
		if msg.err != nil {
			m.setToast("MAL: "+msg.err.Error(), true)
			return m, nil
		}
		m.malRaw = msg.items
		m.rematchMAL()
		m.setToast(i18n.F("MAL synced (%d anime)", len(msg.items)), false)
		return m, m.cmdResolveMALRelations()

	case msgMALRelationsResolved:
		m.malRelationsResolving = false
		if len(msg.relations) > 0 {
			m.malRelations = msg.relations
		}
		if msg.changed && len(m.malRaw) > 0 {
			m.rematchMAL()
		}
		return m, nil

	case msgMALLoginStarted:
		if m.malLoginCB != nil {
			m.malLoginCB.Close()
		}
		m.malLoginStep = 1
		m.malLoginURL = msg.url
		m.malLoginVerifier = msg.verifier
		m.malLoginState = msg.state
		m.malLoginCB = msg.cb
		m.malLoginNote = msg.note
		m.malCodeIn.SetValue("")
		m.syncMALLoginFocus()
		return m, m.cmdWaitMALCallback(msg.cb)

	case msgMALLoginCode:
		if msg.err != nil {
			m.malLoginNote = i18n.F("MAL callback error: %s", msg.err)
			return m, nil
		}
		m.malLoginNote = i18n.T("Trading the code for a MAL token...")
		return m, m.cmdExchangeMALCode(
			m.settings.EffectiveMALClientID(),
			m.settings.EffectiveMALClientSecret(),
			m.settings.MALRedirectURI,
			msg.code,
			m.malLoginVerifier,
		)

	case msgMALLoginComplete:
		if m.malLoginCB != nil {
			m.malLoginCB.Close()
			m.malLoginCB = nil
		}
		if msg.err != nil {
			m.malLoginNote = i18n.F("MAL OAuth failed: %s", msg.err)
			return m, nil
		}
		m.malConnected = true
		m.malClient = msg.client
		m.malUser = msg.user
		m.malLoading = true
		m.modal = ModalNone
		m.setToast(i18n.F("MyAnimeList connected (@%s)!", nonEmptyStr(msg.user, "MAL")), false)
		return m, m.cmdLoadMALList()

	case msgMALUpdated:
		if msg.err != nil {
			m.setToast(i18n.F("Couldn't update MAL: %s", msg.err), true)
			return m, nil
		}
		if msg.deleted {
			kept := m.malRaw[:0]
			for _, it := range m.malRaw {
				if it.Node.ID != msg.malID {
					kept = append(kept, it)
				}
			}
			m.malRaw = kept
			m.rematchMAL()
			m.setToast(i18n.F("MAL: removed (%s)", msg.title), false)
			return m, nil
		}
		found := false
		for i := range m.malRaw {
			if m.malRaw[i].Node.ID == msg.malID {
				m.malRaw[i].ListStatus = msg.status
				found = true
				break
			}
		}
		if !found {
			m.malRaw = append([]mal.UserAnimeItem{{
				Node:       mal.AnimeNode{ID: msg.malID, Title: msg.title, NumEpisodes: m.malEditTotalEps},
				ListStatus: msg.status,
			}}, m.malRaw...)
		}
		m.rematchMAL()
		m.setToast(i18n.F("MAL saved: %s (%s ★%d)", msg.title, mal.StatusLabel(msg.status.Status), msg.status.Score), false)
		return m, nil

	case msgSearchDebounce:
		if msg.seq != m.gSearchSeq || strings.TrimSpace(msg.query) == "" {
			return m, nil
		}
		if m.client == nil {
			return m, nil
		}
		m.gSearchLoading = true
		m.gSearchErr = ""
		return m, m.cmdServerSearch(msg.seq, msg.query)

	case msgServerSearchDone:
		if msg.seq != m.gSearchSeq {
			return m, nil
		}
		m.gSearchLoading = false
		if msg.err != nil {
			m.gSearchErr = msg.err.Error()
			m.gSearchServer = nil
		} else {
			m.gSearchErr = ""
			m.gSearchServer = msg.results
		}
		m.rebuildGlobalSearch()
		return m, nil

	case msgListsLoaded:
		if msg.err == nil {
			m.savedLists = msg.saved
			if m.listCur >= len(m.savedLists) && len(m.savedLists) > 0 {
				m.listCur = len(m.savedLists) - 1
			}
			if len(m.savedLists) > 0 {
				return m, m.cmdLoadListItems(m.savedLists[m.listCur].Path)
			}
			m.listPreview = nil
			m.listPath = ""
		}
		return m, nil

	case msgListItemsLoaded:
		if msg.err == nil {
			m.listPath = msg.path
			m.listPreview = msg.items
		}
		return m, nil

	case msgAppSyncDone:
		return m, m.handleAppSyncDone(msg)

	case msgAutoSynced:
		return m, m.onAutoSynced(msg)

	case msgReleases:
		return m, m.onReleases(msg)

	case msgReleaseAnime:
		m.onReleaseAnime(msg)
		return m, nil

	case msgReleaseAdded:
		return m, m.onReleaseAdded(msg)

	case msgSuggestions:
		m.onSuggestions(msg)
		return m, nil

	case msgSuggestedAdded:
		return m, m.onSuggestedAdded(msg)

	case msgWatchEvent:
		return m, m.handleWatchEvent(msg.ev)

	case msgWatchNext:
		m.handleWatchNext(msg)
		return m, nil
	case msgWatchMAL:
		m.handleWatchMAL(msg)
		return m, nil

	case msgCompareRead:
		return m, m.handleCompareRead(msg)

	case msgCompareWant:
		if msg.seq == m.compare.seq && msg.wantSeq == m.compare.wantSeq {
			m.compare.want = msg.episodes
		}
		return m, nil

	case msgStats:
		m.handleStats(msg)
		return m, nil

	case msgBackup:
		return m, m.handleBackup(msg)

	case msgSortBackup:
		return m, m.handleSortBackup(msg)

	case msgBackupFolders:
		return m, m.handleBackupFolders(msg)

	case msgUpgrades:
		return m, m.handleUpgrades(msg)
	case msgLookedInside:
		return m, m.handleLookedInside(msg)
	case msgBetter:
		return m, m.handleBetter(msg)
	case msgDeleteFound:
		m.handleDeleteFound(msg)
		return m, nil

	case msgDeleted:
		return m, m.handleDeleted(msg)

	case msgSecondFound:
		m.handleSecondFound(msg)
		return m, nil

	case msgSecondSeen:
		m.handleSecondSeen(msg)
		return m, nil

	case msgEdited:
		m.handleEdited(msg)
		return m, nil

	case msgMoveFound:
		m.handleMoveFound(msg)
		return m, nil

	case msgTrashFound:
		return m, m.handleTrashFound(msg)

	case msgTrashRead:
		m.handleTrashRead(msg)
		return m, nil

	case msgUntrashFound:
		m.handleUntrashFound(msg)
		return m, nil

	case msgTrashTaken:
		return m, m.handleTrashTaken(msg)

	case msgTrashEmptied:
		return m, m.handleTrashEmptied(msg)

	case msgCompareSeaDex:
		return m, m.handleCompareSeaDex(msg)

	case msgCompareFound:
		return m, m.handleCompareFound(msg)

	case msgRemoteRoom:
		if msg.seq == m.remotes.seq {
			m.remotes.room = msg.room
		}
		return m, nil

	case msgRcloneRemotes:
		m.rcloneRemotesMsg(msg)
		return m, nil

	case msgNewRemoteKnown, msgNewRemoteLogin, msgNewRemotePasted, msgNewRemoteToken, msgNewRemoteMade, msgNewRemoteDoubts:
		return m, m.newRemoteMsg(msg)

	case msgNyaaSearchDone:
		m.handleNyaaSearchDone(msg)
		return m, nil

	case msgNyaaPeekDone:
		m.handleNyaaPeekDone(msg)
		return m, nil

	case msgFolderPeek:
		m.handleFolderPeek(msg)
		return m, nil

	case msgToshoSearchDone:
		m.handleToshoSearchDone(msg)
		return m, nil

	case msgInspectDone:
		if msg.seq != m.inspectSeq {
			return m, nil
		}
		m.inspectLoading = false
		if msg.archiveTarget != "" && msg.archiveIndex != nil {
			if m.peekCache == nil {
				m.peekCache = make(map[string]*archive.ArchiveIndex)
			}
			m.peekCache[msg.archiveTarget] = msg.archiveIndex
		}
		if msg.err != nil {
			m.inspectErr = msg.err.Error()
			m.inspectInfo = nil
		} else {
			info := msg.info
			m.inspectInfo = &info
			m.inspectErr = ""
			if info.FolderTotalBytes > 0 && msg.target != "" {
				k := strings.Trim(msg.target, "/")
				m.folderSizes[k] = cachedFolderSize{
					Bytes:  info.FolderTotalBytes,
					Files:  info.FolderFileCount,
					Videos: info.FolderVideoCount,
				}
			}
		}
		return m, nil

	case msgSizeDone:
		switch msg.window {
		case ModalSize:
			if msg.seq != m.sizeSeq {
				return m, nil
			}
			m.sizeLoading = false
			if msg.err != nil {
				m.sizeErr = msg.err.Error()
				m.sizeSummary = nil
			} else {
				s := msg.sum
				m.sizeSummary = &s
				m.sizeErr = ""
				m.cacheSizesFromSummary(s)
			}
		case ModalStream:
			if msg.seq != m.streamSizeSeq {
				return m, nil
			}
			m.streamSizeLoading = false
			if msg.err == nil {
				s := msg.sum
				m.streamSizeSum = &s
				m.cacheSizesFromSummary(s)
			}
		case ModalDownload:
			if msg.seq != m.dlSizeSeq {
				return m, nil
			}
			m.dlSizing = false
			if msg.err == nil {
				m.dlBytes, m.dlLargest = msg.sum.TotalBytes, msg.sum.MaxVideoBytes
				m.cacheSizesFromSummary(msg.sum)
			}
		}
		return m, nil

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		was := m.remoteField()
		next, cmd := m.handleKey(msg)
		if now := m.remoteField(); now != "" && now != was {
			m.pick = remotePick{}
			cmd = tea.Batch(cmd, m.cmdRcloneRemotes())
		}
		return next, cmd
	}

	return m, nil
}

func (m *Model) applyListing(l *anitsu.DirectoryListing) {
	if l == nil {
		return
	}
	m.curPath = strings.Trim(l.Path, "/")
	files := append([]anitsu.FileInfo(nil), l.Files...)
	sort.Slice(files, func(i, j int) bool {
		if files[i].IsDirectory != files[j].IsDirectory {
			return files[i].IsDirectory
		}
		return paths.NaturalCompare(files[i].Name, files[j].Name) < 0
	})
	if m.curPath == "" && !m.isPublicOnlyMode() {
		wsRootName := paths.WorldsubTargetPrefix + "/0:"
		hasWS := false
		for _, f := range files {
			if f.Name == wsRootName {
				hasWS = true
				break
			}
		}
		if !hasWS {
			files = append([]anitsu.FileInfo{{Name: wsRootName, IsDirectory: true}}, files...)
		}
	}
	m.allFiles = files
	m.browserCur = 0
	m.browserOff = 0
	m.filterBrowser()
	m.applyPendingBrowserFocus()
}

func (m *Model) applyPendingBrowserFocus() {
	target := strings.TrimSpace(m.browserPendingFocus)
	m.browserPendingFocus = ""
	if target == "" {
		return
	}
	idx := findBrowserEntryIndex(m.visFiles, target)
	if idx < 0 && m.browserDirFocus != nil {
		if fb := m.browserDirFocus[m.curPath]; fb != "" && fb != target {
			idx = findBrowserEntryIndex(m.visFiles, fb)
		}
	}
	if idx >= 0 {
		m.browserCur = idx
		m.browserOff = max(0, idx-2)
	}
}

func findBrowserEntryIndex(files []anitsu.FileInfo, name string) int {
	for i, f := range files {
		if f.Name == name {
			return i
		}
	}
	for i, f := range files {
		if strings.EqualFold(f.Name, name) {
			return i
		}
	}
	return -1
}

// splitRemoteParent splits "Animes/Letra R/Re-Zero" into ("Animes/Letra R", "Re-Zero"),
// and "Animes" into ("", "Animes").
func splitRemoteParent(p string) (parent, leaf string) {
	trimmed := strings.Trim(strings.TrimSpace(p), "/")
	if trimmed == "" {
		return "", ""
	}
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		return trimmed[:idx], trimmed[idx+1:]
	}
	return "", trimmed
}

// looksLikeFilePath identifies common media, subtitle, image, document, and
// archive file extensions without misclassifying folders containing dots
// (such as "Dr. Stone" or "Re:Zero v2.0").
func looksLikeFilePath(p string) bool {
	_, leaf := splitRemoteParent(p)
	dot := strings.LastIndexByte(leaf, '.')
	if dot <= 0 || dot == len(leaf)-1 {
		return false
	}
	ext := strings.ToLower(leaf[dot:])
	switch ext {
	case ".mkv", ".mp4", ".avi", ".webm", ".mov", ".m4v", ".ts", ".m2ts", ".mpg", ".mpeg", ".wmv", ".flv", ".ogm",
		".flac", ".mp3", ".aac", ".m4a", ".opus", ".ogg", ".wav", ".ac3", ".dts", ".mka",
		".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup", ".pgs",
		".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".svg",
		".nfo", ".txt", ".md", ".xml", ".json", ".sfv", ".md5", ".sha256",
		".zip", ".rar", ".7z", ".tar", ".gz", ".xz", ".bz2", ".enc",
		".cbz", ".cbr", ".pdf", ".epub", ".ttf", ".otf", ".ttc":
		return true
	}
	return false
}

// openAnyTargetLocation navigates to the source tab and entry corresponding to any
// mixed target (Anitsu, Local file/dir, or Remote .tar.enc archive/partial).
func (m *Model) openAnyTargetLocation(rawTarget string, enterIfDir bool) tea.Cmd {
	pt := paths.ParseTarget(rawTarget)
	switch pt.Kind {
	case paths.TargetLocal:
		return m.openLocalLocation(pt.LocalPath, enterIfDir)
	case paths.TargetRemotePartial:
		parent, archName := archive.SplitRemoteParent(pt.RemoteArchive)
		m.modal = ModalNone
		m.tab = TabRemote
		if parent != "" {
			return m.loadRemoteDirFocus(parent, archName)
		}
		m.setToast(i18n.F("Remote: %s", pt.RemoteArchive), false)
		return nil
	case paths.TargetNyaa:
		return m.startNyaaPeek(pt.NyaaSource, m.nyaaTitleCache[rawTarget], 0)
	default:
		if enterIfDir {
			return m.openPathInBrowser(pt.AnitsuPath, looksLikeFilePath(pt.AnitsuPath))
		}
		return m.openPathLocation(pt.AnitsuPath)
	}
}

// openPathLocation switches to TabBrowser and opens the containing directory of
// target, focusing the cursor directly on target's entry name.
func (m *Model) openPathLocation(target string) tea.Cmd {
	trimmed := strings.Trim(strings.TrimSpace(target), "/")
	if trimmed == "" {
		return nil
	}
	parent, leaf := splitRemoteParent(trimmed)
	m.modal = ModalNone
	m.tab = TabBrowser
	m.gSearchFocused = false
	m.gSearchInput.Blur()
	m.filterActive = false
	m.filterInput.Blur()
	m.browserFilter = ""
	m.filterInput.SetValue("")
	m.browserFallback = ""
	m.browserPendingFocus = leaf
	if m.curPath == parent && len(m.allFiles) > 0 && !m.dirLoading {
		m.filterBrowser()
		if findBrowserEntryIndex(m.visFiles, leaf) >= 0 {
			m.applyPendingBrowserFocus()
			m.setToast(i18n.F("Opened: %s", leaf), false)
			return nil
		}
	}
	m.dirLoading = true
	return m.cmdLoadDir(parent)
}

// openPathInBrowser switches to TabBrowser and opens target as a directory.
// If isKnownFile is true, or if listing target fails (because target is a file),
// it automatically opens the parent directory with the cursor on that file.
func (m *Model) openPathInBrowser(target string, isKnownFile bool) tea.Cmd {
	trimmed := strings.Trim(strings.TrimSpace(target), "/")
	if trimmed == "" {
		return nil
	}
	if isKnownFile {
		return m.openPathLocation(trimmed)
	}
	m.modal = ModalNone
	m.tab = TabBrowser
	m.gSearchFocused = false
	m.gSearchInput.Blur()
	m.filterActive = false
	m.filterInput.Blur()
	m.browserFilter = ""
	m.filterInput.SetValue("")
	m.browserPendingFocus = ""
	m.browserFallback = trimmed
	m.dirLoading = true
	return m.cmdLoadDir(trimmed)
}

// openSearchWithQuery jumps to TabSearch pre-filled with query and immediately
// triggers both local catalog and live Anitsu Cloud search.
func (m *Model) openSearchWithQuery(query string) tea.Cmd {
	q := strings.TrimSpace(query)
	if m.tab != TabSearch {
		m.prevTab = m.tab
	}
	m.modal = ModalNone
	m.tab = TabSearch
	m.filterActive = false
	m.filterInput.Blur()
	m.gSearchFocused = false
	m.gSearchInput.Blur()
	m.gSearchInput.SetValue(q)
	m.gSearchQuery = q
	m.gSearchServer = nil
	m.gSearchErr = ""
	m.gSearchCur = 0
	m.gSearchOff = 0
	m.rebuildGlobalSearch()
	var cmds []tea.Cmd
	if !m.catLoaded && !m.catLoading && !m.isPublicOnlyMode() {
		m.catLoading = true
		cmds = append(cmds, m.cmdLoadCatalog(false))
	}
	if !m.wsLoaded && !m.wsLoading {
		m.wsLoading = true
		cmds = append(cmds, m.cmdLoadWorldsubCatalog(false))
	}
	if q != "" && m.client != nil && !m.isPublicOnlyMode() {
		m.gSearchSeq++
		m.gSearchLoading = true
		cmds = append(cmds, m.cmdServerSearch(m.gSearchSeq, q))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *Model) filterBrowser() {
	q := strings.TrimSpace(m.browserFilter)
	if q == "" {
		m.visFiles = m.allFiles
	} else {
		var out []anitsu.FileInfo
		for _, f := range m.allFiles {
			if catalog.Matches(f.Name, q) {
				out = append(out, f)
			}
		}
		m.visFiles = out
	}
	if m.browserCur >= len(m.visFiles) {
		m.browserCur = max(0, len(m.visFiles)-1)
	}
}

// catBase is the catalog by letter and by what was typed.
func (m *Model) catBase() []catalog.Entry {
	base := m.allCatalogEntries()
	if m.catLetter != 0 {
		base = catalog.FilterByLetter(base, m.catLetter)
	}
	if q := strings.TrimSpace(m.catFilter); q != "" {
		base = catalog.Search(base, q)
	}
	return base
}

func (m *Model) filterCatalog() {
	m.catVis = m.catPicked.Pick(m.catBase())
	if m.catCur >= len(m.catVis) {
		m.catCur = max(0, len(m.catVis)-1)
	}
}

func (m *Model) rebuildGlobalSearch() {
	q := strings.TrimSpace(m.gSearchQuery)
	if q == "" {
		m.gSearchHits = nil
		m.gSearchCur = 0
		m.gSearchOff = 0
		return
	}
	localHits := catalog.Search(m.allCatalogEntries(), q)
	if len(localHits) > 200 {
		localHits = localHits[:200]
	}
	srv := make([]catalog.ServerHit, len(m.gSearchServer))
	for i, r := range m.gSearchServer {
		srv[i] = catalog.ServerHit{Name: r.Name, Path: r.Path, Kind: r.Kind}
	}
	m.gSearchHits = catalog.MergeSearch(q, localHits, srv)
	if m.gSearchCur >= len(m.gSearchHits) {
		m.gSearchCur = max(0, len(m.gSearchHits)-1)
	}
}

func (m *Model) ensureMALIndexLoaded() tea.Cmd {
	var cmds []tea.Cmd
	if !m.catLoaded && !m.catLoading && !m.isPublicOnlyMode() {
		m.catLoading = true
		cmds = append(cmds, m.cmdLoadCatalog(false))
	}
	if !m.wsLoaded && !m.wsLoading {
		m.wsLoading = true
		cmds = append(cmds, m.cmdLoadWorldsubCatalog(false))
	}
	if !m.cloudLoaded && !m.cloudLoading && m.client != nil && !m.isPublicOnlyMode() {
		m.cloudLoading = true
		cmds = append(cmds, m.cmdLoadCloudFolders(false))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *Model) openGlobalSearch() tea.Cmd {
	if m.tab != TabSearch {
		m.prevTab = m.tab
	}
	m.tab = TabSearch
	m.filterActive = false
	m.filterInput.Blur()
	m.gSearchInput.Placeholder = i18n.T(m.searchExample())
	m.gSearchFocused = true
	m.gSearchInput.Focus()
	var cmds []tea.Cmd
	if !m.catLoaded && !m.catLoading && !m.isPublicOnlyMode() {
		m.catLoading = true
		cmds = append(cmds, m.cmdLoadCatalog(false))
	}
	if !m.wsLoaded && !m.wsLoading {
		m.wsLoading = true
		cmds = append(cmds, m.cmdLoadWorldsubCatalog(false))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *Model) activeSearchTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
		return []string{m.gSearchHits[m.gSearchCur].Path}
	}
	return nil
}

// quitCmd asks for confirmation when transfers are still running, since
// quitting cancels them (a 50 GB upload should not die to a stray 'q').
func (m *Model) quitCmd() tea.Cmd {
	active, _ := m.activeTransferSummary()
	watching := m.library.srv != nil && m.library.srv.Stats().Active > 0
	if active == 0 && !watching && m.deleting == 0 {
		return m.leave()
	}
	var lines []string
	playing := 0
	if m.play.job != nil && !m.play.job.Done {
		playing = 1
	}
	saved, lost := m.quitting()
	if saved > 0 {
		lines = append(lines, i18n.F("%d transfer(s) stop now and go on the next time you open aniCLI (or with anicli queue run).", saved))
	}
	if lost > 0 {
		lines = append(lines, i18n.F("%d joining(s) of tracks (mux) will be cancelled.", lost))
	}
	if playing > 0 {
		lines = append(lines, i18n.T("The playback ▶ under way will end (the player loses its connection)."))
	}
	if watching {
		lines = append(lines, i18n.T("Someone is watching through the library: the video will stop."))
	}
	if m.deleting > 0 {
		lines = append(lines, i18n.T("It is still deleting, moving or restoring what you asked for: what is left stays as it is."))
	}
	m.openConfirm(confirmState{
		title: i18n.T("Quit aniCLI?"),
		lines: append(lines,
			i18n.T("Ctrl+C again quits at once."),
		),
		yesLabel:  i18n.T("Quit"),
		noLabel:   i18n.T("Go on"),
		danger:    true,
		forceQuit: true,
		onYes:     m.leave,
	})
	return nil
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		if m.modal == ModalLeaving || m.modal == ModalConfirm && m.confirm.forceQuit {
			m.cancelAllJobs()
			return m, tea.Quit
		}
		return m, m.quitCmd()
	}

	// Auth screen keys
	if !m.loggedIn {
		if m.authLoading {
			if key == "q" {
				m.cancelAllJobs()
				return m, tea.Quit
			}
			return m, nil
		}
		if m.modal == ModalAppSync {
			return m.handleModalKey(msg)
		}
		if m.loginVerifier != "" {
			switch key {
			case "esc":
				m.cancelAllJobs()
				return m, tea.Quit
			case "enter":
				raw := strings.TrimSpace(m.loginInput.Value())
				if raw == "" {
					return m, m.cmdStartLogin()
				}
				code, err := auth.ExtractCodeFromInput(raw)
				if err != nil {
					m.loginNote = i18n.F("Invalid input: %s", err)
					return m, nil
				}
				m.loginNote = i18n.T("Trading the code for a session...")
				return m, m.cmdExchangeCode(code, m.loginVerifier)
			}
			var cmd tea.Cmd
			m.loginInput, cmd = m.loginInput.Update(msg)
			return m, cmd
		}
		opts := loginOptions()
		switch key {
		case "up", "k", "shift+tab":
			m.loginCur = (m.loginCur + len(opts) - 1) % len(opts)
			return m, nil
		case "down", "j", "tab":
			m.loginCur = (m.loginCur + 1) % len(opts)
			return m, nil
		case "enter", " ":
			key = opts[m.loginCur%len(opts)].key
		}
		switch key {
		case "enter":
			return m, m.cmdStartLogin()
		case "w", "W":
			return m, m.enterWorldsubPublicMode()
		case "y", "Y":
			m.openAppSyncModal(true)
			return m, nil
		case "q", "esc":
			m.cancelAllJobs()
			return m, tea.Quit
		}
		return m, nil
	}

	// Modals take priority
	if m.modal != ModalNone {
		return m.handleModalKey(msg)
	}
	m.backTo = ModalNone

	// Global Search input focused (Search tab)
	if m.tab == TabSearch && m.gSearchFocused {
		switch key {
		case "ctrl+s":
			return m, m.setSearchSource((m.searchSource + 1) % searchSourceCount)
		case "esc":
			m.gSearchFocused = false
			m.gSearchInput.Blur()
			return m, nil
		case "down":
			// Move directly into results list
			m.gSearchFocused = false
			m.gSearchInput.Blur()
			return m, nil
		case "enter":
			m.gSearchFocused = false
			m.gSearchInput.Blur()
			q := strings.TrimSpace(m.gSearchInput.Value())
			if m.searchSource == searchNyaa {
				if looksLikeDirectNyaaInput(q) {
					return m, m.startNyaaPeek(q, q, 0)
				}
				m.nyaaPage = 1
				return m, m.cmdNyaaSearch(q)
			}
			if m.searchSource == searchTosho {
				if looksLikeDirectToshoInput(q) {
					return m, m.startNyaaPeek(q, q, 0)
				}
				m.tosho.page = 1
				return m, m.cmdToshoSearch(q, false)
			}
			m.gSearchQuery = q
			m.gSearchCur = 0
			m.gSearchOff = 0
			m.rebuildGlobalSearch()
			if q != "" && m.client != nil {
				m.gSearchSeq++
				m.gSearchLoading = true
				m.gSearchErr = ""
				return m, m.cmdServerSearch(m.gSearchSeq, q)
			}
			return m, nil
		default:
			prev := m.gSearchInput.Value()
			var cmd tea.Cmd
			m.gSearchInput, cmd = m.gSearchInput.Update(msg)
			if isTorrentSearchSource(m.searchSource) {
				return m, cmd
			}
			q := strings.TrimSpace(m.gSearchInput.Value())
			if m.gSearchInput.Value() != prev {
				m.gSearchQuery = q
				m.gSearchServer = nil
				m.gSearchErr = ""
				m.gSearchCur = 0
				m.gSearchOff = 0
				m.rebuildGlobalSearch()
				m.gSearchSeq++
				if q == "" {
					m.gSearchLoading = false
					return m, cmd
				}
				return m, tea.Batch(cmd, cmdSearchDebounce(m.gSearchSeq, q))
			}
			return m, cmd
		}
	}

	// Remote path switcher & Local custom path/folder inputs focused
	if m.tab == TabRemote && (m.remotePathEdit || m.remoteActionMode != "") {
		return m.handleRemoteKey(msg)
	}
	if m.tab == TabLocal && (m.localAddMode || m.localActionMode != "") {
		return m.handleLocalKey(msg)
	}

	// Local in-tab filter input active (Browse 'f', Catalog '/', Remote 'f', Local 'f')
	if m.filterActive {
		switch key {
		case "esc":
			m.filterActive = false
			m.filterInput.SetValue("")
			m.filterInput.Blur()
			if m.tab == TabBrowser {
				m.browserFilter = ""
				m.filterBrowser()
			} else if m.tab == TabCatalog {
				m.catFilter = ""
				m.filterCatalog()
			} else if m.tab == TabMAL {
				m.malFilter = ""
				m.filterMAL()
			} else if m.tab == TabRemote {
				m.remoteFilter = ""
				m.filterRemoteEntries()
			} else if m.tab == TabLocal {
				m.localFilter = ""
				m.filterLocalEntries()
			}
			return m, nil
		case "enter":
			m.filterActive = false
			m.filterInput.Blur()
			return m, nil
		default:
			var cmd tea.Cmd
			m.filterInput, cmd = m.filterInput.Update(msg)
			if m.tab == TabBrowser {
				m.browserFilter = m.filterInput.Value()
				m.filterBrowser()
			} else if m.tab == TabCatalog {
				m.catFilter = m.filterInput.Value()
				m.filterCatalog()
			} else if m.tab == TabMAL {
				m.malFilter = m.filterInput.Value()
				m.filterMAL()
			} else if m.tab == TabRemote {
				m.remoteFilter = m.filterInput.Value()
				m.filterRemoteEntries()
			} else if m.tab == TabLocal {
				m.localFilter = m.filterInput.Value()
				m.filterLocalEntries()
			}
			return m, cmd
		}
	}

	// Global navigation keys
	switch key {
	case "q":
		return m, m.quitCmd()
	case "ctrl+p", ":":
		m.openPalette()
		return m, nil
	case "?":
		m.modalScroll = 0
		m.modal = ModalHelp
		return m, nil
	case "e":
		m.openSelectionModal()
		return m, nil
	case "Y":
		m.openAppSyncModal(false)
		return m, nil
	case "I":
		m.openTabFullDetails()
		return m, nil
	case "V":
		m.openCoverModal()
		return m, nil
	case "M":
		hand, marked := m.muxHand()
		m.openMux(ModalNone, hand, marked)
		return m, nil
	case "B":
		m.openLibrary()
		return m, nil
	case "W":
		m.openWatch()
		return m, nil
	case "L":
		return m, m.openReleases()
	case "H":
		return m, m.openStats()
	case "F":
		hand, _ := m.muxHand()
		return m, m.openCompare(hand)
	case "D":
		return m, m.openBackup()
	case "N":
		return m, m.openNyaaSearch()
	case "A":
		return m, m.openToshoSearch()
	case "U":
		if m.tab == TabLocal {
			return m.handleLocalKey(msg)
		}
		return m, m.activateTab(TabLocal)
	case "ctrl+f":
		return m, m.openGlobalSearch()
	case "/":
		if m.tab == TabCatalog {
			m.filterActive = true
			m.filterInput.Placeholder = i18n.T("Filter the catalog...")
			m.filterInput.SetValue(m.catFilter)
			m.filterInput.Focus()
			return m, nil
		}
		if m.tab == TabMAL && m.malConnected {
			m.filterActive = true
			m.filterInput.Placeholder = i18n.T("Filter the MAL list...")
			m.filterInput.SetValue(m.malFilter)
			m.filterInput.Focus()
			return m, nil
		}
		if m.tab == TabRemote {
			m.filterActive = true
			m.filterInput.Placeholder = i18n.T("Filter remote files...")
			m.filterInput.SetValue(m.remoteFilter)
			m.filterInput.Focus()
			return m, nil
		}
		if m.tab == TabLocal {
			m.filterActive = true
			m.filterInput.Placeholder = i18n.T("Filter local files...")
			m.filterInput.SetValue(m.localFilter)
			m.filterInput.Focus()
			return m, nil
		}
		return m, m.openGlobalSearch()
	case "1":
		return m, m.activateTab(TabBrowser)
	case "2":
		return m, m.openGlobalSearch()
	case "3":
		return m, m.activateTab(TabCatalog)
	case "4":
		return m, m.activateTab(TabMAL)
	case "5":
		return m, m.activateTab(TabLists)
	case "6":
		return m, m.activateTab(TabRemote)
	case "7":
		return m, m.activateTab(TabLocal)
	case "8":
		return m, m.activateTab(TabTransfers)
	case "9":
		return m, m.activateTab(TabSettings)
	case "tab":
		return m, m.activateTab(Tab((int(m.tab) + 1) % tabCount))
	case "shift+tab":
		return m, m.activateTab(Tab((int(m.tab) + tabCount - 1) % tabCount))
	}

	switch m.tab {
	case TabBrowser:
		return m.handleBrowserKey(key)
	case TabSearch:
		return m.handleSearchKey(key)
	case TabCatalog:
		return m.handleCatalogKey(key)
	case TabMAL:
		return m.handleMALKey(key)
	case TabLists:
		return m.handleListsKey(key)
	case TabRemote:
		return m.handleRemoteKey(msg)
	case TabLocal:
		return m.handleLocalKey(msg)
	case TabTransfers:
		return m.handleTransfersKey(key)
	case TabSettings:
		return m.handleSettingsKey(key)
	}
	return m, nil
}

func (m *Model) activateTab(t Tab) tea.Cmd {
	if t == TabSearch {
		return m.openGlobalSearch()
	}
	m.gSearchFocused = false
	m.gSearchInput.Blur()
	m.tab = t
	switch t {
	case TabCatalog:
		var cmds []tea.Cmd
		if !m.catLoaded && !m.catLoading && !m.isPublicOnlyMode() {
			m.catLoading = true
			cmds = append(cmds, m.cmdLoadCatalog(false))
		}
		if !m.wsLoaded && !m.wsLoading {
			m.wsLoading = true
			cmds = append(cmds, m.cmdLoadWorldsubCatalog(false))
		}
		if len(cmds) > 0 {
			return tea.Batch(cmds...)
		}
	case TabMAL:
		return m.ensureMALIndexLoaded()
	case TabLists:
		return m.cmdLoadLists()
	case TabRemote:
		return m.ensureRemoteLoaded()
	case TabLocal:
		if m.localLoaded { // others change it, too
			m.reloadLocal()
		}
		m.ensureLocalLoaded()
	}
	return nil
}

func (m *Model) handleSearchKey(key string) (tea.Model, tea.Cmd) {
	if key == "ctrl+s" {
		return m, m.setSearchSource((m.searchSource + 1) % searchSourceCount)
	}
	switch m.searchSource {
	case searchNyaa:
		return m.handleNyaaListKey(key)
	case searchTosho:
		return m.handleToshoListKey(key)
	}
	switch key {
	case "t":
		return m, m.setSearchSource(m.torrentSourceForT())
	case "f":
		m.gSearchFocused = true
		m.gSearchInput.Focus()
	case "i":
		if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
			return m, m.openInspectModal(m.gSearchHits[m.gSearchCur].Path)
		}
	case "esc":
		if m.gSearchQuery != "" {
			m.gSearchQuery = ""
			m.gSearchInput.SetValue("")
			m.gSearchServer = nil
			m.gSearchHits = nil
			m.gSearchErr = ""
			m.gSearchLoading = false
			m.gSearchCur = 0
			m.gSearchOff = 0
		} else {
			m.tab = m.prevTab
		}
	case "up", "k":
		if m.gSearchCur > 0 {
			m.gSearchCur--
		} else {
			m.gSearchFocused = true
			m.gSearchInput.Focus()
		}
	case "down", "j":
		if m.gSearchCur+1 < len(m.gSearchHits) {
			m.gSearchCur++
		}
	case "pgup":
		m.gSearchCur = max(0, m.gSearchCur-10)
	case "pgdown":
		m.gSearchCur = min(max(0, len(m.gSearchHits)-1), m.gSearchCur+10)
	case "g":
		m.gSearchCur = 0
	case "G":
		m.gSearchCur = max(0, len(m.gSearchHits)-1)
	case "r":
		if m.gSearchQuery != "" && m.client != nil {
			m.gSearchSeq++
			m.gSearchLoading = true
			m.gSearchErr = ""
			return m, m.cmdServerSearch(m.gSearchSeq, m.gSearchQuery)
		}
	case " ":
		if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
			m.toggleSelected(m.gSearchHits[m.gSearchCur].Path)
			if m.gSearchCur+1 < len(m.gSearchHits) {
				m.gSearchCur++
			}
		}
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
	case "enter", "l", "right":
		if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
			hit := m.gSearchHits[m.gSearchCur]
			isFile := strings.EqualFold(hit.Kind, "file") || strings.EqualFold(hit.Kind, "arquivo") || looksLikeFilePath(hit.Path)
			return m, m.openPathInBrowser(hit.Path, isFile)
		}
	case "o", "O":
		if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
			return m, m.openPathLocation(m.gSearchHits[m.gSearchCur].Path)
		}
	case "d", "s", "v", "w", "P":
		targets := m.activeSearchTargets()
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, true, len(m.selected) > 0)
			return m, cmd
		}
	case "b":
		m.watchedFromSearch()
	case "z":
		targets := m.activeSearchTargets()
		if len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "m":
		m.openMALEditFromCurrentTab()
	}
	return m, nil
}

func (m *Model) handleBrowserKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "up", "k":
		if m.browserCur > 0 {
			m.browserCur--
		}
	case "down", "j":
		if m.browserCur+1 < len(m.visFiles) {
			m.browserCur++
		}
	case "pgup":
		m.browserCur = max(0, m.browserCur-10)
	case "pgdown":
		m.browserCur = min(max(0, len(m.visFiles)-1), m.browserCur+10)
	case "g":
		m.browserCur = 0
	case "G":
		m.browserCur = max(0, len(m.visFiles)-1)
	case "enter", "l", "right":
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			f := m.visFiles[m.browserCur]
			if f.IsDirectory {
				if m.browserDirFocus == nil {
					m.browserDirFocus = make(map[string]string)
				}
				m.browserDirFocus[m.curPath] = f.Name
				m.browserPendingFocus = ""
				m.browserFallback = ""
				m.dirLoading = true
				m.browserFilter = ""
				m.filterInput.SetValue("")
				return m, m.cmdLoadDir(paths.JoinRemote(m.curPath, f.Name))
			}
			// Toggle selection on file when pressing Enter
			rp := paths.JoinRemote(m.curPath, f.Name)
			m.toggleSelected(rp)
		}
	case "backspace", "h", "left":
		wsDriveRoot := paths.WorldsubTargetPrefix + "/0:"
		if m.curPath == wsDriveRoot || m.curPath == paths.WorldsubTargetPrefix {
			if !m.isPublicOnlyMode() {
				m.browserPendingFocus = wsDriveRoot
				m.browserFallback = ""
				m.dirLoading = true
				m.browserFilter = ""
				m.filterInput.SetValue("")
				return m, m.cmdLoadDir("")
			}
		} else if m.curPath != "" {
			parent, exited := splitRemoteParent(m.curPath)
			m.browserPendingFocus = exited
			m.browserFallback = ""
			m.dirLoading = true
			m.browserFilter = ""
			m.filterInput.SetValue("")
			return m, m.cmdLoadDir(parent)
		}
	case "o", "O":
		if len(m.selected) > 0 {
			sel := m.selectedList()
			target := sel[m.selLocIdx%len(sel)]
			m.selLocIdx = (m.selLocIdx + 1) % len(sel)
			return m, m.openPathLocation(target)
		}
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			rp := paths.JoinRemote(m.curPath, m.visFiles[m.browserCur].Name)
			m.setToast(i18n.F("This place: /%s", rp), false)
		}
	case "f":
		m.filterActive = true
		m.filterInput.Placeholder = i18n.T("Filter this folder...")
		m.filterInput.SetValue(m.browserFilter)
		m.filterInput.Focus()
	case "esc":
		if m.browserFilter != "" {
			m.browserFilter = ""
			m.filterInput.SetValue("")
			m.filterBrowser()
		}
	case " ":
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			f := m.visFiles[m.browserCur]
			if f.Name == paths.WorldsubTargetPrefix+"/0:" && m.curPath == "" {
				m.setToast(i18n.T("Press Enter to open World Cloud"), false)
				return m, nil
			}
			rp := paths.JoinRemote(m.curPath, f.Name)
			m.toggleSelected(rp)
			if m.browserCur+1 < len(m.visFiles) {
				m.browserCur++
			}
		}
	case "a":
		for _, f := range m.visFiles {
			if f.Name == paths.WorldsubTargetPrefix+"/0:" && m.curPath == "" {
				continue
			}
			m.selected[paths.JoinRemote(m.curPath, f.Name)] = true
		}
		m.setToast(i18n.F("%d item(s) selected", len(m.selected)), false)
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
	case "r":
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			m.browserPendingFocus = m.visFiles[m.browserCur].Name
		}
		m.browserFallback = ""
		m.dirLoading = true
		if m.curPath == paths.WorldsubTargetPrefix+"/0:" || m.curPath == paths.WorldsubTargetPrefix {
			m.wsLoading = true
			return m, m.cmdLoadWorldsubCatalog(true)
		}
		return m, m.cmdLoadDir(m.curPath)
	case "P":
		return m, m.playFromBrowser()
	case "b":
		m.watchedFromBrowser()
	case "d", "s", "v", "w":
		targets := m.activeBrowserTargets()
		if len(m.selected) == 0 && len(targets) == 1 && (targets[0] == paths.WorldsubTargetPrefix+"/0:" || targets[0] == paths.WorldsubTargetPrefix) {
			m.setToast(i18n.T("Press Enter to open World Cloud"), false)
			return m, nil
		}
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, true, len(m.selected) > 0)
			return m, cmd
		}
	case "z":
		targets := m.activeBrowserTargets()
		if len(m.selected) == 0 && len(targets) == 1 && (targets[0] == paths.WorldsubTargetPrefix+"/0:" || targets[0] == paths.WorldsubTargetPrefix) {
			m.setToast(i18n.T("Press Enter to open World Cloud"), false)
			return m, nil
		}
		if len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "i":
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			rp := paths.JoinRemote(m.curPath, m.visFiles[m.browserCur].Name)
			if rp == paths.WorldsubTargetPrefix+"/0:" || rp == paths.WorldsubTargetPrefix {
				m.setToast(i18n.T("Press Enter to open World Cloud"), false)
				return m, nil
			}
			return m, m.openInspectModal(rp)
		}
	case "m":
		m.openMALEditFromCurrentTab()
	}
	return m, nil
}

func (m *Model) handleCatalogKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "up", "k":
		if m.catCur > 0 {
			m.catCur--
		}
	case "down", "j":
		if m.catCur+1 < len(m.catVis) {
			m.catCur++
		}
	case "pgup":
		m.catCur = max(0, m.catCur-10)
	case "pgdown":
		m.catCur = min(max(0, len(m.catVis)-1), m.catCur+10)
	case "esc":
		if m.catFilter != "" {
			m.catFilter = ""
			m.filterInput.SetValue("")
			m.filterCatalog()
		} else if m.catPicked.String() != "" {
			m.clearCatPicked()
		}
	case "f":
		m.openCatFilter()
	case "[":
		m.cycleCatalogLetter(-1)
	case "]":
		m.cycleCatalogLetter(1)
	case "r":
		var cmds []tea.Cmd
		if !m.isPublicOnlyMode() {
			m.catLoading = true
			cmds = append(cmds, m.cmdLoadCatalog(true))
		}
		m.wsLoading = true
		cmds = append(cmds, m.cmdLoadWorldsubCatalog(true))
		return m, tea.Batch(cmds...)
	case " ":
		if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
			m.toggleSelected(m.catVis[m.catCur].Folder())
			if m.catCur+1 < len(m.catVis) {
				m.catCur++
			}
		}
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
	case "enter", "l", "right":
		if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
			return m, m.openPathInBrowser(m.catVis[m.catCur].Folder(), false)
		}
	case "o", "O":
		if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
			return m, m.openPathLocation(m.catVis[m.catCur].Folder())
		}
	case "d", "s", "v", "w", "P":
		targets := m.activeCatalogTargets()
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, true, len(m.selected) > 0)
			return m, cmd
		}
	case "z":
		targets := m.activeCatalogTargets()
		if len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "i":
		if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
			return m, m.openInspectModal(m.catVis[m.catCur].Folder())
		}
	case "m":
		m.openMALEditFromCurrentTab()
	}
	return m, nil
}

func (m *Model) handleListsKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "up", "k":
		if m.listCur > 0 {
			m.listCur--
			if m.listCur < len(m.savedLists) {
				return m, m.cmdLoadListItems(m.savedLists[m.listCur].Path)
			}
		}
	case "down", "j":
		if m.listCur+1 < len(m.savedLists) {
			m.listCur++
			return m, m.cmdLoadListItems(m.savedLists[m.listCur].Path)
		}
	case "r":
		return m, m.cmdLoadLists()
	case "enter":
		if m.listCur < len(m.savedLists) && len(m.listPreview) > 0 {
			m.selected = make(map[string]bool, len(m.listPreview))
			for _, p := range m.listPreview {
				m.selected[p] = true
			}
			m.selOriginList = m.savedLists[m.listCur].Name
			m.selCur = 0
			m.openSelectionModal()
			m.setToast(i18n.F("List %q loaded into the selection (%s)", m.selOriginList, nItens(len(m.selected))), false)
		}
	case "i":
		m.openImportListModal()
	case "E":
		if m.listCur < len(m.savedLists) {
			l := m.savedLists[m.listCur]
			m.openExportListModal(l.Name, l.Path)
		}
	case "y":
		m.openAppSyncModal(false)
		return m, nil
	case "o", "O":
		if len(m.listPreview) > 0 {
			return m, m.openAnyTargetLocation(m.listPreview[0], false)
		}
	case "n":
		targets := m.selectedList()
		if len(targets) == 0 {
			m.setToast(i18n.T("Select folders/files in Browse or Catalog (Space) before you create a list"), true)
			return m, nil
		}
		m.openSaveListModal(targets)
		m.saveListFromSelection = true
	case "d", "s", "v", "P":
		if len(m.listPreview) > 0 {
			cmd, _ := m.dispatchTargetAction(key, m.listPreview, false, false)
			return m, cmd
		}
	case "S":
		if len(m.listPreview) > 0 {
			return m, m.openStreamModal(m.listPreview, true)
		}
	case "z":
		if len(m.listPreview) > 0 {
			return m, m.openSizeModal(m.listPreview)
		}
	case "x", "delete":
		if m.listCur < len(m.savedLists) {
			l := m.savedLists[m.listCur]
			m.openConfirm(confirmState{
				title:    i18n.T("Delete the list?"),
				lines:    []string{i18n.F("%q (%s) will be deleted from the disk.", l.Name, nItens(l.Count))},
				yesLabel: i18n.T("Delete##list"),
				danger:   true,
				onYes: func() tea.Cmd {
					if err := lists.Delete(l.Path); err != nil {
						m.setToast(i18n.F("Couldn't delete the list: %s", err), true)
					} else {
						m.setToast(i18n.F("List removed: %s", l.Name), false)
					}
					return m.cmdLoadLists()
				},
			})
		}
	}
	return m, nil
}

func (m *Model) handleTransfersKey(key string) (tea.Model, tea.Cmd) {
	m.jobsMu.Lock()
	nJobs := len(m.jobs)
	m.jobsMu.Unlock()

	switch key {
	case "up", "k":
		if m.transfCur > 0 {
			m.transfCur--
		}
	case "down", "j":
		if m.transfCur+1 < nJobs {
			m.transfCur++
		}
	case "enter":
		m.jobsMu.Lock()
		var j *TransferJob
		if m.transfCur < len(m.jobs) {
			j = m.jobs[m.transfCur]
		}
		m.jobsMu.Unlock()
		if m.isPlaySession(j) {
			m.play.returnModal = ModalNone
			m.modalScroll = 0
			m.modal = ModalPlay
			return m, nil
		}
		return m, m.openLeftovers(j)
	case "p", " ":
		m.jobsMu.Lock()
		if m.transfCur < len(m.jobs) {
			j := m.jobs[m.transfCur]
			if j.Kind == jobKindPlay {
				m.jobsMu.Unlock()
				if !j.Done {
					m.setToast(i18n.T("Playback isn't paused here: pause it in the player · x ends it"), false)
				}
				return m, nil
			}
			if !j.Done {
				if j.Tracker.IsPaused() {
					j.Tracker.Resume()
				} else {
					j.Tracker.Pause()
				}
			}
		}
		m.jobsMu.Unlock()
	case "r":
		j := m.focusedJob()
		m.jobsMu.Lock()
		can := j != nil && j.saved != nil && !j.Running &&
			(j.left || !j.retryAt.IsZero() || j.Done && j.Tracker.Snapshot().Stage != transfer.StageDone)
		m.jobsMu.Unlock()
		if !can {
			m.setToast(i18n.T("r tries again a transfer that failed or was left from last time"), false)
			return m, nil
		}
		m.jobsMu.Lock()
		j.saved.WhatFits = j.saved.WhatFits || j.saved.NoRoom // as its note says
		m.jobsMu.Unlock()
		m.retry([]*TransferJob{j})
	case "x":
		m.jobsMu.Lock()
		var running, dropped *TransferJob
		if m.transfCur < len(m.jobs) {
			j := m.jobs[m.transfCur]
			if !j.Done {
				if j.Running {
					running = j // confirm first: cancelling loses the progress
				} else {
					if j.Cancel != nil {
						j.Cancel()
					}
					j.Done, j.left, j.retryAt = true, false, time.Time{}
					m.removeFromQueueLocked(j)
					m.refreshQueueMessagesLocked()
					j.Tracker.SetStage(transfer.StageCancelled, i18n.T("Taken off the queue"))
					dropped = j
				}
			} else if j.saved != nil && j.Tracker.Snapshot().Stage == transfer.StageError {
				dropped = j // failed and kept: let go of it
				m.jobs = slices.Delete(m.jobs, m.transfCur, m.transfCur+1)
				m.transfCur = min(m.transfCur, max(0, len(m.jobs)-1))
			}
		}
		m.jobsMu.Unlock()
		if dropped != nil {
			m.forget(dropped)
			if dropped.saved != nil {
				m.setToast(i18n.F("Discarded: %s", dropped.Label), false)
			}
		}
		if running != nil && running.Kind == jobKindPlay {
			job := running
			m.openConfirm(confirmState{
				title:    i18n.T("Stop playback?"),
				lines:    []string{job.Label, i18n.T("The local server ends and the player loses its connection.")},
				yesLabel: i18n.T("Stop"),
				noLabel:  i18n.T("Go on"),
				danger:   true,
				onYes: func() tea.Cmd {
					if m.isPlaySession(job) {
						m.stopPlay()
					} else if job.Cancel != nil {
						job.Cancel()
					}
					m.setToast(i18n.F("Playback ended: %s", job.Label), false)
					return nil
				},
			})
			return m, nil
		}
		if running != nil {
			snap := running.Tracker.Snapshot()
			pct, _ := snapshotDisplayProgress(snap)
			lost := i18n.T("the progress is lost")
			if running.Kind == queue.Restore {
				lost = i18n.T("what is complete already stays")
			}
			m.openConfirm(confirmState{
				title:    i18n.T("Cancel the transfer?"),
				lines:    []string{running.Label, i18n.F("%.0f%% done — %s.", pct, lost)},
				yesLabel: i18n.T("Cancel##transfer"),
				noLabel:  i18n.T("Go on"),
				danger:   true,
				onYes: func() tea.Cmd {
					if running.Cancel != nil {
						running.Cancel()
					}
					m.setToast(i18n.F("Cancelling: %s", running.Label), false)
					return nil
				},
			})
		}
	case "u", "K":
		m.jobsMu.Lock()
		if m.transfCur < len(m.jobs) {
			j := m.jobs[m.transfCur]
			if !j.Done && !j.Running {
				if pos := m.promoteQueuedJobLocked(j); pos > 0 {
					m.refreshQueueMessagesLocked()
					m.setToast(i18n.F("Moved up the queue (#%d): %s", pos, j.Label), false)
				}
			}
		}
		m.jobsMu.Unlock()
	case "c":
		m.jobsMu.Lock()
		kept := m.jobs[:0]
		var cleared []*TransferJob
		for _, j := range m.jobs {
			if !j.Done {
				kept = append(kept, j)
			} else {
				cleared = append(cleared, j)
			}
		}
		m.jobs = kept
		if m.transfCur >= len(m.jobs) {
			m.transfCur = max(0, len(m.jobs)-1)
		}
		m.jobsMu.Unlock()
		for _, j := range cleared {
			m.forget(j) // the failed ones the list kept go too
		}
	}
	return m, nil
}

type cfgRow struct {
	key     string
	label   string
	value   string
	section string // non-empty on the first row of a section
	desc    string // shown in the details panel / narrow preview
}

// settingDocs documents each option (shown next to the list so users do not
// need the README to know what "Google Drive chunk" or "CRF" changes).
var settingDocs = map[string]i18n.Text{
	"download_dir":           "Where downloads, covers and OSTs are saved (the anime's folder is kept).",
	"temp_dir":               "Folder for files in between (FFmpeg, torrents on their way). Empty = the disk with the most free space.",
	"temp_remote":            "rclone remote used as a halfway place in large batches of re-encodes. Empty turns it off.",
	"default_remote":         "Default destination of the .tar.enc containers (e.g. gdrive:Animes). Follows Anitsu's structure (0-9, Letra A…Z).",
	"second_copy":            "Where a second copy of the backup is: an external disk (e.g. /mnt/d/Anime, or D:\\Anime in WSL) or another service (remote:folder). C in the Remote tab copies the marked ones, and the Backup window (D) shows what has no second copy yet.",
	"extra_remotes":          "More remotes for the backup, to add up the space of other accounts or services. They are all shown together in Remote and in the library. Enter opens the window (o in the Remote tab does too).",
	"google_client":          "What Google knows aniCLI as when you sign in to a new Google Drive (n in the window of the remotes). Enter takes the client_secret.json that you downloaded from Google: its place, its folder or what it has. It is kept with permission 0600 and goes along in the sync, so that you type it once.",
	"sync_remote":            "Where the encrypted sync keeps lists, settings and sessions. Empty = <default remote>/.anicli.",
	"app_sync":               "Opens the encrypted sync (merge/push/pull) of lists, settings and sessions.",
	"auto_sync":              "After the first sync with Y, lists, settings and what you watched sync by themselves: as it opens, shortly after something changes and as it closes. Sessions are left to Y. Only for this device.",
	"release_checks":         "Looks on Nyaa and AnimeTosho, every 6 hours while aniCLI is open, for what you wait for in Releases (L), and tells you when it is out. When off, it only looks when you ask. Only for this device.",
	"default_password":       "AES-256 password used for the .tar.enc when none is given. ANICLI_PASSWORD comes first. Saved with permission 0600.",
	"include_covers":         "Includes the cover (cover.jpg) in the anime's folder, that of each season in its folder and that of each OST album without a picture, in downloads and streams.",
	"show_covers":            "Shows the cover of the anime in focus in the Details pane, in the preview of narrow screens and enlarged (V). Needs a terminal with 256 colours or true color.",
	"cover_half_blocks":      "Sharp draws covers with all the blocks (quadrants ▘▚ and eighths ▂▅▎▊): outlines as fine as 1/8 of a cell. In Termux the height of the blocks of the font is measured and made up for. Use Compatible (half blocks ▀) if the terminal's font lacks those blocks.",
	"cover_graphics":         "Shows covers as real pictures when the terminal draws graphics: Kitty (kitty, Ghostty), iTerm2 (iTerm2, WezTerm, Termux with picture support — versions after 0.118.3) or Sixel (foot, Konsole, Windows Terminal, xterm). Automatic asks the terminal as the app opens; without support, covers are still drawn in blocks. Forcing a protocol that the terminal doesn't know may mess up the screen.",
	"include_ost":            "Includes the soundtrack in <Anime>/OST (or per season) in downloads and streams.",
	"ost_format":             "The cloud has many albums twice, as FLAC and as MP3. With one of them chosen, songs that are there in both only come in that one, and those in a single format always come. Of two MP3 versions of an album, only the better one comes, unless each has songs that the other lacks. For the OST that goes along, not for folders that you choose yourself.",
	"ffmpeg_reencode":        "Re-encodes videos with FFmpeg during downloads/streams (smaller files, more CPU).",
	"ffmpeg_http_input":      "FFmpeg reads directly over HTTP Range instead of downloading the file first. Faster, without using the disk.",
	"ffmpeg_skip_same_codec": "Skips videos that have the target codec already (a double re-encode loses quality).",
	"ffmpeg_skip_codecs":     "Codecs that are never re-encoded (e.g. AV1).",
	"ffmpeg_codec":           "FFmpeg's video codec (libx265, libsvtav1, hevc_nvenc…).",
	"ffmpeg_crf":             "Constant quality: lower = better quality and a larger file. 20–26 is usual for x265.",
	"ffmpeg_preset":          "Speed × compression of the encoder (ultrafast…veryslow).",
	"ffmpeg_threads":         "FFmpeg threads. 0 = automatic, leaving some for the transfer.",
	"ffmpeg_audio":           "Audio codec (copy keeps the original without loss; tracks that have this codec already, or would only get worse, are copied).",
	"ffmpeg_extra_args":      "Extra arguments given to FFmpeg.",
	"threads":                "Parallel HTTP Range connections per file. More connections = more speed, up to the server's limit.",
	"concurrency":            "How many files to download at the same time.",
	"chunk_size_mb":          "Size of each Range block. Larger blocks cost less overhead; smaller ones resume better.",
	"ram_buffer_mb":          "The stream's ring buffer in RAM (zero disk). More RAM evens out the peaks of the upload.",
	"drive_chunk_size":       "rclone's upload chunk for Google Drive (e.g. 64M). Larger = faster, more RAM.",
	"rclone_flags":           "Extra flags for every call of rclone (e.g. --fast-list --tpslimit 8).",
	"language":               "The language of all that aniCLI shows. The names of anime, folders and files stay as they are. Only for this device; the variable ANICLI_LANG wins over it.",
	"sound":                  "Rings the terminal's bell when a transfer ends or fails for good. On Android, with Termux:API installed, it comes as a notification, also with Termux in the background. On Windows it makes no sound.",
	"mal_account":            "Connects or disconnects your MyAnimeList account.",
	"mal_client_id":          "OAuth Client ID (free at myanimelist.net/apiconfig).",
	"mal_redirect_uri":       "OAuth return URI registered in the MAL app.",
	"nyaa_base_url":          "Mirror of Nyaa used to search.",
	"nyaa_category":          "Default category when searching Nyaa.",
	"nyaa_filter":            "Default filter (all, no remakes, only trusted).",
	"torrent_seed_ratio":     "Seed ratio after a download: 0 = stop once done, >0 = up to that ratio, -1 = go on.",
	"player_cmd":             "Player of key P (watch): auto finds mpv/VLC/IINA (in Termux it opens Android's video app with the playlist of the episodes); none only shows/copies the URL; or a command such as \"mpv --fs\" ({url}, {mime}, {title}).",
	"player_bind":            "Who can reach the playback server: only this device (default) or the local network, to watch on the TV/phone with the URL or playlist.",
	"player_share_ip":        "IP of this device put in the URLs that y/Y copy in local network mode. Change it when the TV/phone comes from another network than the default route's (Tailscale, Wi-Fi with a VPN on, WSL's or Docker's bridge). Enter goes through the IPs; i does the same in window ▶. auto = the default route's IP.",
	"player_first":           "While the player waits for data (at the start, after a jump, or if the network can't do both), transfers go slowly. The rest of the time they use the whole network. It counts for what plays from this aniCLI: P and the network library.",
	"song_covers":            "Puts the album's cover inside the songs (MP3 and FLAC) that have no picture while the player gets them, with P or through the library: over the network it can't see their folder. The files stay as they are.",
	"player_port":            "Fixed port of the playback server (0 = random). Good for keeping the playlist among the TV's favourites or letting it through the firewall.",
	"library":                "Shows the cloud, the backup, the lists and the downloads as a network folder (SMB or WebDAV) on the phone or the TV, at an address that doesn't change. Enter opens the window with the address and the password (B does too).",
	"library_enabled":        "Turns the library on whenever aniCLI opens. It goes off when that closes; to keep it on without the TUI, use anicli library.",
	"library_port":           "Port of the library. If you change it, change it in the app too.",
	"logout":                 "Ends the Anitsu session on this device.",
}

var settingSections = map[string]i18n.Text{
	"download_dir":     "Folders & remotes",
	"default_password": "Password & sync",
	"include_covers":   "Content",
	"ffmpeg_reencode":  "FFmpeg",
	"threads":          "Transfers",
	"mal_account":      "MyAnimeList",
	"nyaa_base_url":    "Nyaa / torrent",
	"player_cmd":       "Player (watch)",
	"library":          "Library (phone/TV)",
	"logout":           "Account",
}

func (m *Model) configRows() []cfgRow {
	passMask := i18n.T("(not set)##feminine")
	if m.settings.DefaultPassword != "" {
		passMask = "••••••••"
	}
	coversStr := i18n.T("No")
	if m.settings.IncludeCovers {
		coversStr = i18n.T("Yes")
	}
	showCoversStr := i18n.T("No")
	switch {
	case !m.settings.ShowCovers:
	case m.cover.mode == termimg.ModeOff:
		showCoversStr = i18n.T("Yes (terminal without colours)")
	default:
		showCoversStr = i18n.T("Yes")
	}
	coverStyleStr := i18n.T("Sharp (blocks)")
	if m.settings.CoverHalfBlocks {
		coverStyleStr = i18n.T("Compatible (half blocks)")
	}
	ostStr := i18n.T("No")
	if m.settings.IncludeOST {
		ostStr = i18n.T("Yes")
	}
	reencStr := i18n.T("No")
	if m.settings.FFmpegReencode {
		reencStr = i18n.T("Yes")
	}
	libEnabledStr := i18n.T("No")
	if m.settings.LibraryEnabled {
		libEnabledStr = i18n.T("Yes")
	}
	soundStr := i18n.T("No")
	if m.settings.Sound {
		soundStr = i18n.T("Yes")
	}
	playerFirstStr := i18n.T("No")
	if m.settings.PlayerFirst {
		playerFirstStr = i18n.T("Yes")
	}
	songCoversStr := i18n.T("No")
	if m.settings.SongCovers {
		songCoversStr = i18n.T("Yes")
	}
	httpInputStr := i18n.T("No")
	if m.settings.FFmpegHTTPInput {
		httpInputStr = i18n.T("Yes")
	}
	skipSameStr := i18n.T("No (re-encode those too)")
	if m.settings.FFmpegSkipSameCodec {
		skipSameStr = i18n.T("Yes (skip those)")
	}
	skipCodecsStr := nonEmptyStr(config.FormatSkipCodecs(m.settings.FFmpegSkipCodecs), i18n.T("(none — select)"))
	malStatusVal := i18n.T("Connect an account...")
	if m.malConnected {
		malStatusVal = i18n.F("@%s (disconnect)", nonEmptyStr(m.malUser, "MAL"))
	}
	malCIDVal := i18n.T("(not set)")
	if m.settings.EffectiveMALClientID() != "" {
		malCIDVal = i18n.T("set##done")
	}
	ffThreadsStr := i18n.T("0 (auto, leaves some)")
	if m.settings.FFmpegThreads > 0 {
		ffThreadsStr = strconv.Itoa(m.settings.FFmpegThreads)
	}
	syncRemoteStr := m.settings.SyncRemote
	if syncRemoteStr == "" {
		if m.settings.DefaultRemote != "" {
			syncRemoteStr = "(auto: " + m.settings.DefaultRemote + "/.anicli)"
		} else {
			syncRemoteStr = i18n.T("(not set)")
		}
	}
	rows := []cfgRow{
		{"download_dir", i18n.T("Downloads folder"), m.settings.DownloadDir, "", ""},
		{"temp_dir", i18n.T("Temporary folder"), nonEmptyStr(m.settings.TempDir, i18n.T("(auto — largest disk)")), "", ""},
		{"temp_remote", i18n.T("Temp. rclone remote"), nonEmptyStr(m.settings.TempRemote, i18n.T("(off)")), "", ""},
		{"default_remote", i18n.T("Default cloud remote"), nonEmptyStr(m.settings.DefaultRemote, i18n.T("(not set)")), "", ""},
		{"extra_remotes", i18n.T("Other backup remotes"), nonEmptyStr(strings.Join(m.settings.ExtraRemotes, ", "), i18n.T("(none)")), "", ""},
		{"google_client", i18n.T("Google client for new remotes"), nonEmptyStr(gdrive.Client{ID: m.settings.GoogleClientID}.Short(), i18n.T("(none)")), "", ""},
		{"second_copy", i18n.T("Second copy of the backup"), nonEmptyStr(m.settings.SecondCopy, i18n.T("(none)##feminine")), "", ""},
		{"default_password", i18n.T("Default password (.tar.enc)"), passMask, "", ""},
		{"sync_remote", i18n.T("App sync remote"), syncRemoteStr, "", ""},
		{"app_sync", i18n.T("Sync the data (.tar.enc)"), i18n.T("Lists, settings, sessions [Y]"), "", ""},
		{"auto_sync", i18n.T("Automatic sync"), m.autoSyncLabel(), "", ""},
		{"include_covers", i18n.T("Get covers (cover.jpg)"), coversStr, "", ""},
		{"show_covers", i18n.T("Show covers"), showCoversStr, "", ""},
		{"cover_half_blocks", i18n.T("How covers are drawn"), coverStyleStr, "", ""},
		{"cover_graphics", i18n.T("Covers as pictures"), m.coverGraphicsLabel(), "", ""},
		{"include_ost", i18n.T("Get the OST too"), ostStr, "", ""},
		{"ost_format", i18n.T("Format of the OST"), m.ostFormatLabel(), "", ""},
		{"player_cmd", i18n.T("External player (P)"), m.playerSettingValue(), "", ""},
		{"player_bind", i18n.T("Who can reach the player"), playerBindLabel(m.settings.PlayerBind), "", ""},
		{"player_share_ip", i18n.T("IP of the link (local network)"), shareIPSettingLabel(m.settings.PlayerShareIP, m.settings.PlayerShareIface), "", ""},
		{"player_port", i18n.T("Player port"), playerPortLabel(m.settings.PlayerPort), "", ""},
		{"player_first", i18n.T("Player first"), playerFirstStr, "", ""},
		{"song_covers", i18n.T("Cover inside songs"), songCoversStr, "", ""},
		{"library", i18n.T("Network library (B)"), m.librarySettingValue(), "", ""},
		{"library_enabled", i18n.T("Turn on with aniCLI"), libEnabledStr, "", ""},
		{"library_port", i18n.T("Library port"), libraryPortLabel(m.settings.LibraryPort), "", ""},
		{"ffmpeg_reencode", i18n.T("Re-encode video (FFmpeg)"), reencStr, "", ""},
		{"ffmpeg_http_input", i18n.T("FFmpeg direct HTTP input"), httpInputStr, "", ""},
		{"ffmpeg_skip_same_codec", i18n.T("Skip the target codec"), skipSameStr, "", ""},
		{"ffmpeg_skip_codecs", i18n.T("FFmpeg codecs to skip"), skipCodecsStr, "", ""},
		{"ffmpeg_codec", i18n.T("FFmpeg video codec"), m.settings.FFmpegCodec, "", ""},
		{"ffmpeg_crf", i18n.T("FFmpeg quality (CRF)"), strconv.Itoa(m.settings.FFmpegCRF), "", ""},
		{"ffmpeg_preset", i18n.T("FFmpeg preset"), m.settings.FFmpegPreset, "", ""},
		{"ffmpeg_threads", i18n.T("FFmpeg threads"), ffThreadsStr, "", ""},
		{"ffmpeg_audio", i18n.T("FFmpeg audio codec"), m.settings.FFmpegAudio, "", ""},
		{"ffmpeg_extra_args", i18n.T("FFmpeg extra flags"), nonEmptyStr(m.settings.FFmpegExtraArgs, i18n.T("(none)##feminine")), "", ""},
		{"threads", i18n.T("HTTP Range threads"), strconv.Itoa(m.settings.Threads), "", ""},
		{"concurrency", i18n.T("Files at the same time"), strconv.Itoa(m.settings.Concurrency), "", ""},
		{"chunk_size_mb", i18n.T("Range block (MiB)"), strconv.Itoa(m.settings.ChunkSizeMB), "", ""},
		{"ram_buffer_mb", i18n.T("Stream RAM buffer (MiB)"), strconv.Itoa(m.settings.RAMBufferMB), "", ""},
		{"drive_chunk_size", i18n.T("Google Drive chunk"), m.settings.DriveChunkSize, "", ""},
		{"rclone_flags", i18n.T("rclone extra flags"), nonEmptyStr(strings.Join(m.settings.RcloneFlags, " "), i18n.T("(none)##feminine")), "", ""},
		{"sound", i18n.T("Sound when done"), soundStr, "", ""},
		{"language", i18n.T("Language"), languageLabel(), "", ""},
		{"mal_account", i18n.T("MyAnimeList account"), malStatusVal, "", ""},
		{"mal_client_id", "MAL Client ID", malCIDVal, "", ""},
		{"mal_redirect_uri", "MAL Redirect URI", m.settings.MALRedirectURI, "", ""},
		{"nyaa_base_url", i18n.T("Nyaa base URL"), m.settings.NyaaBaseURL, "", ""},
		{"nyaa_category", i18n.T("Nyaa default category"), nyaa.CategoryLabel(m.settings.NyaaCategory), "", ""},
		{"nyaa_filter", i18n.T("Nyaa default filter"), nyaa.FilterLabel(m.settings.NyaaFilter), "", ""},
		{"release_checks", i18n.T("Look for releases (L)"), m.releasesLabel(), "", ""},
		{"torrent_seed_ratio", "Torrent Seed Ratio", i18n.F("%.2f (0=stop, -1=go on)", m.settings.TorrentSeedRatio), "", ""},
		{"logout", i18n.T("Sign out (Logout)"), m.userName, "", ""},
	}
	for i := range rows {
		rows[i].section = i18n.T(settingSections[rows[i].key])
		rows[i].desc = i18n.T(settingDocs[rows[i].key])
	}
	return rows
}

func (m *Model) handleSettingsKey(key string) (tea.Model, tea.Cmd) {
	rows := m.configRows()
	switch key {
	case "up", "k":
		if m.cfgCur > 0 {
			m.cfgCur--
		}
	case "down", "j":
		if m.cfgCur+1 < len(rows) {
			m.cfgCur++
		}
	case "enter", " ":
		if m.cfgCur >= len(rows) {
			return m, nil
		}
		row := rows[m.cfgCur]
		switch row.key {
		case "include_covers":
			m.settings.IncludeCovers = !m.settings.IncludeCovers
			m.saveSettings(i18n.T("Cover setting updated"))
		case "show_covers":
			m.settings.ShowCovers = !m.settings.ShowCovers
			m.saveSettings(i18n.T("Showing covers updated"))
		case "cover_half_blocks":
			m.settings.CoverHalfBlocks = !m.settings.CoverHalfBlocks
			m.saveSettings(i18n.T("How covers are drawn updated"))
		case "cover_graphics":
			m.cycleCoverGraphics()
			m.saveSettings(i18n.F("Covers as pictures: %s", m.coverGraphicsLabel()))
		case "include_ost":
			m.settings.IncludeOST = !m.settings.IncludeOST
			m.saveSettings(i18n.T("OST setting updated"))
		case "ost_format":
			m.nextOSTFormat()
		case "ffmpeg_reencode":
			m.settings.FFmpegReencode = !m.settings.FFmpegReencode
			m.saveSettings(i18n.T("FFmpeg re-encode setting updated"))
		case "ffmpeg_http_input":
			m.settings.FFmpegHTTPInput = !m.settings.FFmpegHTTPInput
			m.saveSettings(i18n.T("FFmpeg HTTP input updated"))
		case "ffmpeg_skip_same_codec":
			m.settings.FFmpegSkipSameCodec = !m.settings.FFmpegSkipSameCodec
			m.saveSettings(i18n.T("Skipping the same codec updated"))
		case "ffmpeg_skip_codecs":
			m.openSkipCodecsModal(ModalNone)
		case "player_bind":
			if m.settings.PlayerBind == "" {
				m.settings.PlayerBind = "lan"
			} else {
				m.settings.PlayerBind = ""
			}
			m.saveSettings(i18n.F("Who can reach the player: %s (from the next P on)", playerBindLabel(m.settings.PlayerBind)))
		case "player_share_ip":
			m.cycleShareIPSetting()
		case "player_first":
			m.settings.PlayerFirst = !m.settings.PlayerFirst
			msg := i18n.T("Transfers don't wait for the player any more")
			if m.settings.PlayerFirst {
				msg = i18n.T("Transfers go slowly while the player waits for data")
			}
			m.saveSettings(msg)
		case "song_covers":
			m.toggleSongCovers()
		case "sound":
			m.settings.Sound = !m.settings.Sound
			msg := i18n.T("Transfers end without a sound")
			if m.settings.Sound {
				msg = i18n.T("A sound when a transfer ends or fails")
			}
			m.saveSettings(msg)
		case "language":
			m.nextLanguage()
		case "library":
			m.openLibrary()
		case "extra_remotes":
			return m, m.openRemotes()
		case "library_enabled":
			m.toggleLibraryEnabled()
		case "app_sync":
			m.openAppSyncModal(false)
		case "auto_sync":
			m.toggleAutoSync()
		case "release_checks":
			m.settings.ReleaseChecks = !m.settings.ReleaseChecks
			msg := i18n.T("Awaited releases: only looks when you ask (L, r)")
			if m.settings.ReleaseChecks {
				msg = i18n.T("Awaited releases: looks by itself while aniCLI is open")
			}
			m.saveSettings(msg)
		case "nyaa_category":
			idx := 0
			for i, c := range nyaa.CategoryOptions {
				if c.ID == m.settings.NyaaCategory {
					idx = (i + 1) % len(nyaa.CategoryOptions)
					break
				}
			}
			m.settings.NyaaCategory = nyaa.CategoryOptions[idx].ID
			m.saveSettings(i18n.F("Nyaa category: %s", nyaa.CategoryOptions[idx].Label))
		case "nyaa_filter":
			idx := 0
			for i, f := range nyaa.FilterOptions {
				if f.ID == m.settings.NyaaFilter {
					idx = (i + 1) % len(nyaa.FilterOptions)
					break
				}
			}
			m.settings.NyaaFilter = nyaa.FilterOptions[idx].ID
			m.saveSettings(i18n.F("Nyaa filter: %s", nyaa.FilterOptions[idx].Label))
		case "mal_account":
			if m.malConnected {
				_ = mal.ClearToken()
				m.malConnected = false
				m.malClient = nil
				m.malUser = ""
				m.malRaw = nil
				m.malMatched = nil
				m.malVis = nil
				m.malIndex = mal.Index{}
				m.refreshBackup()
				m.setToast(i18n.T("MyAnimeList account disconnected"), false)
			} else {
				m.openMALLoginModal()
			}
		case "logout":
			m.openConfirm(confirmState{
				title:    i18n.T("Sign out?"),
				lines:    []string{i18n.T("The Anitsu session saved on this device will be removed. Transfers under way go on.")},
				yesLabel: i18n.T("Sign out"),
				danger:   true,
				onYes: func() tea.Cmd {
					if err := auth.ClearSession(); err != nil {
						m.setToast(i18n.F("Couldn't remove the session: %s", err), true)
					}
					m.loggedIn = false
					m.client = nil
					m.userName = ""
					m.loginCur = 0
					m.loginNote = i18n.T("Session ended.")
					return nil
				},
			})
		default:
			m.editSettingKey = row.key
			m.editSettingIn.EchoMode = textinput.EchoNormal
			switch row.key {
			case "default_password":
				m.editSettingIn.EchoMode = textinput.EchoPassword
				m.editSettingIn.EchoCharacter = '•'
				m.editSettingIn.SetValue("")
				m.editSettingIn.Placeholder = i18n.T("Type a new password (empty clears it)")
			case "default_remote":
				m.editSettingIn.SetValue(m.settings.DefaultRemote)
				m.editSettingIn.Placeholder = i18n.T("e.g. gdrive:Animes")
			case "sync_remote":
				m.editSettingIn.SetValue(m.settings.SyncRemote)
				m.editSettingIn.Placeholder = i18n.T("e.g. gdrive:AnitsuSync (empty = Remote/.anicli)")
			case "temp_dir":
				m.editSettingIn.SetValue(m.settings.TempDir)
				m.editSettingIn.Placeholder = i18n.T("empty = auto (largest disk)")
			case "temp_remote":
				m.editSettingIn.SetValue(m.settings.TempRemote)
				m.editSettingIn.Placeholder = i18n.T("e.g. gdrive:.anicli-tmp (empty = off)")
			case "google_client":
				m.editSettingIn.SetValue("")
				m.editSettingIn.Placeholder = i18n.T("client_secret.json: its place, or what it has (empty = none)")
			case "second_copy":
				m.editSettingIn.SetValue(m.settings.SecondCopy)
				m.editSettingIn.Placeholder = i18n.T("e.g. /mnt/d/Anime or other:Anime (empty = none)")
			case "rclone_flags":
				m.editSettingIn.SetValue(strings.Join(m.settings.RcloneFlags, " "))
				m.editSettingIn.Placeholder = i18n.T("e.g. --fast-list --tpslimit 8")
			case "mal_client_id":
				m.editSettingIn.SetValue(m.settings.MALClientID)
				m.editSettingIn.Placeholder = i18n.T("Client ID from myanimelist.net/apiconfig")
			case "mal_redirect_uri":
				m.editSettingIn.SetValue(m.settings.MALRedirectURI)
				m.editSettingIn.Placeholder = config.DefaultMALRedirect
			case "ffmpeg_extra_args":
				m.editSettingIn.SetValue(m.settings.FFmpegExtraArgs)
				m.editSettingIn.Placeholder = i18n.T("e.g. -pix_fmt yuv420p10le")
			case "ffmpeg_threads":
				m.editSettingIn.SetValue(strconv.Itoa(m.settings.FFmpegThreads))
				m.editSettingIn.Placeholder = i18n.T("0 = auto (leaves some), or 1..64")
			case "nyaa_base_url":
				m.editSettingIn.SetValue(m.settings.NyaaBaseURL)
				m.editSettingIn.Placeholder = config.DefaultNyaaURL
			case "player_cmd":
				m.editSettingIn.SetValue(m.settings.PlayerCmd)
				m.editSettingIn.Placeholder = "auto · none · android · mpv --fs · vlc {url}"
			case "player_port":
				m.editSettingIn.SetValue(strconv.Itoa(m.settings.PlayerPort))
				m.editSettingIn.Placeholder = i18n.T("0 = random (1–65535)")
			case "library_port":
				m.editSettingIn.SetValue(row.value)
				m.editSettingIn.Placeholder = i18n.F("empty = %d", library.DefaultPort)
			case "torrent_seed_ratio":
				m.editSettingIn.SetValue(strconv.FormatFloat(m.settings.TorrentSeedRatio, 'f', -1, 64))
				m.editSettingIn.Placeholder = i18n.T("0 = stop once done, >0 = ratio, -1 = go on")
			default:
				m.editSettingIn.SetValue(row.value)
				m.editSettingIn.Placeholder = ""
			}
			m.editSettingIn.Focus()
			m.modal = ModalEditSetting
		}
	}
	return m, nil
}

// goBack closes the window in front, and shows again the one that it was
// opened from, if there is one.
func (m *Model) goBack() {
	m.modal, m.backTo = m.backTo, ModalNone
	switch m.modal {
	case ModalReleases:
		m.modalScroll = 0
		m.refreshReleases()
	case ModalCompare: // from what one of its releases has
		m.modalScroll = 0
		m.backTo, m.compare.back = m.compare.back, ModalNone
	}
}

func (m *Model) handleModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch {
	case m.more.open:
		return m.handleMoreKey(msg)
	case key == "?" && m.frame.win.more && !m.peekFilterMode && !m.edit.typing:
		m.openMoreKeys()
		return m, nil
	}
	switch m.modal {
	case ModalConfirm:
		return m.handleConfirmKey(msg)
	case ModalLeaving:
		return m, m.handleLeavingKey(key)
	case ModalCatFilter:
		return m.handleCatFilterKey(msg)
	case ModalPalette:
		return m.handlePaletteKey(msg)
	case ModalPlay:
		return m.handlePlayModalKey(msg)
	case ModalMux:
		return m.handleMuxKey(msg)
	case ModalLibrary:
		return m.handleLibraryKey(msg)
	case ModalNewRemote:
		return m.handleNewRemoteKey(msg)
	case ModalRemotes:
		return m.handleRemotesKey(msg)
	case ModalWatch:
		return m.handleWatchKey(msg)
	case ModalCompare:
		return m.handleCompareKey(msg)
	case ModalBackup:
		return m.handleBackupKey(msg)
	case ModalQueuePass:
		return m.handleQueuePassKey(msg)
	case ModalDelete:
		return m.handleDeleteKey(msg)
	case ModalTrash:
		return m.handleTrashKey(msg)
	case ModalMove:
		return m.handleMoveKey(msg)
	case ModalSecond:
		return m.handleSecondKey(msg)
	case ModalReleases:
		return m.handleReleasesKey(msg)
	case ModalStats:
		return m.handleStatsKey(key)
	case ModalCover:
		return m.handleCoverModalKey(key)
	}
	if key == "esc" {
		if m.modal == ModalSelection {
			return m.handleSelectionModalKey(msg)
		}
		if m.modal == ModalRemoteRestore && m.restoreFromPeek && m.peekIndex != nil {
			m.modal = ModalRemotePeek
			return m, nil
		}
		if m.modal == ModalRemotePeek {
			if m.peekFilterMode || m.peekFilter != "" || m.edit.typing {
				return m.handleRemotePeekModalKey(msg)
			}
			if m.peekCancel != nil {
				m.peekCancel()
				m.peekCancel = nil
			}
			m.peekLoading = false
			m.goBack()
			return m, nil
		}
		if m.modal == ModalSkipCodecs {
			if m.skipAddMode {
				return m.handleSkipCodecsModalKey(msg)
			}
			m.modal = m.skipReturnModal
			return m, nil
		}
		if m.modal == ModalDetails {
			m.modal = m.detailsReturnModal
			return m, nil
		}
		if m.modal == ModalInspect {
			m.modal = m.inspectReturnModal
			m.inspectReturnModal = ModalNone
			return m, nil
		}
		if m.modal == ModalMALLogin && m.malLoginCB != nil {
			m.malLoginCB.Close()
			m.malLoginCB = nil
		}
		m.goBack()
		return m, nil
	}

	switch m.modal {
	case ModalSelection:
		return m.handleSelectionModalKey(msg)

	case ModalDownload:
		return m.handleDownloadModalKey(msg)

	case ModalImportList:
		return m.handleImportListModalKey(msg)

	case ModalExportList:
		return m.handleExportListModalKey(msg)

	case ModalRemotePeek:
		return m.handleRemotePeekModalKey(msg)

	case ModalRemoteRestore:
		return m.handleRemoteRestoreModalKey(msg)

	case ModalSkipCodecs:
		return m.handleSkipCodecsModalKey(msg)

	case ModalAppSync:
		return m.handleAppSyncModalKey(msg)

	case ModalDetails:
		switch key {
		case "I", "i", "enter", "q":
			m.modal = m.detailsReturnModal
		case "up", "k":
			if m.modalScroll > 0 {
				m.modalScroll--
			}
		case "down", "j":
			m.modalScroll++
		case "pgup":
			m.modalScroll = max(0, m.modalScroll-6)
		case "pgdown":
			m.modalScroll += 6
		case "g":
			m.modalScroll = 0
		}
		return m, nil

	case ModalMALLogin:
		return m.handleMALLoginModalKey(msg)

	case ModalMALEdit:
		return m.handleMALEditModalKey(msg)

	case ModalHelp:
		switch key {
		case "?", "enter", "q":
			m.modal = ModalNone
		case "ctrl+p", ":":
			m.openPalette()
		case "up", "k":
			if m.modalScroll > 0 {
				m.modalScroll--
			}
		case "down", "j":
			m.modalScroll++
		case "pgup":
			m.modalScroll = max(0, m.modalScroll-6)
		case "pgdown":
			m.modalScroll += 6
		}
		return m, nil

	case ModalInspect:
		switch key {
		case "i", "enter", "q":
			m.modal = m.inspectReturnModal
			m.inspectReturnModal = ModalNone
		case "up", "k":
			if m.modalScroll > 0 {
				m.modalScroll--
			}
		case "down", "j":
			m.modalScroll++
		case "pgup":
			m.modalScroll = max(0, m.modalScroll-6)
		case "pgdown":
			m.modalScroll += 6
		case "g":
			m.modalScroll = 0
		}
		return m, nil

	case ModalSize:
		switch key {
		case "z", "enter", "q":
			m.modal = ModalNone
		case "up", "k":
			if m.modalScroll > 0 {
				m.modalScroll--
			}
		case "down", "j":
			m.modalScroll++
		case "pgup":
			m.modalScroll = max(0, m.modalScroll-6)
		case "pgdown":
			m.modalScroll += 6
		case "g":
			m.modalScroll = 0
		}
		return m, nil

	case ModalSaveList:
		if key == "enter" {
			name := strings.TrimSpace(m.saveListIn.Value())
			if name == "" {
				m.setToast(i18n.T("Give the list a name"), true)
				return m, nil
			}
			savedPath, err := lists.Save(name, m.saveListTargets)
			m.modal = ModalNone
			if err != nil {
				m.setToast(i18n.F("Couldn't save the list: %s", err), true)
				return m, nil
			}
			savedCount := len(m.saveListTargets)
			m.saveListTargets = nil
			if m.saveListFromSelection {
				m.clearSelection()
				m.saveListFromSelection = false
			}
			m.setToast(i18n.F("List saved: %s (%s)", savedPath, nItens(savedCount)), false)
			return m, m.cmdLoadLists()
		}
		var cmd tea.Cmd
		m.saveListIn, cmd = m.saveListIn.Update(msg)
		return m, cmd

	case ModalEditSetting:
		if key == "enter" {
			val := strings.TrimSpace(m.editSettingIn.Value())
			if field := m.remoteField(); field != "" {
				val = m.wholeRemote(field, val)
			}
			if err := m.applySettingEdit(m.editSettingKey, val); err != nil {
				m.setToast(i18n.F("Invalid value: %s", err), true)
				return m, nil
			}
			if err := m.storeSettings(); err != nil {
				m.setToast(i18n.F("Couldn't save: %s", err), true)
			} else {
				m.setToast(i18n.T("Setting saved!"), false)
			}
			m.modal = ModalNone
			return m, nil
		}
		if m.remoteField() != "" {
			return m, m.pickRemote(&m.editSettingIn, msg)
		}
		var cmd tea.Cmd
		m.editSettingIn, cmd = m.editSettingIn.Update(msg)
		return m, cmd

	case ModalStream:
		layoutIdx, apartIdx, stageFirstIdx, maxFocus := m.streamExtraFocusIndices()
		switch key {
		case "ctrl+l":
			m.openLayoutEditorFrom(ModalStream, m.streamTargets)
			return m, nil
		case homeKey:
			m.sendHome()
			return m, nil
		case "tab", "down":
			m.streamFocus = (m.streamFocus + 1) % (maxFocus + 1)
			m.syncStreamFocus()
			return m, nil
		case "shift+tab", "up":
			m.streamFocus = (m.streamFocus + maxFocus) % (maxFocus + 1)
			m.syncStreamFocus()
			return m, nil
		case " ":
			switch m.streamFocus {
			case 3:
				m.streamCovers = !m.streamCovers
				return m, nil
			case 4:
				m.streamOST = !m.streamOST
				return m, nil
			case 5:
				m.streamReencode = !m.streamReencode
				return m, nil
			case 6:
				m.openSkipCodecsModal(ModalStream)
				return m, nil
			case 7:
				m.streamIfExists = uploadIfExists.next(m.streamIfExists, 1)
				return m, nil
			default:
				if m.streamFocus == layoutIdx {
					m.openLayoutEditorFrom(ModalStream, m.streamTargets)
					return m, nil
				}
				if apartIdx >= 0 && m.streamFocus == apartIdx {
					m.toggleApart()
					return m, nil
				}
				if stageFirstIdx >= 0 && m.streamFocus == stageFirstIdx {
					m.streamStageFirst = !m.streamStageFirst
					return m, nil
				}
			}
		case "left", "right":
			if m.streamFocus == 0 && key == editKey && editAuto(&m.streamContainerIn, m.autoContainer(), &m.streamPut) {
				return m, nil
			}
			if m.streamFocus == 1 && cycleRemote(&m.streamRemoteIn, key, m.destinations()) {
				return m, nil
			}
			if m.streamFocus == 7 {
				step := 1
				if key == "left" {
					step = -1
				}
				m.streamIfExists = uploadIfExists.next(m.streamIfExists, step)
				return m, nil
			}
		case "enter":
			if m.streamFocus == layoutIdx {
				m.openLayoutEditorFrom(ModalStream, m.streamTargets)
				return m, nil
			}
			remote, chosen := m.destination(m.streamRemoteIn)
			if remote == "" {
				m.setToast(i18n.T("Give the rclone remote path (e.g. gdrive:Animes)"), true)
				return m, nil
			}
			pass := m.streamPassword()
			if pass == "" {
				m.setToast(i18n.T("Give a password (or set ANICLI_PASSWORD / a default password)"), true)
				m.streamFocus = 2
				m.syncStreamFocus()
				return m, nil
			}
			reenc := m.streamReencoding()
			start := func() tea.Cmd {
				m.modal = ModalNone
				m.streamRemoteChosen = chosen
				m.startStreamJobWithOpts(m.streamInto(), remote, pass, m.streamCovers, m.streamOST, reenc)
				m.streamTargets, m.streamBatches, m.streamIfExists, m.streamRemoteChosen = nil, nil, "", false
				if m.streamFromSelection {
					m.clearSelection()
					m.streamFromSelection = false
				}
				m.tab = TabTransfers
				return nil
			}
			if m.streamIfExists == archive.IfExistsReplace {
				m.openConfirm(confirmState{
					title:    i18n.T("Replace the container?"),
					lines:    m.replaceWarning(),
					yesLabel: i18n.T("Replace"),
					danger:   true,
					onYes:    start,
				})
				return m, nil
			}
			return m, start()
		}

		var cmd tea.Cmd
		switch m.streamFocus {
		case 0:
			m.streamContainerIn, cmd = m.streamContainerIn.Update(msg)
		case 1:
			m.streamRemoteIn, cmd = m.streamRemoteIn.Update(msg)
		case 2:
			m.streamPassIn, cmd = m.streamPassIn.Update(msg)
		}
		return m, cmd
	}
	return m, nil
}

// --- Modal helpers ---

// ifExistsChoices are the answers to "If it exists", with what each does. The
// first one is the default.
type ifExistsChoices []struct {
	value       archive.IfExists
	label, hint i18n.Text
}

var (
	uploadIfExists = ifExistsChoices{
		{archive.IfExistsAdd, "add##if exists", "Sends only what is missing"},
		{archive.IfExistsReplace, "replace##if exists", "What is only there is lost"},
		{archive.IfExistsSkip, "skip##if exists", "Sends nothing"},
	}
	muxIfExists = append(ifExistsChoices{
		{archive.IfExistsUpgrade, "upgrade##if exists", "In place of the old episodes"},
	}, uploadIfExists...)
)

func (cs ifExistsChoices) index(v archive.IfExists) int {
	for i, c := range cs {
		if c.value == v {
			return i
		}
	}
	return 0
}

func (cs ifExistsChoices) next(v archive.IfExists, step int) archive.IfExists {
	n := len(cs)
	return cs[(cs.index(v)+step+n)%n].value
}

func (cs ifExistsChoices) row(v archive.IfExists) (row, hint string) {
	c := cs[cs.index(v)]
	return i18n.F("If it exists: ‹ %s ›", i18n.T(c.label)), i18n.T(c.hint)
}

func (m *Model) streamExtraFocusIndices() (layoutIdx, apartIdx, stageFirstIdx, maxFocus int) {
	layoutIdx = 8
	apartIdx = -1
	stageFirstIdx = -1
	maxFocus = 8
	if m.severalAnime() {
		maxFocus++
		apartIdx = maxFocus
	}
	if m.streamHasNyaa {
		maxFocus++
		stageFirstIdx = maxFocus
	}
	return layoutIdx, apartIdx, stageFirstIdx, maxFocus
}

// streamPassword is the one that the upload window would encrypt with.
func (m *Model) streamPassword() string {
	return cmp.Or(m.streamPassIn.Value(), os.Getenv(config.EnvPasswordVar), m.settings.DefaultPassword)
}

// streamReencoding is how the upload window would re-encode.
func (m *Model) streamReencoding() transfer.ReencodeOptions {
	re := transfer.ReencodeOptionsFromSettings(m.settings)
	re.Enabled = m.streamReencode
	re.DisableSkipSameCodec = !m.streamSkipSame
	re.SkipCodecs = append([]string(nil), m.streamSkipCodecs...)
	return re
}

// openStreamModal opens the upload window. apart is what it starts with when targets
// are of several anime: a container for each.
func (m *Model) openStreamModal(targets []string, apart bool) tea.Cmd {
	m.preview.stop()
	m.streamTargets = append([]string(nil), targets...)
	m.sortStream()
	m.streamFromSelection = false
	m.streamApart = apart
	m.streamIfExists = archive.IfExistsAdd
	m.streamHasNyaa = len(paths.PartitionAllTargets(targets).Nyaas) > 0
	m.streamStageFirst = false
	m.streamCovers = m.settings.IncludeCovers
	m.streamOST = m.settings.IncludeOST
	m.streamReencode = m.settings.FFmpegReencode
	m.streamSkipSame = m.settings.FFmpegSkipSameCodec
	m.streamSkipCodecs = config.ParseSkipCodecs(m.settings.FFmpegSkipCodecs...)
	m.streamFocus = 0
	m.modalScroll = 0
	m.streamContainerIn.SetValue("")
	m.streamPut = ""
	m.resetDestination(&m.streamRemoteIn)
	m.streamPassIn.SetValue("")
	switch {
	case os.Getenv(config.EnvPasswordVar) != "":
		m.streamPassIn.Placeholder = i18n.F("(using %s)", config.EnvPasswordVar)
	case m.settings.DefaultPassword != "":
		m.streamPassIn.Placeholder = i18n.T("(using the default password)")
	default:
		m.streamPassIn.Placeholder = i18n.T("Encryption password")
	}
	m.syncStreamFocus()
	m.modal = ModalStream
	m.streamSizeSeq++
	m.streamSizeLoading = true
	m.streamSizeSum = nil
	return m.cmdComputeSize(m.streamSizeSeq, ModalStream, targets)
}

func (m *Model) syncStreamFocus() {
	m.streamContainerIn.Blur()
	m.streamRemoteIn.Blur()
	m.streamPassIn.Blur()
	switch m.streamFocus {
	case 0:
		m.streamContainerIn.Focus()
	case 1:
		m.streamRemoteIn.Focus()
	case 2:
		m.streamPassIn.Focus()
	}
}

func (m *Model) openSaveListModal(targets []string) {
	m.saveListTargets = append([]string(nil), targets...)
	m.saveListFromSelection = false
	m.saveListIn.SetValue("")
	m.saveListIn.Focus()
	m.modal = ModalSaveList
}

func (m *Model) applySettingEdit(key, val string) error {
	switch key {
	case "download_dir":
		m.settings.DownloadDir = val
	case "temp_dir":
		m.settings.TempDir = val
	case "temp_remote":
		m.settings.TempRemote = val
	case "default_remote":
		m.settings.EditDefaultRemote(val)
		m.remotesChanged()
	case "google_client":
		var c gdrive.Client
		if val != "" {
			var err error
			if c, err = gdrive.ReadClient(val); err != nil {
				return err
			}
		}
		m.settings.GoogleClientID, m.settings.GoogleClientSecret = c.ID, c.Secret
	case "second_copy":
		if err := m.settings.SetSecondCopy(val); err != nil {
			return err
		}
		m.backup.looked, m.backup.secondErr = "", ""
		m.seeSecond()
	case "sync_remote":
		m.settings.SyncRemote = val
	case "default_password":
		m.settings.DefaultPassword = val
	case "threads":
		n, err := strconv.Atoi(val)
		if err != nil {
			return err
		}
		m.settings.Threads = n
	case "concurrency":
		n, err := strconv.Atoi(val)
		if err != nil {
			return err
		}
		m.settings.Concurrency = n
	case "chunk_size_mb":
		n, err := strconv.Atoi(val)
		if err != nil {
			return err
		}
		m.settings.ChunkSizeMB = n
	case "ram_buffer_mb":
		n, err := strconv.Atoi(val)
		if err != nil {
			return err
		}
		m.settings.RAMBufferMB = n
	case "drive_chunk_size":
		m.settings.DriveChunkSize = val
	case "rclone_flags":
		if val == "" {
			m.settings.RcloneFlags = nil
		} else {
			m.settings.RcloneFlags = strings.Fields(val)
		}
	case "ffmpeg_codec":
		m.settings.FFmpegCodec = val
	case "ffmpeg_crf":
		n, err := strconv.Atoi(val)
		if err != nil {
			return err
		}
		m.settings.FFmpegCRF = n
	case "ffmpeg_preset":
		m.settings.FFmpegPreset = val
	case "ffmpeg_threads":
		n, err := strconv.Atoi(val)
		if err != nil {
			return err
		}
		m.settings.FFmpegThreads = n
	case "ffmpeg_audio":
		m.settings.FFmpegAudio = val
	case "ffmpeg_extra_args":
		m.settings.FFmpegExtraArgs = val
	case "mal_client_id":
		m.settings.MALClientID = val
	case "mal_redirect_uri":
		m.settings.MALRedirectURI = val
	case "nyaa_base_url":
		m.settings.NyaaBaseURL = val
	case "torrent_seed_ratio":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return err
		}
		m.settings.TorrentSeedRatio = f
	case "player_cmd":
		if _, err := player.ResolveLauncher(val); err != nil {
			return err
		}
		m.settings.PlayerCmd = val
	case "player_bind":
		m.settings.PlayerBind = val
	case "player_port":
		n, err := strconv.Atoi(strings.TrimSpace(nonEmptyStr(val, "0")))
		if err != nil || n < 0 || n > 65535 {
			return i18n.Errorf("invalid port %q (0 = random, 1–65535)", val)
		}
		m.settings.PlayerPort = n
	case "library_port":
		if err := m.setLibraryPort(val); err != nil {
			return err
		}
	}
	m.settings = m.settings.Clamped()
	return nil
}

// --- Selection & background transfer launchers ---

func (m *Model) clearSelection() {
	m.selected = make(map[string]bool)
	m.selCur = 0
	m.selLocIdx = 0
	m.selOriginList = ""
}

// dispatchTargetAction handles d, D, s, v, and w for a resolved target slice and clears
// m.selected once a transfer is queued or list save succeeds when fromSelection is true.
// apart has the upload of several anime start with a container for each. A layout that
// was changed is that of one container.
func (m *Model) dispatchTargetAction(key string, targets []string, apart, fromSelection bool) (tea.Cmd, bool) {
	switch key {
	case "d", "D":
		cmd := m.openDownloadModal(targets)
		m.dlFromSelection = fromSelection
		if targetsHaveRemoteArchive(targets) && m.effectiveRemotePassword("") == "" {
			m.dlFocus = 5
			m.syncDownloadFocus()
		}
		return cmd, true
	case "s":
		cmd := m.openStreamModal(targets, apart && !paths.PartitionAllTargets(targets).HasCustomLayout())
		m.streamFromSelection = fromSelection
		return cmd, true
	case "v":
		m.modal = ModalNone
		m.startCoversJob(targets)
		if fromSelection {
			m.clearSelection()
		}
		m.tab = TabTransfers
		return nil, true
	case "w":
		m.openSaveListModal(targets)
		m.saveListFromSelection = fromSelection
		return nil, true
	case "P":
		return m.startPlay(playRequest{targets: targets}), true
	}
	return nil, false
}

func (m *Model) toggleSelected(remotePath string) {
	if m.selected[remotePath] {
		delete(m.selected, remotePath)
	} else {
		m.selected[remotePath] = true
	}
}

func (m *Model) selectedList() []string {
	out := make([]string, 0, len(m.selected))
	for p := range m.selected {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return paths.NaturalCompare(out[i], out[j]) < 0 })
	return out
}

func (m *Model) activeBrowserTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
		return []string{paths.JoinRemote(m.curPath, m.visFiles[m.browserCur].Name)}
	}
	return nil
}

func (m *Model) activeCatalogTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
		return []string{m.catVis[m.catCur].Folder()}
	}
	return nil
}

func (m *Model) addJob(kind, label string) (*TransferJob, context.Context) {
	return m.addJobAt(-1, kind, label, nil, "", "")
}

// addJobAt lists a job at position at of the list (-1: on top, focused).
func (m *Model) addJobAt(at int, kind, label string, saved *queue.Job, pass, srcPass string) (*TransferJob, context.Context) {
	ctx := m.ctx
	if kind != jobKindPlay {
		ctx = traffic.Transfer(ctx)
	}
	jobCtx, cancel := context.WithCancel(ctx)
	m.jobsMu.Lock()
	m.nextJobID++
	j := &TransferJob{
		ID:       m.nextJobID,
		Kind:     kind,
		Label:    label,
		Tracker:  transfer.NewTracker(label, nil),
		Cancel:   cancel,
		saved:    saved,
		password: pass,
		srcPass:  srcPass,
	}
	if at >= 0 && at <= len(m.jobs) {
		m.jobs = slices.Insert(m.jobs, at, j)
	} else {
		m.jobs = append([]*TransferJob{j}, m.jobs...)
		m.transfCur = 0
	}
	m.jobsMu.Unlock()
	return j, jobCtx
}

func (m *Model) enqueueJob(kind, label string, run func(context.Context, *TransferJob)) *TransferJob {
	return m.enqueueJobAt(-1, kind, label, nil, "", "", run)
}

func (m *Model) enqueueJobAt(at int, kind, label string, saved *queue.Job, pass, srcPass string, run func(context.Context, *TransferJob)) *TransferJob {
	job, jobCtx := m.addJobAt(at, kind, label, saved, pass, srcPass)
	m.jobsMu.Lock()
	hasRunning := false
	for _, existing := range m.jobs {
		if existing != job && existing.Running && !existing.Done {
			hasRunning = true
			break
		}
	}
	m.jobQueue = append(m.jobQueue, &queuedTransferJob{
		job: job,
		ctx: jobCtx,
		run: run,
	})
	queuePos := len(m.jobQueue)
	m.refreshQueueMessagesLocked()
	if !m.queueRunning {
		m.queueRunning = true
		done := make(chan struct{})
		m.queueDone = done
		go m.runJobQueue(done)
	}
	m.jobsMu.Unlock()
	if hasRunning || queuePos > 1 {
		m.setToast(i18n.F("In the queue (#%d): %s", queuePos, label), false)
	}
	return job
}

func (m *Model) refreshQueueMessagesLocked() {
	for i, q := range m.jobQueue {
		if q.job.Done || q.job.Running {
			continue
		}
		q.job.Tracker.SetStage(transfer.StageIdle, i18n.F("In the queue (#%d · u:prioritise · x:remove)", i+1))
	}
}

func (m *Model) removeFromQueueLocked(job *TransferJob) {
	kept := m.jobQueue[:0]
	for _, q := range m.jobQueue {
		if q.job != job {
			kept = append(kept, q)
		}
	}
	m.jobQueue = kept
}

func (m *Model) promoteQueuedJobLocked(job *TransferJob) int {
	idx := -1
	for i, q := range m.jobQueue {
		if q.job == job {
			idx = i
			break
		}
	}
	if idx <= 0 {
		if idx == 0 {
			return 1
		}
		return 0
	}
	m.jobQueue[idx], m.jobQueue[idx-1] = m.jobQueue[idx-1], m.jobQueue[idx]
	return idx
}

func (m *Model) runJobQueue(done chan struct{}) {
	defer func() {
		if done != nil {
			close(done)
		}
	}()
	for {
		m.jobsMu.Lock()
		if len(m.jobQueue) == 0 || m.ctx.Err() != nil {
			for _, rem := range m.jobQueue {
				if !rem.job.Done {
					rem.job.Tracker.SetStage(transfer.StageCancelled, i18n.T("Cancelled##stage"))
					rem.job.Done = true
				}
			}
			m.jobQueue = nil
			m.queueRunning = false
			m.jobsMu.Unlock()
			return
		}
		item := m.jobQueue[0]
		m.jobQueue = m.jobQueue[1:]
		if item.ctx.Err() != nil || item.job.Done {
			if !item.job.Done {
				item.job.Tracker.SetStage(transfer.StageCancelled, i18n.T("Taken off the queue"))
				item.job.Done = true
			}
			m.refreshQueueMessagesLocked()
			m.jobsMu.Unlock()
			continue
		}
		item.job.Running = true
		m.refreshQueueMessagesLocked()
		m.jobsMu.Unlock()

		// Reset job elapsed clock when actually dequeued so queue wait time does not skew Elapsed / AvgSpeed.
		item.job.Tracker.SetClock(nil)
		func() {
			defer func() {
				if r := recover(); r != nil {
					item.job.err = i18n.Errorf("the transfer broke down: %v", r)
					item.job.Tracker.SetError(item.job.err)
				}
			}()
			item.run(item.ctx, item.job)
		}()
		m.noteWork(item.job, true)
		if m.giveWay(item) {
			continue
		}

		waits := m.settleSaved(item.job)
		m.jobsMu.Lock()
		item.job.Running = false
		item.job.Done = !waits
		m.jobsMu.Unlock()
		if !waits {
			m.ring(item.job)
			m.gotReleases(item.job)
			m.noteEnd(item.job)
		}
		m.jobsFinished.Add(1)
		k := item.job.Kind
		if queue.Long(k) {
			m.secondsDone.Add(1)
		}
		if !waits && (k == queue.Move || k == queue.Join || item.job.err == nil && (k == "stream" || k == "upload" || k == "mux")) { // what failed may have moved a part
			m.uploadsDone.Add(1)
		}
	}
}

func (m *Model) startDownloadJob(targets []string) {
	m.startDownloadJobWithOpts(
		targets,
		m.settings.DownloadDir,
		m.effectiveRemotePassword(""),
		m.settings.IncludeCovers,
		m.settings.IncludeOST,
		transfer.ReencodeOptionsFromSettings(m.settings),
		false,
	)
}

// targetName is what t is called. A torrent's link has only its number.
func (m *Model) targetName(t string) string {
	if title := m.nyaaTitleCache[t]; title != "" && paths.ParseTarget(t).InnerPath == "" {
		return title
	}
	_, name, _ := paths.FormatTargetDisplay(t)
	return name
}

func (m *Model) startDownloadJobWithOpts(targets []string, destDir, remotePass string, includeCovers, includeOST bool, reencode transfer.ReencodeOptions, whatFits bool) {
	label := i18n.F("Download (%d target(s))", len(targets))
	if len(targets) == 1 {
		if nm := m.targetName(targets[0]); nm != "" {
			label = "↓ " + nm
		}
	}
	if strings.TrimSpace(destDir) == "" {
		destDir = m.settings.DownloadDir
	}
	if remotePass == "" {
		remotePass = m.effectiveRemotePassword("")
	}
	m.enqueueSaved(queue.Job{
		Kind:      queue.Download,
		Label:     label,
		Targets:   append([]string(nil), targets...),
		DestDir:   destDir,
		Covers:    includeCovers,
		OST:       includeOST,
		OSTFormat: m.settings.OSTFormat,
		Reencode:  reencode,
		WhatFits:  whatFits,
	}, remotePass, remotePass, nil)
}

func (m *Model) startStreamJobWithOpts(into []backup.Batch, remoteDir, password string, includeCovers, includeOST bool, reencode transfer.ReencodeOptions) {
	srcPass, batch := m.effectiveRemotePassword(""), ""
	if len(into) > 1 {
		batch = newBatch()
	}
	for _, j := range m.streamJobs(into, remoteDir, includeCovers, includeOST, reencode) {
		j.Batch = batch
		m.enqueueSaved(j, password, srcPass, nil)
	}
}

// streamJobs is the uploads that this starts, one for each container.
func (m *Model) streamJobs(into []backup.Batch, remoteDir string, includeCovers, includeOST bool, reencode transfer.ReencodeOptions) []queue.Job {
	var jobs []queue.Job
	typed := typedName(m.streamContainerIn, m.streamPut) // for one container
	for _, b := range into {
		name := nonEmptyStr(typed, b.Container)
		if len(b.Targets) > 1 && typed == "" {
			name = nonEmptyStr(b.Anime, name)
		}
		job := queue.Job{
			Kind:         queue.Stream,
			Label:        "↑ Stream " + nonEmptyStr(name, m.targetName(b.Targets[0])),
			Targets:      append([]string(nil), b.Targets...),
			RemoteDir:    remoteDir,
			RemoteChosen: m.streamRemoteChosen,
			Container:    typed,
			Automatic:    b.Container,
			IfExists:     m.streamIfExists,
			StageFirst:   m.streamStageFirst,
			Covers:       includeCovers,
			OST:          includeOST,
			OSTFormat:    m.settings.OSTFormat,
			Reencode:     reencode,
		}
		if len(into) > 1 {
			m.sentHome(&job)
		}
		jobs = append(jobs, job)
	}
	return jobs
}

// ostFormat is the only one that the OST comes in, as it is shown, or "".
func (m *Model) ostFormat() string { return strings.ToUpper(m.settings.OSTFormat) }

func (m *Model) ostFormatLabel() string {
	if format := m.ostFormat(); format != "" {
		return i18n.F("%s, if in both", format)
	}
	return i18n.T("All there are")
}

func (m *Model) nextOSTFormat() {
	at := max(slices.Index(config.OSTFormats, m.settings.OSTFormat), 0)
	m.settings.OSTFormat, _ = config.ParseOSTFormat(config.OSTFormats[(at+1)%len(config.OSTFormats)])
	m.saveSettings(i18n.F("Format of the OST: %s", m.ostFormatLabel()))
}

// ostRow is the row of a window that has the OST come along, with its mark.
func (m *Model) ostRow(mark string) string {
	if format := m.ostFormat(); format != "" {
		return i18n.F("%s Download OST in %s (Space)", mark, format)
	}
	return i18n.F("%s Download the OST too (Space)", mark)
}

func (m *Model) startCoversJob(targets []string) {
	m.enqueueSaved(queue.Job{
		Kind:    queue.Covers,
		Label:   i18n.F("Covers (%d target(s))", len(targets)),
		Targets: append([]string(nil), targets...),
		DestDir: m.settings.DownloadDir,
	}, "", "", nil)
}

func (m *Model) startExtrasJob(targets []string, includeCovers, includeOST bool) {
	if !includeCovers && !includeOST {
		return
	}
	kind := "Extras"
	switch {
	case includeCovers && !includeOST:
		kind = i18n.T("Covers")
	case includeOST && !includeCovers:
		kind = "OST"
	default:
		kind = i18n.T("Cover+OST")
	}
	label := i18n.F("%s (%d target(s))", kind, len(targets))
	if len(targets) == 1 {
		_, nm, _ := paths.FormatTargetDisplay(targets[0])
		if nm != "" {
			label = kind + " " + nm
		}
	}

	m.enqueueSaved(queue.Job{
		Kind:      queue.Extras,
		Label:     label,
		Targets:   append([]string(nil), targets...),
		Covers:    includeCovers,
		OST:       includeOST,
		OSTFormat: m.settings.OSTFormat,
		DestDir:   m.settings.DownloadDir,
	}, "", "", nil)
}

func (m *Model) cancelAllJobs() {
	m.closing.Store(true) // only quitting cancels them all
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	m.stopMux()
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if j.Cancel != nil {
			j.Cancel()
		}
		if !j.Running && !j.Done {
			j.Done = true
			j.Tracker.SetStage(transfer.StageCancelled, i18n.T("Cancelled##stage"))
		}
	}
	m.jobQueue = nil
}

// shutdown cancels any active peek/jobs and waits boundedly for the transfer
// queue goroutine so embedded BitTorrent/rclone sessions close sockets cleanly.
func (m *Model) shutdown(timeout time.Duration) {
	defer func() {
		_ = m.watch.Flush()
		m.queue.Close() // what is not done is left for the next aniCLI
	}()
	m.cancelAllJobs()
	m.syncCancel()
	m.stopLibrary()
	if m.peekBox != nil {
		m.peekBox.Close()
	}
	archive.CloseWarmServes()
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	deadline := time.After(timeout)
	m.jobsMu.Lock()
	done := m.queueDone
	m.jobsMu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-deadline:
			return
		}
	}
	// Playback sessions and checked merges close their torrent session/stage
	// dir and rclone serves once their contexts are cancelled.
	played := make(chan struct{})
	go func() {
		m.playWG.Wait()
		m.muxWG.Wait()
		close(played)
	}()
	select {
	case <-played:
	case <-deadline:
	}
	appsync.Wait(time.Second) // for one that was cut short, to clean up
}

func (m *Model) enterWorldsubPublicMode() tea.Cmd {
	m.loggedIn = true
	m.authLoading = false
	m.client = anitsu.NewPublicClient("")
	m.userName = "World Cloud"
	m.loginURL = ""
	m.loginNote = ""
	m.tab = TabBrowser
	m.browserFilter = ""
	m.filterInput.SetValue("")
	m.curPath = paths.WorldsubTargetPrefix + "/0:"
	if m.wsLoaded && len(m.wsAll) > 0 {
		m.dirLoading = false
		m.applyListing(catalog.WorldsubListing(m.wsAll, m.curPath))
		return nil
	}
	m.dirLoading = true
	m.wsLoading = true
	return m.cmdLoadWorldsubCatalog(false)
}

func (m *Model) cycleCatalogLetter(delta int) {
	letters := []rune{0, '#', 'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H', 'I', 'J', 'K', 'L', 'M', 'N', 'O', 'P', 'Q', 'R', 'S', 'T', 'U', 'V', 'W', 'X', 'Y', 'Z'}
	idx := 0
	for i, r := range letters {
		if r == m.catLetter {
			idx = i
			break
		}
	}
	idx = (idx + delta + len(letters)) % len(letters)
	m.catLetter = letters[idx]
	m.catCur = 0
	m.catOff = 0
	m.filterCatalog()
}

// setToast shows a transient status message. Errors stay longer (12s) but
// still expire, so the footer never gets stuck on a stale message.
func (m *Model) setToast(text string, isErr bool) {
	m.statusMsg = text
	m.statusIsErr = isErr
	if isErr {
		m.statusUntil = time.Now().Add(12 * time.Second)
	} else {
		m.statusUntil = time.Now().Add(4 * time.Second)
	}
}

// applySettings has s followed where the model isn't at hand.
func applySettings(s config.Settings) {
	traffic.SetOff(!s.PlayerFirst)
	notify.SetOff(!s.Sound)
	i18n.Use(s.Language)
}

// saveSettings persists settings and reports failures instead of silently
// pretending the change was saved.
func (m *Model) saveSettings(okMsg string) {
	if err := m.storeSettings(); err != nil {
		m.setToast(i18n.F("Couldn't save the settings: %s", err), true)
		return
	}
	if okMsg != "" {
		m.setToast(okMsg, false)
	}
}

// storeSettings saves the settings that were changed here, and takes those
// that a sync or another aniCLI changed meanwhile.
func (m *Model) storeSettings() error {
	s, err := config.SaveChanges(m.asSaved, m.settings)
	if err != nil {
		applySettings(m.settings)
		return err
	}
	m.takeSettings(s)
	return nil
}

func (m *Model) isNarrow() bool {
	return m.width < 72
}

func lastSeg(p string) string {
	segs := paths.SplitRemote(p)
	if len(segs) == 0 {
		return i18n.T("file")
	}
	return segs[len(segs)-1]
}

func nonEmptyStr(s, fb string) string {
	if strings.TrimSpace(s) == "" {
		return fb
	}
	return s
}
