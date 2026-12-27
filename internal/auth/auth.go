package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/host"
	"anicli-tui/internal/i18n"
)

const (
	AuthBase        = "https://auth.twicestans.moe"
	AnonKey         = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJyb2xlIjoiYW5vbiIsImlzcyI6InN1cGFiYXNlIiwiaWF0IjoxNzkxNzMwNDI5LCJleHAiOjE5NDk0MTA0Mjl9.vVKdnGvA4q4lZyZlLzQeO7qjc3J8kUlfnEke495fgjU"
	RedirectURL     = "http://localhost:3000/auth/callback"
	CallbackAddr    = "127.0.0.1:3000"
	CookieChunkSize = 3000
	LoginTimeout    = 3 * time.Minute
)

var (
	ErrPortBusy = i18n.Error("port 3000 is taken (close AniGUI, or paste the return URL by hand)")
	ErrTimeout  = i18n.Error("login timed out")
	ErrDenied   = i18n.Error("login refused")
	ErrNoSess   = i18n.Error("no saved session")
)

type DeniedError struct {
	Reason string
}

func (e *DeniedError) Error() string {
	return i18n.F("authentication refused: %s", e.Reason)
}

func (e *DeniedError) Is(target error) bool {
	return target == ErrDenied
}

// Session represents the Supabase OAuth session JSON object verbatim.
type Session map[string]any

func PKCEPair() (verifier, challenge string, err error) {
	raw := make([]byte, 48)
	if _, err = rand.Read(raw); err != nil {
		return "", "", i18n.Errorf("create PKCE: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(raw)
	challenge = ChallengeFor(verifier)
	return verifier, challenge, nil
}

func ChallengeFor(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func AuthorizeURL(challenge string) string {
	u, _ := url.Parse(AuthBase + "/auth/v1/authorize")
	q := u.Query()
	q.Set("provider", "discord")
	q.Set("redirect_to", RedirectURL)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "s256")
	u.RawQuery = q.Encode()
	return u.String()
}

// ExtractCodeFromInput parses either a full callback URL
// (http://localhost:3000/auth/callback?code=...) or a raw authorization code.
func ExtractCodeFromInput(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", i18n.Error("nothing was entered")
	}
	if strings.Contains(s, "://") || strings.Contains(s, "code=") || strings.Contains(s, "error=") {
		parseTarget := s
		if !strings.Contains(parseTarget, "://") {
			if strings.HasPrefix(parseTarget, "/") {
				parseTarget = "http://localhost:3000" + parseTarget
			} else if strings.HasPrefix(parseTarget, "?") {
				parseTarget = "http://localhost:3000/auth/callback" + parseTarget
			} else {
				parseTarget = "http://localhost:3000/auth/callback?" + parseTarget
			}
		}
		u, err := url.Parse(parseTarget)
		if err != nil {
			return "", i18n.Errorf("invalid callback URL: %w", err)
		}
		q := u.Query()
		if desc := q.Get("error_description"); desc != "" {
			return "", &DeniedError{Reason: desc}
		}
		if e := q.Get("error"); e != "" {
			return "", &DeniedError{Reason: e}
		}
		if code := strings.TrimSpace(q.Get("code")); code != "" {
			return code, nil
		}
		return "", i18n.Error("no `code` parameter in that URL")
	}
	return s, nil
}

type CallbackServer struct {
	listener net.Listener
	server   *http.Server
	codeCh   chan string
	errCh    chan error
}

// StartCallbackServer starts the localhost:3000 OAuth listener. If the port is
// busy, it returns ErrPortBusy so callers can still offer manual paste fallback.
func StartCallbackServer() (*CallbackServer, error) {
	ln, err := net.Listen("tcp", CallbackAddr)
	if err != nil {
		return nil, ErrPortBusy
	}
	cs := &CallbackServer{
		listener: ln,
		codeCh:   make(chan string, 1),
		errCh:    make(chan error, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if reason := q.Get("error_description"); reason != "" {
			writeCallbackHTML(w, http.StatusOK, i18n.T("Login cancelled. Go back to the terminal."))
			select {
			case cs.errCh <- &DeniedError{Reason: reason}:
			default:
			}
			return
		}
		if reason := q.Get("error"); reason != "" {
			writeCallbackHTML(w, http.StatusOK, i18n.T("Login cancelled. Go back to the terminal."))
			select {
			case cs.errCh <- &DeniedError{Reason: reason}:
			default:
			}
			return
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			writeCallbackHTML(w, http.StatusBadRequest, i18n.T("Callback without an authorization code."))
			return
		}
		writeCallbackHTML(w, http.StatusOK, i18n.T("Login done! You can close this tab and go back to aniCLI."))
		select {
		case cs.codeCh <- code:
		default:
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeCallbackHTML(w, http.StatusNotFound, i18n.T("Route not found."))
	})
	cs.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = cs.server.Serve(ln)
	}()
	return cs, nil
}

func (c *CallbackServer) CodeChan() <-chan string { return c.codeCh }
func (c *CallbackServer) ErrChan() <-chan error   { return c.errCh }

func (c *CallbackServer) Close() {
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.server.Shutdown(ctx)
	_ = c.listener.Close()
}

func writeCallbackHTML(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>aniCLI</title>`+
		`<body style="background:#0a0a0c;color:#dbdcdd;font:16px sans-serif;`+
		`display:grid;place-items:center;height:100vh;margin:0">%s</body>`, msg)
}

