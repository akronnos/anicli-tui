package tui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/paths"
)

// --- Async MAL messages ---

type msgMALInitDone struct {
	client *mal.Client
	user   string
	items  []mal.UserAnimeItem
	err    error
}

type msgMALListLoaded struct {
	items []mal.UserAnimeItem
	err   error
}

type msgMALLoginStarted struct {
	url      string
	verifier string
	state    string
	cb       *mal.CallbackServer
	note     string
}

type msgMALLoginCode struct {
	code string
	err  error
}

type msgMALLoginComplete struct {
	client *mal.Client
	user   string
	err    error
}

type msgMALUpdated struct {
	malID   int64
	deleted bool
	status  mal.ListStatus
	title   string
	err     error
}

type msgMALRelationsResolved struct {
	relations map[int64][]mal.RelatedAnime
	changed   bool
}

type malStatusPillSlot struct {
	status string
	label  string
	start  int
	end    int
}

const (
	malSortDefault   = 0
	malSortAvailable = 1
	malSortScore     = 2
	malSortTitle     = 3
	malSortCount     = 4
)

func malSortLabel(mode int) string {
	switch mode {
	case malSortAvailable:
		return "Anitsu ✓"
	case malSortScore:
		return "Nota ★"
	case malSortTitle:
		return "A-Z"
	default:
		return "Recente"
	}
}

// --- Commands ---

func (m *Model) cmdInitMAL() tea.Cmd {
	ctx := m.ctx
	settings := m.settings
	return func() tea.Msg {
		tok, err := mal.LoadToken()
		if err != nil {
			return msgMALInitDone{err: err}
		}
		client := mal.NewClient(settings.EffectiveMALClientID(), settings.EffectiveMALClientSecret(), tok, true)
		user := tok.Username
		if user == "" {
			if prof, perr := client.GetMe(ctx); perr == nil {
				user = prof.Name
				tok.Username = prof.Name
				tok.UserID = prof.ID
				_ = mal.SaveToken(tok)
			}
		}
		items, err := client.GetUserAnimeList(ctx, "", "list_updated_at")
		if err != nil {
			return msgMALInitDone{client: client, user: user, err: err}
		}
		return msgMALInitDone{client: client, user: user, items: items}
	}
}

func (m *Model) cmdLoadMALList() tea.Cmd {
	ctx := m.ctx
	client := m.malClient
	return func() tea.Msg {
		if client == nil {
			return msgMALListLoaded{err: mal.ErrNoSession}
		}
		items, err := client.GetUserAnimeList(ctx, "", "list_updated_at")
		return msgMALListLoaded{items: items, err: err}
	}
}

func (m *Model) cmdStartMALLogin(clientID, clientSecret, redirectURI string) tea.Cmd {
	return func() tea.Msg {
		verifier, state, err := mal.GeneratePKCE()
		if err != nil {
			return msgToast{text: err.Error(), isErr: true}
		}
		u := mal.AuthorizeURL(mal.DefaultOAuthBase, clientID, redirectURI, verifier, state)
		cb, cbErr := mal.StartCallbackServer(redirectURI, state)
		note := fmt.Sprintf("Aguardando retorno em %s (ou cole a URL/código abaixo).", redirectURI)
		if cbErr != nil {
			note = cbErr.Error()
		}
		if berr := auth.OpenBrowser(u); berr != nil {
			note = "Abra o link no navegador e cole a URL de retorno ou o `code` abaixo."
		}
		return msgMALLoginStarted{
			url:      u,
			verifier: verifier,
			state:    state,
			cb:       cb,
			note:     note,
		}
	}
}

func (m *Model) cmdWaitMALCallback(cb *mal.CallbackServer) tea.Cmd {
	if cb == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case code := <-cb.CodeChan():
			return msgMALLoginCode{code: code}
		case err := <-cb.ErrChan():
			return msgMALLoginCode{err: err}
		case <-time.After(mal.LoginTimeout):
			return msgMALLoginCode{err: mal.ErrTimeout}
		}
	}
}

func (m *Model) cmdExchangeMALCode(clientID, clientSecret, redirectURI, code, verifier string) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		tok, err := mal.ExchangeCode(ctx, mal.DefaultOAuthBase, clientID, clientSecret, redirectURI, code, verifier)
		if err != nil {
			return msgMALLoginComplete{err: err}
		}
		client := mal.NewClient(clientID, clientSecret, tok, true)
		if prof, perr := client.GetMe(ctx); perr == nil {
			tok.Username = prof.Name
			tok.UserID = prof.ID
		}
		if err := mal.SaveToken(tok); err != nil {
			return msgMALLoginComplete{err: err}
		}
		client = mal.NewClient(clientID, clientSecret, tok, true)
		return msgMALLoginComplete{client: client, user: tok.Username}
	}
}

