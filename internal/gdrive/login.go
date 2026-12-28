package gdrive

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
)

// returnTo is where the browser goes once the access was given: rclone waits
// there, always at the same port.
const returnTo = "http://127.0.0.1:53682/"

// Login is a sign-in to Google that waits for somebody to allow it in a
// browser.
//
// It is `rclone authorize`, which keeps nothing: `rclone config create` would
// sign in too, but it writes the remote first, and leaves one that doesn't work
// when nobody allows it.
type Login struct {
	URL string // where that is done, on this device or another

	state  string
	page   http.Client
	cancel context.CancelFunc
	ended  chan struct{}
	token  string
	err    error
}

var (
	reWaits = regexp.MustCompile(`http://127\.0\.0\.1:53682/auth\?state=([\w-]+)`)
	reToken = regexp.MustCompile(`\{.*"access_token".*\}`)
)

// SignIn starts a sign-in with c. It ends with Close, or with ctx.
func (r Rclone) SignIn(ctx context.Context, c Client) (*Login, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd, err := r.command(ctx, "authorize", "drive", "--auth-no-open-browser")
	if err != nil {
		cancel()
		return nil, err
	}
	// Others on this device can read the arguments of a program, and this one
	// runs for some minutes.
	cmd.Env = append(os.Environ(), "RCLONE_DRIVE_SCOPE=drive")
	if c != (Client{}) {
		cmd.Env = append(cmd.Env, "RCLONE_DRIVE_CLIENT_ID="+c.ID, "RCLONE_DRIVE_CLIENT_SECRET="+c.Secret)
	}
	said, printed := &listener{waits: make(chan struct{})}, &strings.Builder{}
	cmd.Stderr, cmd.Stdout = said, printed
	l := &Login{cancel: cancel, ended: make(chan struct{})}
	l.page = http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if err := childproc.Start(cmd); err != nil {
		cancel()
		return nil, fmt.Errorf("rclone: %w", err)
	}
	go func() {
		defer close(l.ended)
		defer cancel()
		err := cmd.Wait()
		switch l.token = reToken.FindString(printed.String()); {
		case ctx.Err() != nil:
			l.err = ctx.Err()
		case err != nil:
			l.err = whyNot(reason(said.String()), err)
		case l.token == "":
			l.err = i18n.Error("rclone gave no access: is it an old version?")
		}
	}()
	select {
	case <-said.waits:
	case <-l.ended:
		return nil, l.err
	}
	local := reWaits.FindStringSubmatch(said.String())
	l.URL, l.state = local[0], local[1]
	if at, err := l.google(ctx, local[0]); err == nil {
		l.URL = at
	}
	return l, nil
}

// google is where rclone's page sends the browser. That one works on any
// device, and rclone's only on this.
func (l *Login) google(ctx context.Context, local string) (string, error) {
	resp, err := l.get(ctx, local)
	if err != nil {
		return "", err
	}
	u, err := resp.Location()
	if err != nil {
		return "", err
	}
	// Google would take the account that the browser is signed in to, which is
	// often that of the first remote, and for one that allowed it before it
	// gives an access that ends after an hour.
	q := u.Query()
	q.Set("prompt", "select_account consent")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (l *Login) get(ctx context.Context, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := l.page.Do(req)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp, resp.Body.Close()
}

// Paste takes the address where the browser of another device ended. It
// doesn't open there, as rclone waits on this one, but it says all that rclone
// wants to know.
func (l *Login) Paste(ctx context.Context, address string) error {
	address = strings.Join(strings.Fields(address), "") // of a terminal that broke it
	_, query, ok := strings.Cut(address, "?")
	if !ok {
		query = address
	}
	q, err := url.ParseQuery(query)
	switch {
	case err != nil || q.Get("code") == "" && q.Get("error") == "":
		return i18n.Errorf("that isn't the address where the browser ended, which begins with %s", returnTo)
	case q.Get("state") != l.state: // rclone would give up
		return i18n.Error("that address is of another sign-in: open the link of this one")
	}
	_, err = l.get(ctx, returnTo+"?"+q.Encode())
	return err
}

// Token waits until the access was given, or refused.
func (l *Login) Token() (string, error) {
	<-l.ended
	return l.token, l.err
}

// Close ends a sign-in that nobody waits for any more.
func (l *Login) Close() {
	l.cancel()
	<-l.ended
}

// whyNot tells in fewer words why rclone, which said that, got no access.
func whyNot(said string, err error) error {
	switch {
	case strings.Contains(said, "address already in use"), strings.Contains(said, "failed to start auth webserver"):
		return i18n.Error("another sign-in of rclone is open on this device: end it first (it uses port 53682)")
	case strings.Contains(said, "access_denied"):
		return i18n.Error("the access was refused at Google")
	case strings.Contains(said, "invalid_client"), strings.Contains(said, "unauthorized_client"):
		return i18n.Error("Google doesn't know that client ID with that secret: download its client_secret.json again")
	case said == "":
		return fmt.Errorf("rclone: %w", err)
	}
	return fmt.Errorf("rclone: %s", said)
}

// listener keeps what rclone says, and tells once it waits for the browser.
type listener struct {
	mu    sync.Mutex
	said  strings.Builder
	waits chan struct{}
	told  bool
}

func (l *listener) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.said.Write(p)
	if text := l.said.String(); !l.told {
		// The whole line, or the state may lack its end.
		if at := reWaits.FindStringIndex(text); at != nil && strings.Contains(text[at[1]:], "\n") {
			l.told = true
			close(l.waits)
		}
	}
	return len(p), nil
}

func (l *listener) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.said.String()
}