// OpenBrowser attempts to open the authorization URL on Linux, WSL, Termux,
// macOS, or Windows. Failure is non-fatal since the URL is always displayed.
func OpenBrowser(targetURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		switch {
		case commandExists("termux-open-url"):
			cmd = exec.Command("termux-open-url", targetURL)
		case host.WSL() && commandExists("wslview"):
			cmd = exec.Command("wslview", targetURL)
		case host.WSL() && commandExists("powershell.exe"):
			cmd = exec.Command("powershell.exe", "-NoProfile", "-Command", "Start-Process", targetURL)
		case commandExists("xdg-open"):
			cmd = exec.Command("xdg-open", targetURL)
		default:
			return i18n.Error("no browser command found (open the link by hand)")
		}
	}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Start()
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func ExchangeCode(ctx context.Context, code, verifier string) (Session, error) {
	return ExchangeCodeWithBase(ctx, AuthBase, code, verifier)
}

func ExchangeCodeWithBase(ctx context.Context, authBase, code, verifier string) (Session, error) {
	payload := map[string]string{
		"auth_code":     code,
		"code_verifier": verifier,
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(authBase, "/")+"/auth/v1/token?grant_type=pkce", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("apikey", AnonKey)
	req.Header.Set("Authorization", "Bearer "+AnonKey)
	req.Header.Set("Content-Type", "application/json")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, i18n.Errorf("network failure during login: %w", err)
	}
	defer resp.Body.Close()

	var sess Session
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		return nil, i18n.Errorf("invalid answer from the authentication server: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strField(sess, "error_description")
		if msg == "" {
			msg = strField(sess, "msg")
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, &DeniedError{Reason: msg}
	}
	return NormalizeSession(sess, time.Now().Unix())
}

func Refresh(ctx context.Context, old Session) (Session, error) {
	return RefreshWithBase(ctx, AuthBase, old)
}

// RefreshWithBase is Refresh at another server. Once it asked, it waits for the
// answer even if ctx is cancelled: refresh_token works once, so what comes
// instead of it would be lost, and the login with it.
func RefreshWithBase(ctx context.Context, authBase string, old Session) (Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx) // hc has a limit
	refreshToken := strField(old, "refresh_token")
	if refreshToken == "" {
		return nil, i18n.Error("session without refresh_token")
	}
	payload := map[string]string{"refresh_token": refreshToken}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(authBase, "/")+"/auth/v1/token?grant_type=refresh_token", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("apikey", AnonKey)
	req.Header.Set("Authorization", "Bearer "+AnonKey)
	req.Header.Set("Content-Type", "application/json")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, i18n.Errorf("network failure while renewing the session: %w", err)
	}
	defer resp.Body.Close()

	var updated Session
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		return nil, i18n.Errorf("invalid answer while renewing the session: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strField(updated, "error_description")
		if msg == "" {
			msg = strField(updated, "msg")
		}
		if msg == "" {
			msg = i18n.T("refresh refused")
		}
		return nil, &DeniedError{Reason: msg}
	}
	merged := MergeRefresh(old, updated)
	return NormalizeSession(merged, time.Now().Unix())
}

func NormalizeSession(s Session, nowUnix int64) (Session, error) {
	if s == nil {
		return nil, i18n.Error("empty session")
	}
	if strField(s, "access_token") == "" {
		return nil, i18n.Error("session without access_token")
	}
	if strField(s, "refresh_token") == "" {
		return nil, i18n.Error("session without refresh_token")
	}
	if _, ok := int64Field(s, "expires_at"); !ok {
		ttl, ok := int64Field(s, "expires_in")
		if !ok || ttl <= 0 {
			ttl = 3600
		}
		s["expires_at"] = nowUnix + ttl
	}
	return s, nil
}