func (m *Model) cmdUpdateMAL(malID int64, title string, input mal.UpdateInput) tea.Cmd {
	ctx := m.ctx
	client := m.malClient
	return func() tea.Msg {
		if client == nil {
			return msgMALUpdated{malID: malID, title: title, err: mal.ErrNoSession}
		}
		st, err := client.UpdateAnimeStatus(ctx, malID, input)
		return msgMALUpdated{malID: malID, title: title, status: st, err: err}
	}
}

func (m *Model) cmdDeleteMAL(malID int64, title string) tea.Cmd {
	ctx := m.ctx
	client := m.malClient
	return func() tea.Msg {
		if client == nil {
			return msgMALUpdated{malID: malID, title: title, err: mal.ErrNoSession}
		}
		err := client.DeleteAnimeStatus(ctx, malID)
		return msgMALUpdated{malID: malID, title: title, deleted: true, err: err}
	}
}

// --- Matching & Filtering ---

func (m *Model) cmdResolveMALRelations() tea.Cmd {
	if m.malClient == nil || m.malRelationsResolving || len(m.malMatched) == 0 {
		return nil
	}
	hasUnmatched := false
	for _, it := range m.malMatched {
		if !it.AvailableInAnitsu() && it.Item.Node.ID > 0 {
			hasUnmatched = true
			break
		}
	}
	if !hasUnmatched {
		return nil
	}
	m.malRelationsResolving = true
	ctx := m.ctx
	client := m.malClient
	matchedCopy := append([]mal.MatchedAnime(nil), m.malMatched...)
	return func() tea.Msg {
		rels, changed := mal.ResolveMissingRelations(ctx, client, matchedCopy, 30)
		return msgMALRelationsResolved{relations: rels, changed: changed}
	}
}

func (m *Model) rematchMAL() {
	if len(m.malRelations) == 0 {
		m.malRelations = mal.LoadRelationsCache()
	}
	entries := catalog.MergeEntries(m.allCatalogEntries(), m.cloudFolders)
	m.malMatched = mal.MatchAgainstCatalogWithRelations(m.malRaw, entries, m.malRelations)
	m.malIndex = mal.BuildIndex(m.malMatched)
	m.filterMAL()
}

func (m *Model) malStatusCounts() map[string]int {
	counts := make(map[string]int, len(mal.AllStatuses))
	for _, it := range m.malMatched {
		if m.malAvailOnly && !it.AvailableInAnitsu() {
			continue
		}
		counts[""]++
		counts[it.Item.ListStatus.Status]++
	}
	return counts
}

func (m *Model) setMALStatusFilter(status string) {
	m.malStatusFilter = status
	m.malCur = 0
	m.malOff = 0
	m.filterMAL()
}

func (m *Model) filterMAL() {
	q := strings.TrimSpace(m.malFilter)
	out := make([]mal.MatchedAnime, 0, len(m.malMatched))
	for _, it := range m.malMatched {
		if m.malStatusFilter != "" && it.Item.ListStatus.Status != m.malStatusFilter {
			continue
		}
		if m.malAvailOnly && !it.AvailableInAnitsu() {
			continue
		}
		if q != "" {
			ok := catalog.Matches(it.Item.Node.Title, q) ||
				catalog.Matches(it.Item.Node.AlternativeTitles.En, q) ||
				(it.AnitsuEntry != nil && catalog.Matches(it.AnitsuEntry.Title, q))
			if !ok {
				continue
			}
		}
		out = append(out, it)
	}
	switch m.malSortMode {
	case malSortAvailable:
		sort.SliceStable(out, func(i, j int) bool {
			ai, aj := out[i].AvailableInAnitsu(), out[j].AvailableInAnitsu()
			if ai != aj {
				return ai
			}
			return out[i].Item.ListStatus.Score > out[j].Item.ListStatus.Score
		})
	case malSortScore:
		sort.SliceStable(out, func(i, j int) bool {
			si, sj := out[i].Item.ListStatus.Score, out[j].Item.ListStatus.Score
			if si != sj {
				return si > sj
			}
			return strings.ToLower(out[i].Item.Node.Title) < strings.ToLower(out[j].Item.Node.Title)
		})
	case malSortTitle:
		sort.SliceStable(out, func(i, j int) bool {
			return strings.ToLower(out[i].Item.Node.Title) < strings.ToLower(out[j].Item.Node.Title)
		})
	}
	m.malVis = out
	if m.malCur >= len(m.malVis) {
		m.malCur = max(0, len(m.malVis)-1)
	}
}

func (m *Model) cycleMALStatusFilter(delta int) {
	idx := 0
	for i, st := range mal.AllStatuses {
		if st == m.malStatusFilter {
			idx = i
			break
		}
	}
	idx = (idx + delta + len(mal.AllStatuses)) % len(mal.AllStatuses)
	m.malStatusFilter = mal.AllStatuses[idx]
	m.malCur = 0
	m.malOff = 0
	m.filterMAL()
}

