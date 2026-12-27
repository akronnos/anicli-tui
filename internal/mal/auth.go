package mal

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

const (
	DefaultOAuthBase = "https://myanimelist.net/v1/oauth2"
	DefaultAPIBase   = "https://api.myanimelist.net/v2"
	LoginTimeout     = 3 * time.Minute
)

var (
	ErrNoSession = i18n.Error("no MyAnimeList account is connected (run `anicli mal login`)")
	ErrNoClient  = i18n.Error("no MAL Client ID is set (create one for free at https://myanimelist.net/apiconfig)")
	ErrTimeout   = i18n.Error("MAL login timed out")
	ErrDenied    = i18n.Error("authorization refused by MyAnimeList")
)

type Token struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	ExpiresAt    int64  `json:"expires_at"`
	Username     string `json:"username,omitempty"`
	UserID       int64  `json:"user_id,omitempty"`
}

func (t Token) NeedsRefresh(nowUnix int64) bool {
	if t.AccessToken == "" {
		return true
	}
	if t.ExpiresAt <= 0 {
		return false
	}
	return t.ExpiresAt <= nowUnix+300
}

// GeneratePKCE generates a high-entropy 64-character URL-safe verifier and
// CSRF state token. MAL API v2 uses code_challenge_method=plain (challenge == verifier).
func GeneratePKCE() (verifier, state string, err error) {
	vRaw := make([]byte, 48)
	if _, err = rand.Read(vRaw); err != nil {
		return "", "", i18n.Errorf("create MAL PKCE: %w", err)
	}
	sRaw := make([]byte, 18)
	if _, err = rand.Read(sRaw); err != nil {
		return "", "", i18n.Errorf("create MAL state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(vRaw), base64.RawURLEncoding.EncodeToString(sRaw), nil
}

func AuthorizeURL(oauthBase, clientID, redirectURI, verifier, state string) string {
	if oauthBase == "" {
		oauthBase = DefaultOAuthBase
	}
	u, _ := url.Parse(strings.TrimRight(oauthBase, "/") + "/authorize")
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", strings.TrimSpace(clientID))
	q.Set("code_challenge", verifier)
	q.Set("code_challenge_method", "plain")
	if strings.TrimSpace(redirectURI) != "" {
		q.Set("redirect_uri", strings.TrimSpace(redirectURI))
	}
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ExtractCodeFromInput accepts either a full pasted redirect URL
// (http://localhost:3001/mal/callback?code=...&state=...) or a raw code string.
func ExtractCodeFromInput(raw string) (code, state string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", i18n.Error("nothing was entered")
	}
	if strings.Contains(s, "://") || strings.Contains(s, "code=") || strings.Contains(s, "error=") {
		target := s
		if !strings.Contains(target, "://") {
			if strings.HasPrefix(target, "/") {
				target = "http://localhost:3001" + target
			} else if strings.HasPrefix(target, "?") {
				target = "http://localhost:3001/mal/callback" + target
			} else {
				target = "http://localhost:3001/mal/callback?" + target
			}
		}
		u, perr := url.Parse(target)
		if perr != nil {
			return "", "", i18n.Errorf("invalid MAL return URL: %w", perr)
		}
		q := u.Query()
		if e := q.Get("error"); e != "" {
			msg := q.Get("message")
			if msg == "" {
				msg = q.Get("hint")
			}
			if msg == "" {
				msg = e
			}
			return "", "", fmt.Errorf("%w: %s", ErrDenied, msg)
		}
		c := strings.TrimSpace(q.Get("code"))
		if c == "" {
			return "", "", i18n.Error("no `code` parameter in that URL")
		}
		return c, strings.TrimSpace(q.Get("state")), nil
	}
	return s, "", nil
}

type CallbackServer struct {
	listener net.Listener
	server   *http.Server
	codeCh   chan string
	errCh    chan error
}

// StartCallbackServer binds the local port and path defined by redirectURI
// (default http://localhost:3001/mal/callback). If binding fails, callers can
// still accept manual URL/code paste.
func StartCallbackServer(redirectURI, expectedState string) (*CallbackServer, error) {
	if strings.TrimSpace(redirectURI) == "" {
		redirectURI = config.DefaultMALRedirect
	}
	u, err := url.Parse(redirectURI)
	if err != nil {
		return nil, i18n.Errorf("invalid redirect_uri: %w", err)
	}
	port := u.Port()
	if port == "" {
		port = "3001"
	}
	cbPath := u.Path
	if cbPath == "" {
		cbPath = "/mal/callback"
	}

	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return nil, i18n.Errorf("port %s is taken (paste the return URL by hand)", port)
	}
	cs := &CallbackServer{
		listener: ln,
		codeCh:   make(chan string, 1),
		errCh:    make(chan error, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cbPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			writeMALCallbackHTML(w, http.StatusOK, i18n.T("MyAnimeList authorization cancelled. Go back to aniCLI."))
			select {
			case cs.errCh <- fmt.Errorf("%w: %s", ErrDenied, e):
			default:
			}
			return
		}
		if expectedState != "" && q.Get("state") != "" && q.Get("state") != expectedState {
			writeMALCallbackHTML(w, http.StatusBadRequest, i18n.T("Invalid OAuth state."))
			return
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			writeMALCallbackHTML(w, http.StatusBadRequest, i18n.T("MAL callback without an authorization code."))
			return
		}
		writeMALCallbackHTML(w, http.StatusOK, i18n.T("MyAnimeList connected! You can close this tab and go back to aniCLI."))
		select {
		case cs.codeCh <- code:
		default:
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeMALCallbackHTML(w, http.StatusNotFound, i18n.T("MAL callback route not found."))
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

func writeMALCallbackHTML(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>aniCLI — MyAnimeList</title>`+
		`<body style="background:#0b0d14;color:#e2e8f0;font:16px sans-serif;`+
		`display:grid;place-items:center;height:100vh;margin:0">%s</body>`, msg)
}

func ExchangeCode(ctx context.Context, oauthBase, clientID, clientSecret, redirectURI, code, verifier string) (Token, error) {
	if oauthBase == "" {
		oauthBase = DefaultOAuthBase
	}
	form := url.Values{}
	form.Set("client_id", strings.TrimSpace(clientID))
	if strings.TrimSpace(clientSecret) != "" {
		form.Set("client_secret", strings.TrimSpace(clientSecret))
	}
	form.Set("grant_type", "authorization_code")
	form.Set("code", strings.TrimSpace(code))
	form.Set("code_verifier", verifier)
	if strings.TrimSpace(redirectURI) != "" {
		form.Set("redirect_uri", strings.TrimSpace(redirectURI))
	}
	return postTokenForm(ctx, strings.TrimRight(oauthBase, "/")+"/token", form)
}

func RefreshToken(ctx context.Context, oauthBase, clientID, clientSecret string, old Token) (Token, error) {
	if oauthBase == "" {
		oauthBase = DefaultOAuthBase
	}
	if strings.TrimSpace(old.RefreshToken) == "" {
		return Token{}, i18n.Error("MAL session without refresh_token")
	}
	form := url.Values{}
	form.Set("client_id", strings.TrimSpace(clientID))
	if strings.TrimSpace(clientSecret) != "" {
		form.Set("client_secret", strings.TrimSpace(clientSecret))
	}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", old.RefreshToken)

	tok, err := postTokenForm(ctx, strings.TrimRight(oauthBase, "/")+"/token", form)
	if err != nil {
		return Token{}, err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = old.RefreshToken
	}
	if tok.Username == "" {
		tok.Username = old.Username
	}
	if tok.UserID == 0 {
		tok.UserID = old.UserID
	}
	return tok, nil
}

func postTokenForm(ctx context.Context, endpoint string, form url.Values) (Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "AniCLI/1.0")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return Token{}, i18n.Errorf("network failure in MAL OAuth: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Hint    string `json:"hint"`
		}
		_ = json.Unmarshal(raw, &errBody)
		detail := errBody.Message
		if detail == "" {
			detail = errBody.Hint
		}
		if detail == "" {
			detail = errBody.Error
		}
		if detail == "" {
			detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return Token{}, i18n.Errorf("MAL OAuth refused: %s", detail)
	}

	var tok Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return Token{}, i18n.Errorf("decode MAL token: %w", err)
	}
	if tok.AccessToken == "" {
		return Token{}, i18n.Error("MAL OAuth answer without access_token")
	}
	if tok.ExpiresIn <= 0 {
		tok.ExpiresIn = 3600
	}
	tok.ExpiresAt = time.Now().Unix() + tok.ExpiresIn
	return tok, nil
}

func SaveToken(tok Token) error {
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return i18n.Errorf("serialize MAL session: %w", err)
	}
	data = append(data, '\n')
	return config.WriteFileSecure(config.MALSessionPath(), data)
}

func LoadToken() (Token, error) {
	raw, err := os.ReadFile(config.MALSessionPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Token{}, ErrNoSession
		}
		return Token{}, i18n.Errorf("read MAL session: %w", err)
	}
	var tok Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return Token{}, i18n.Errorf("corrupted MAL session: %w", err)
	}
	if tok.AccessToken == "" {
		return Token{}, ErrNoSession
	}
	return tok, nil
}

func ClearToken() error {
	err := os.Remove(config.MALSessionPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