func MergeRefresh(old, updated Session) Session {
	if updated == nil {
		updated = Session{}
	}
	for _, key := range []string{"user", "provider_token", "provider_refresh_token", "token_type"} {
		if v, exists := updated[key]; !exists || v == nil {
			if ov, ok := old[key]; ok {
				updated[key] = ov
			}
		}
	}
	return updated
}

func NeedsRefresh(s Session, nowUnix int64) bool {
	exp, ok := int64Field(s, "expires_at")
	if !ok {
		return true
	}
	return exp <= nowUnix+120
}

// CookieFromSession encodes the Supabase session JSON into the chunked
// `sb-auth-auth-token.N` cookie header expected by nuvem.twicestans.moe.
func CookieFromSession(s Session) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", i18n.Errorf("serialize session for the cookie: %w", err)
	}
	encoded := "base64-" + base64.RawURLEncoding.EncodeToString(raw)
	parts := make([]string, 0, (len(encoded)+CookieChunkSize-1)/CookieChunkSize)
	for i, off := 0, 0; off < len(encoded); i, off = i+1, off+CookieChunkSize {
		end := off + CookieChunkSize
		if end > len(encoded) {
			end = len(encoded)
		}
		parts = append(parts, fmt.Sprintf("sb-auth-auth-token.%d=%s", i, encoded[off:end]))
	}
	return strings.Join(parts, "; "), nil
}

func SessionFromCookie(cookie string) (Session, error) {
	type piece struct {
		idx int
		val string
	}
	var pieces []piece
	for _, part := range strings.Split(cookie, ";") {
		part = strings.TrimSpace(part)
		name, val, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		if !strings.HasPrefix(name, "sb-auth-auth-token.") {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimPrefix(name, "sb-auth-auth-token."))
		if err != nil {
			return nil, i18n.Errorf("invalid cookie index: %w", err)
		}
		pieces = append(pieces, piece{idx: idx, val: val})
	}
	if len(pieces) == 0 {
		return nil, i18n.Error("no sb-auth-auth-token fragment found")
	}
	sort.Slice(pieces, func(i, j int) bool { return pieces[i].idx < pieces[j].idx })
	var joined strings.Builder
	for _, p := range pieces {
		joined.WriteString(p.val)
	}
	rawStr := joined.String()
	if !strings.HasPrefix(rawStr, "base64-") {
		return nil, i18n.Error("cookie without the base64- prefix")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(rawStr, "base64-"))
	if err != nil {
		return nil, i18n.Errorf("decode the cookie's base64url: %w", err)
	}
	var sess Session
	if err := json.Unmarshal(decoded, &sess); err != nil {
		return nil, i18n.Errorf("decode the session's JSON: %w", err)
	}
	return sess, nil
}

func DisplayUser(s Session) string {
	u, ok := s["user"].(map[string]any)
	if !ok || u == nil {
		return i18n.T("signed-in user")
	}
	if meta, ok := u["user_metadata"].(map[string]any); ok && meta != nil {
		for _, k := range []string{"full_name", "global_name", "custom_claims", "name", "preferred_username"} {
			if v, ok := meta[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	if email, ok := u["email"].(string); ok && strings.TrimSpace(email) != "" {
		return strings.TrimSpace(email)
	}
	if id, ok := u["id"].(string); ok && strings.TrimSpace(id) != "" {
		return id
	}
	return i18n.T("signed-in user")
}

func ExpiresAt(s Session) (time.Time, bool) {
	exp, ok := int64Field(s, "expires_at")
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(exp, 0), true
}

func SaveSession(s Session) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return i18n.Errorf("serialize session: %w", err)
	}
	return config.WriteFileSecure(config.SessionPath(), data)
}

func LoadSession() (Session, error) {
	raw, err := os.ReadFile(config.SessionPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoSess
		}
		return nil, i18n.Errorf("read session: %w", err)
	}
	var s Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, i18n.Errorf("corrupted session: %w", err)
	}
	return s, nil
}

func ClearSession() error {
	err := os.Remove(config.SessionPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func strField(s Session, key string) string {
	v, ok := s[key]
	if !ok || v == nil {
		return ""
	}
	str, _ := v.(string)
	return str
}

func int64Field(s Session, key string) (int64, bool) {
	v, ok := s[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		val, err := n.Int64()
		return val, err == nil
	default:
		return 0, false
	}
}