func (m *Model) activeMALTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
		if f := m.malVis[m.malCur].AnitsuFolder(); f != "" {
			return []string{f}
		}
	}
	return nil
}

func (m *Model) allMatchedMALFolders() []string {
	seen := make(map[string]struct{}, len(m.malVis))
	var out []string
	for _, it := range m.malVis {
		f := strings.Trim(strings.TrimSpace(it.AnitsuFolder()), "/")
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	return out
}

// --- Modal Openers ---

func (m *Model) openMALLoginModal() {
	if m.malLoginCB != nil {
		m.malLoginCB.Close()
		m.malLoginCB = nil
	}
	m.malLoginStep = 0
	m.malLoginFocus = 0
	m.malLoginURL = ""
	m.malLoginVerifier = ""
	m.malLoginState = ""
	m.malLoginNote = ""
	m.malClientIDIn.SetValue(m.settings.EffectiveMALClientID())
	m.malSecretIn.SetValue(m.settings.EffectiveMALClientSecret())
	m.malRedirectIn.SetValue(m.settings.MALRedirectURI)
	m.malCodeIn.SetValue("")
	m.syncMALLoginFocus()
	m.modalScroll = 0
	m.modal = ModalMALLogin
}

func (m *Model) syncMALLoginFocus() {
	m.malClientIDIn.Blur()
	m.malSecretIn.Blur()
	m.malRedirectIn.Blur()
	m.malCodeIn.Blur()
	if m.malLoginStep == 1 {
		m.malCodeIn.Focus()
		return
	}
	switch m.malLoginFocus {
	case 0:
		m.malClientIDIn.Focus()
	case 1:
		m.malSecretIn.Focus()
	case 2:
		m.malRedirectIn.Focus()
	}
}

func (m *Model) openMALEditFor(malID int64, title string, totalEps int, existing *mal.UserAnimeItem) {
	if !m.malConnected {
		m.openMALLoginModal()
		m.setToast("Conecte sua conta MAL primeiro para editar status", false)
		return
	}
	if malID <= 0 {
		m.setToast("Anime sem MAL ID no catálogo (aperte 'r' no Catálogo para atualizar)", true)
		return
	}
	m.malEditID = malID
	m.malEditTitle = title
	m.malEditTotalEps = totalEps
	m.malEditFocus = 0
	m.malEditStatusIdx = 0 // watching
	score := 0
	eps := 0
	if existing != nil {
		for i, st := range mal.EditableStatuses {
			if st == existing.ListStatus.Status {
				m.malEditStatusIdx = i
				break
			}
		}
		score = existing.ListStatus.Score
		eps = existing.ListStatus.NumEpisodesWatched
		if m.malEditTotalEps <= 0 {
			m.malEditTotalEps = existing.Node.NumEpisodes
		}
	} else {
		// Default new additions to Plan to Watch
		m.malEditStatusIdx = 1
	}
	m.malEditScoreIn.SetValue(strconv.Itoa(score))
	m.malEditEpsIn.SetValue(strconv.Itoa(eps))
	m.syncMALEditFocus()
	m.modalScroll = 0
	m.modal = ModalMALEdit
}

func (m *Model) syncMALEditFocus() {
	m.malEditScoreIn.Blur()
	m.malEditEpsIn.Blur()
	switch m.malEditFocus {
	case 1:
		m.malEditScoreIn.Focus()
	case 2:
		m.malEditEpsIn.Focus()
	}
}

// resolveFocusedAnimeForMAL looks up the MAL ID and existing status for the
// currently focused item across MAL, Catálogo, Buscar, or Acervo.
func (m *Model) openMALEditFromCurrentTab() {
	switch m.tab {
	case TabMAL:
		if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
			it := m.malVis[m.malCur].Item
			m.openMALEditFor(it.Node.ID, it.Node.Title, it.Node.NumEpisodes, &it)
		}
	case TabCatalog:
		if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
			e := m.catVis[m.catCur]
			eps := 0
			if e.Episodes != nil {
				eps = int(*e.Episodes)
			}
			var ex *mal.UserAnimeItem
			if it, ok := m.malIndex.Lookup(e.MALID, e.Folder()); ok {
				ex = &it
			}
			malID := e.MALID
			if malID == 0 && ex != nil {
				malID = ex.Node.ID
			}
			m.openMALEditFor(malID, e.Title, eps, ex)
		}
	case TabSearch:
		if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
			h := m.gSearchHits[m.gSearchCur]
			eps := 0
			if h.Episodes != nil {
				eps = int(*h.Episodes)
			}
			var ex *mal.UserAnimeItem
			if it, ok := m.malIndex.Lookup(h.MALID, h.Path); ok {
				ex = &it
			}
			malID := h.MALID
			if malID == 0 && ex != nil {
				malID = ex.Node.ID
			}
			m.openMALEditFor(malID, h.Name, eps, ex)
		}
		case TabBrowser:
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			rp := paths.JoinRemote(m.curPath, m.visFiles[m.browserCur].Name)
			matched := catalog.MatchCovers(m.allCatalogEntries(), []string{rp})
			for _, e := range matched {
				eps := 0
				if e.Episodes != nil {
					eps = int(*e.Episodes)
				}
				var ex *mal.UserAnimeItem
				if it, ok := m.malIndex.Lookup(e.MALID, e.Folder()); ok {
					ex = &it
				}
				malID := e.MALID
				if malID == 0 && ex != nil {
					malID = ex.Node.ID
				}
				m.openMALEditFor(malID, e.Title, eps, ex)
				return
			}
			m.setToast("Pasta/arquivo não mapeado a um anime do catálogo MAL", true)
		}
	}
}

// --- Key handlers for TabMAL and MAL Modals ---

func (m *Model) handleMALKey(key string) (tea.Model, tea.Cmd) {
	if !m.malConnected {
		if key == "enter" || key == "L" || key == "l" {
			m.openMALLoginModal()
		}
		return m, nil
	}
	switch key {
	case "up", "k":
		if m.malCur > 0 {
			m.malCur--
		}
	case "down", "j":
		if m.malCur+1 < len(m.malVis) {
			m.malCur++
		}
	case "pgup":
		m.malCur = max(0, m.malCur-10)
	case "pgdown":
		m.malCur = min(max(0, len(m.malVis)-1), m.malCur+10)
	case "g":
		m.malCur = 0
	case "G":
		m.malCur = max(0, len(m.malVis)-1)
	case "[":
		m.cycleMALStatusFilter(-1)
	case "]":
		m.cycleMALStatusFilter(1)
	case "t":
		m.setMALStatusFilter(mal.StatusAll)
	case "a":
		m.setMALStatusFilter(mal.StatusWatching)
	case "p":
		m.setMALStatusFilter(mal.StatusPlanToWatch)
	case "C":
		m.setMALStatusFilter(mal.StatusCompleted)
	case "h":
		m.setMALStatusFilter(mal.StatusOnHold)
	case "x":
		m.setMALStatusFilter(mal.StatusDropped)
	case "S":
		m.malSortMode = (m.malSortMode + 1) % malSortCount
		m.malCur = 0
		m.malOff = 0
		m.filterMAL()
		m.setToast("MAL ordem: "+malSortLabel(m.malSortMode), false)
	case "o":
		m.malAvailOnly = !m.malAvailOnly
		m.malCur = 0
		m.malOff = 0
		m.filterMAL()
		if m.malAvailOnly {
			m.setToast("MAL: mostrando apenas disponíveis no Anitsu", false)
		} else {
			m.setToast("MAL: mostrando toda a lista", false)
		}
	case "f":
		m.filterActive = true
		m.filterInput.Placeholder = "Filtrar lista MAL..."
		m.filterInput.SetValue(m.malFilter)
		m.filterInput.Focus()
	case "esc":
		if m.malFilter != "" {
			m.malFilter = ""
			m.filterInput.SetValue("")
			m.filterMAL()
		}
	case "r":
		m.malLoading = true
		cmds := []tea.Cmd{m.cmdLoadMALList()}
		if !m.catLoading {
			m.catLoading = true
			cmds = append(cmds, m.cmdLoadCatalog(true))
		}
		if !m.wsLoading {
			m.wsLoading = true
			cmds = append(cmds, m.cmdLoadWorldsubCatalog(true))
		}
		if m.client != nil && !m.cloudLoading {
			m.cloudLoading = true
			cmds = append(cmds, m.cmdLoadCloudFolders(true))
		}
		return m, tea.Batch(cmds...)
	case "L":
		m.openMALLoginModal()
	case "m":
		m.openMALEditFromCurrentTab()
	case " ":
		if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
			if f := m.malVis[m.malCur].AnitsuFolder(); f != "" {
				m.toggleSelected(f)
			} else {
				m.setToast("Anime não encontrado no acervo Anitsu", true)
			}
			if m.malCur+1 < len(m.malVis) {
				m.malCur++
			}
		}
	case "c":
		m.clearSelection()
		m.setToast("Seleção limpa", false)
	case "enter", "l", "right":
		if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
			if f := m.malVis[m.malCur].AnitsuFolder(); f != "" {
				return m, m.openPathInBrowser(f, false)
			}
			m.openMALEditFromCurrentTab()
		}
	case "O":
		if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
			it := m.malVis[m.malCur]
			if f := it.AnitsuFolder(); f != "" {
				return m, m.openPathLocation(f)
			}
			return m, m.openSearchWithQuery(it.Item.Node.Title)
		}
	case "d", "D", "s", "v", "w":
		targets := m.activeMALTargets()
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, false, len(m.selected) > 0)
			return m, cmd
		}
		if key == "w" {
			m.setToast("Nenhum anime disponível no Anitsu selecionado", true)
		} else if key != "v" {
			m.setToast("Selecione um anime disponível no Anitsu (✓)", true)
		}
	case "z":
		targets := m.activeMALTargets()
		if len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "i":
		if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
			if f := m.malVis[m.malCur].AnitsuFolder(); f != "" {
				return m, m.openInspectModal(f)
			}
			m.setToast("Anime não disponível no Anitsu para inspeção", true)
		}
	case "E":
		all := m.allMatchedMALFolders()
		if len(all) > 0 {
			m.openSaveListModal(all)
		} else {
			m.setToast("Nenhum anime disponível no Anitsu neste filtro MAL", true)
		}
	}
	return m, nil
}

func (m *Model) handleMALLoginModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.malLoginStep == 0 {
		switch key {
		case "tab", "down":
			m.malLoginFocus = (m.malLoginFocus + 1) % 3
			m.syncMALLoginFocus()
			return m, nil
		case "shift+tab", "up":
			m.malLoginFocus = (m.malLoginFocus + 2) % 3
			m.syncMALLoginFocus()
			return m, nil
		case "enter":
			cid := strings.TrimSpace(m.malClientIDIn.Value())
			if cid == "" {
				m.malLoginNote = "Informe seu MAL Client ID (crie grátis em myanimelist.net/apiconfig)."
				return m, nil
			}
			sec := strings.TrimSpace(m.malSecretIn.Value())
			redir := strings.TrimSpace(m.malRedirectIn.Value())
			if redir == "" {
				redir = config.DefaultMALRedirect
			}
			m.settings.MALClientID = cid
			m.settings.MALClientSecret = sec
			m.settings.MALRedirectURI = redir
			_ = config.Save(m.settings)
			return m, m.cmdStartMALLogin(cid, sec, redir)
		}
		var cmd tea.Cmd
		switch m.malLoginFocus {
		case 0:
			m.malClientIDIn, cmd = m.malClientIDIn.Update(msg)
		case 1:
			m.malSecretIn, cmd = m.malSecretIn.Update(msg)
		case 2:
			m.malRedirectIn, cmd = m.malRedirectIn.Update(msg)
		}
		return m, cmd
	}

	// Step 1: waiting for callback or manual URL/code paste
	if key == "enter" {
		raw := strings.TrimSpace(m.malCodeIn.Value())
		if raw == "" {
			m.malLoginNote = "Aguardando callback ou cole a URL/code acima."
			return m, nil
		}
		code, _, err := mal.ExtractCodeFromInput(raw)
		if err != nil {
			m.malLoginNote = "Entrada inválida: " + err.Error()
			return m, nil
		}
		m.malLoginNote = "Trocando código por token MAL..."
		return m, m.cmdExchangeMALCode(
			m.settings.EffectiveMALClientID(),
			m.settings.EffectiveMALClientSecret(),
			m.settings.MALRedirectURI,
			code,
			m.malLoginVerifier,
		)
	}
	var cmd tea.Cmd
	m.malCodeIn, cmd = m.malCodeIn.Update(msg)
	return m, cmd
}

func (m *Model) handleMALEditModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "tab", "down":
		m.malEditFocus = (m.malEditFocus + 1) % 3
		m.syncMALEditFocus()
		return m, nil
	case "shift+tab", "up":
		m.malEditFocus = (m.malEditFocus + 2) % 3
		m.syncMALEditFocus()
		return m, nil
	case "left", "h":
		switch m.malEditFocus {
		case 0:
			n := len(mal.EditableStatuses)
			m.malEditStatusIdx = (m.malEditStatusIdx + n - 1) % n
			return m, nil
		case 1:
			v, _ := strconv.Atoi(strings.TrimSpace(m.malEditScoreIn.Value()))
			if v > 0 {
				m.malEditScoreIn.SetValue(strconv.Itoa(v - 1))
			}
			return m, nil
		case 2:
			v, _ := strconv.Atoi(strings.TrimSpace(m.malEditEpsIn.Value()))
			if v > 0 {
				m.malEditEpsIn.SetValue(strconv.Itoa(v - 1))
			}
			return m, nil
		}
	case "right", "l", " ":
		switch m.malEditFocus {
		case 0:
			m.malEditStatusIdx = (m.malEditStatusIdx + 1) % len(mal.EditableStatuses)
			return m, nil
		case 1:
			if key != " " {
				v, _ := strconv.Atoi(strings.TrimSpace(m.malEditScoreIn.Value()))
				if v < 10 {
					m.malEditScoreIn.SetValue(strconv.Itoa(v + 1))
				}
				return m, nil
			}
		case 2:
			if key != " " {
				v, _ := strconv.Atoi(strings.TrimSpace(m.malEditEpsIn.Value()))
				if m.malEditTotalEps == 0 || v < m.malEditTotalEps {
					m.malEditEpsIn.SetValue(strconv.Itoa(v + 1))
				}
				return m, nil
			}
		}
	case "ctrl+d":
		m.modal = ModalNone
		m.setToast("Removendo da lista MAL...", false)
		return m, m.cmdDeleteMAL(m.malEditID, m.malEditTitle)
	case "enter":
		status := mal.EditableStatuses[m.malEditStatusIdx]
		sc, err := strconv.Atoi(strings.TrimSpace(m.malEditScoreIn.Value()))
		if err != nil || sc < 0 || sc > 10 {
			m.setToast("Nota deve ser um número de 0 a 10", true)
			return m, nil
		}
		ep, err := strconv.Atoi(strings.TrimSpace(m.malEditEpsIn.Value()))
		if err != nil || ep < 0 {
			m.setToast("Episódios deve ser um número >= 0", true)
			return m, nil
		}
		m.modal = ModalNone
		m.setToast("Salvando no MyAnimeList...", false)
		return m, m.cmdUpdateMAL(m.malEditID, m.malEditTitle, mal.UpdateInput{
			Status:          status,
			Score:           &sc,
			EpisodesWatched: &ep,
		})
	}

	var cmd tea.Cmd
	switch m.malEditFocus {
	case 1:
		m.malEditScoreIn, cmd = m.malEditScoreIn.Update(msg)
	case 2:
		m.malEditEpsIn, cmd = m.malEditEpsIn.Update(msg)
	}
	return m, cmd
}

// --- Views for TabMAL and MAL Modals ---

func (m *Model) viewMAL(w, h int) string {
	if !m.isNarrow() {
		leftW := (w * 64) / 100
		rightW := w - leftW - 1
		return lipgloss.JoinHorizontal(lipgloss.Top, m.viewMALList(leftW, h), " ", m.viewSidebar(rightW, h))
	}
	return m.viewMALList(w, h)
}

func (m *Model) viewMALList(w, h int) string {
	var topLines []string
	if !m.malConnected {
		topLines = append(topLines, " "+styleCyan.Render("MyAnimeList (desconectado)"))
		var body []string
		body = append(body, "")
		if m.malLoading {
			body = append(body, " "+styleMuted.Render("Verificando sessão MyAnimeList..."))
		} else {
			for _, ln := range strings.Split(wrapHard("Conecte sua conta MAL para sincronizar sua lista com o Anitsu, ver badges e atualizar episódios/notas.", max(16, w-2)), "\n") {
				body = append(body, " "+styleRowNormal.Render(ln))
			}
			body = append(body, "")
			body = append(body, " "+styleGreen.Render("[Enter] Conectar conta MyAnimeList"))
			body = append(body, " "+styleDim.Render(truncW("Client ID grátis: myanimelist.net/apiconfig", w-2)))
		}
		return composePane(w, h, topLines, body, "")
	}

	availTotal := 0
	for _, it := range m.malVis {
		if it.AvailableInAnitsu() {
			availTotal++
		}
	}
	stLabel := mal.StatusLabelPT(m.malStatusFilter)
	head := fmt.Sprintf(" MAL @%s [%s]", nonEmptyStr(m.malUser, "user"), stLabel)
	if m.malAvailOnly {
		head += " ✓"
	}
	if m.malSortMode != malSortDefault && w >= 42 {
		head += " · " + malSortLabel(m.malSortMode)
	}
	if m.malLoading {
		head = " Sincronizando MAL..."
	} else if m.malRelationsResolving && w >= 48 {
		head += " · ligando seq..."
	}
	countStr := fmt.Sprintf(" (%d·%d✓)", len(m.malVis), availTotal)
	topLines = append(topLines, truncW(styleCyan.Render(head)+styleMuted.Render(countStr), w))

	if m.filterActive && m.tab == TabMAL {
		m.filterInput.Width = max(12, w-10)
		topLines = append(topLines, " "+styleAccent.Render("Filtro: ")+m.filterInput.View())
	} else if q := strings.TrimSpace(m.malFilter); q != "" {
		topLines = append(topLines, " "+styleAmber.Render(truncW("Filtro: "+q+" (Esc limpa)", w-2)))
	} else {
		topLines = append(topLines, m.renderMALStatusPills(w))
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.malVis) == 0 || m.malCur >= len(m.malVis) {
			return "", "", ""
		}
		it := m.malVis[m.malCur]
		tag := formatMALItemMeta(it)
		fp := it.AnitsuFolder()
		if fp == "" {
			fp = fmt.Sprintf("MAL #%d · não achado (O: buscar)", it.Item.Node.ID)
		} else if it.IsFranchiseMatch() {
			fp = fp + " (franquia)"
		}
		return it.Item.Node.Title, tag, fp
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.malCur < m.malOff {
		m.malOff = m.malCur
	}
	if m.malCur >= m.malOff+visibleRows {
		m.malOff = m.malCur - visibleRows + 1
	}
	if arrows := scrollBadge(m.malOff, visibleRows, len(m.malVis)); arrows != "" {
		topLines[0] = truncW(topLines[0]+" "+styleMuted.Render(arrows), w)
	}

	var listLines []string
	if len(m.malVis) == 0 {
		if m.malLoading {
			listLines = append(listLines, " "+styleMuted.Render("Carregando lista do MyAnimeList..."))
		} else {
			listLines = append(listLines, " "+styleMuted.Render("(nenhum anime neste filtro)"))
		}
	} else {
		end := min(len(m.malVis), m.malOff+visibleRows)
		for i := m.malOff; i < end; i++ {
			it := m.malVis[i]
			focused := i == m.malCur
			checked := it.AvailableInAnitsu() && m.selected[it.AnitsuFolder()]
			icon := "·"
			if it.AvailableInAnitsu() {
				icon = "✓"
			}
			meta := formatMALItemMeta(it)
			listLines = append(listLines, renderListItem(w, m.isNarrow(), focused, checked, icon, it.Item.Node.Title, meta)...)
		}
	}

	return composePane(w, h, topLines, listLines, previewBlock)
}

func malPillShortName(status string, w int) string {
	switch status {
	case mal.StatusWatching:
		if w >= 68 {
			return "a:Assist"
		}
		return "A"
	case mal.StatusPlanToWatch:
		if w >= 68 {
			return "p:Planejo"
		}
		return "P"
	case mal.StatusCompleted:
		if w >= 68 {
			return "C:Compl"
		}
		return "C"
	case mal.StatusOnHold:
		if w >= 68 {
			return "h:Pausa"
		}
		return "H"
	case mal.StatusDropped:
		if w >= 68 {
			return "x:Drop"
		}
		return "D"
	default:
		if w >= 68 {
			return "t:Todos"
		}
		return "T"
	}
}

func (m *Model) computeMALStatusPills(w int) []malStatusPillSlot {
	counts := m.malStatusCounts()
	all := make([]malStatusPillSlot, len(mal.AllStatuses))
	activeIdx := 0
	for i, st := range mal.AllStatuses {
		if st == m.malStatusFilter {
			activeIdx = i
		}
		short := malPillShortName(st, w)
		lbl := fmt.Sprintf("%s:%d", short, counts[st])
		if w >= 72 {
			lbl = fmt.Sprintf("%s(%d)", short, counts[st])
		}
		all[i] = malStatusPillSlot{status: st, label: lbl}
	}

	availW := max(10, w-1)
	totalW := func(from, to int) int {
		sum := 0
		for i := from; i <= to; i++ {
			sum += ansi.StringWidth(all[i].label)
			if i > from {
				sum++
			}
		}
		return sum
	}

	left, right := 0, len(all)-1
	if totalW(left, right) > availW {
		// Expand greedily from activeIdx so the active specific list always stays visible on narrow screens.
		left, right = activeIdx, activeIdx
		for {
			canRight := right+1 < len(all) && totalW(left, right+1) <= availW
			canLeft := left > 0 && totalW(left-1, right) <= availW
			if canRight {
				right++
				if left > 0 && totalW(left-1, right) <= availW {
					left--
				}
			} else if canLeft {
				left--
			} else {
				break
			}
		}
	}

	vis := append([]malStatusPillSlot(nil), all[left:right+1]...)
	x := 1
	for i := range vis {
		cw := ansi.StringWidth(vis[i].label)
		vis[i].start = x
		vis[i].end = x + cw
		x += cw + 1
	}
	return vis
}

func (m *Model) renderMALStatusPills(w int) string {
	slots := m.computeMALStatusPills(w)
	var b strings.Builder
	b.WriteByte(' ')
	for i, sl := range slots {
		if i > 0 {
			b.WriteByte(' ')
		}
		if sl.status == m.malStatusFilter {
			b.WriteString(styleTabActive.Render(sl.label))
		} else {
			b.WriteString(styleDim.Render(sl.label))
		}
	}
	return truncW(b.String(), w)
}

func formatMALItemMeta(it mal.MatchedAnime) string {
	ls := it.Item.ListStatus
	tag := mal.StatusShortTag(ls.Status)
	epStr := fmt.Sprintf("%d/?", ls.NumEpisodesWatched)
	if it.Item.Node.NumEpisodes > 0 {
		epStr = fmt.Sprintf("%d/%d", ls.NumEpisodesWatched, it.Item.Node.NumEpisodes)
	}
	parts := []string{tag, epStr}
	if ls.Score > 0 {
		parts = append(parts, fmt.Sprintf("★%d", ls.Score))
	}
	if it.AvailableInAnitsu() {
		if it.IsFranchiseMatch() {
			parts = append(parts, "Anitsu~")
		} else {
			parts = append(parts, "Anitsu")
		}
	}
	return strings.Join(parts, " · ")
}

func (m *Model) viewMALLoginModal(w, h, boxW, innerW int) string {
	if m.malLoginStep == 0 {
		m.malClientIDIn.Width = max(12, innerW-2)
		m.malSecretIn.Width = max(12, innerW-2)
		m.malRedirectIn.Width = max(12, innerW-2)

		lbl := func(idx int, text string) string {
			if m.malLoginFocus == idx {
				return styleAccent.Render("› " + text)
			}
			return styleMuted.Render("  " + text)
		}
		lines := []string{
			styleDim.Render(truncW("Crie grátis em myanimelist.net/apiconfig (other)", innerW)),
			lbl(0, "MAL Client ID:"),
			m.malClientIDIn.View(),
			lbl(1, "Client Secret (opcional):"),
			m.malSecretIn.View(),
			lbl(2, "Redirect URI:"),
			m.malRedirectIn.View(),
		}
		if m.malLoginNote != "" {
			lines = append(lines, styleAmber.Render(truncW(m.malLoginNote, innerW)))
		}
		focusLine := 1 + m.malLoginFocus*2
		return m.renderScrollableModal(w, h, boxW, "Conectar MyAnimeList", lines, "[Enter] Autorizar · [Tab] Campo · [Esc]", focusLine)
	}

	// Step 1: OAuth URL + manual paste fallback
	m.malCodeIn.Width = max(12, innerW-2)
	var lines []string
	if h >= 18 {
		lines = append(lines, styleCyan.Render("Abra no navegador:"))
		for _, ln := range strings.Split(wrapHard(m.malLoginURL, innerW), "\n") {
			lines = append(lines, ln)
		}
	}
	if m.malLoginNote != "" {
		for _, ln := range strings.Split(wrapHard(m.malLoginNote, innerW), "\n") {
			lines = append(lines, styleMuted.Render(ln))
		}
	}
	lines = append(lines, styleAccent.Render("› Colar URL de retorno ou code:"))
	lines = append(lines, m.malCodeIn.View())
	return m.renderScrollableModal(w, h, boxW, "Autorizar MAL", lines, "[Enter] Confirmar · [Esc] Cancelar", len(lines)-1)
}

func (m *Model) viewMALEditModal(w, h, boxW, innerW int) string {
	m.malEditScoreIn.Width = max(8, innerW-4)
	m.malEditEpsIn.Width = max(8, innerW-4)

	lbl := func(idx int, text string) string {
		if m.malEditFocus == idx {
			return styleAccent.Render("› " + text)
		}
		return styleMuted.Render("  " + text)
	}
	stCode := mal.EditableStatuses[m.malEditStatusIdx]
	epLabel := "Episódios assistidos (←/→):"
	if m.malEditTotalEps > 0 {
		epLabel = fmt.Sprintf("Episódios (0–%d, ←/→):", m.malEditTotalEps)
	}
	lines := []string{
		styleRowNormal.Render(truncW(m.malEditTitle, innerW)),
		lbl(0, fmt.Sprintf("Status: ◂ %s ▸", mal.StatusLabelPT(stCode))),
		lbl(1, "Nota (0–10, ←/→):"),
		m.malEditScoreIn.View(),
		lbl(2, epLabel),
		m.malEditEpsIn.View(),
	}
	focusLine := 1
	switch m.malEditFocus {
	case 1:
		focusLine = 3
	case 2:
		focusLine = 5
	}
	return m.renderScrollableModal(w, h, boxW, fmt.Sprintf("MAL #%d", m.malEditID), lines, "[Enter] Salvar · [Ctrl+D] Remover · [Esc]", focusLine)
}

func newMALInputs() (cid, sec, redir, code, score, eps textinput.Model) {
	cid = textinput.New()
	cid.Placeholder = "Cole o Client ID do MAL"
	cid.CharLimit = 128

	sec = textinput.New()
	sec.Placeholder = "(opcional — deixe vazio p/ App Type 'other')"
	sec.EchoMode = textinput.EchoPassword
	sec.EchoCharacter = '•'
	sec.CharLimit = 128

	redir = textinput.New()
	redir.Placeholder = config.DefaultMALRedirect
	redir.CharLimit = 256

	code = textinput.New()
	code.Placeholder = "http://localhost:3001/mal/callback?code=... ou código"
	code.CharLimit = 1024

	score = textinput.New()
	score.Placeholder = "0..10"
	score.CharLimit = 2

	eps = textinput.New()
	eps.Placeholder = "0"
	eps.CharLimit = 5
	return
}
