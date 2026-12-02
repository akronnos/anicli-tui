package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPKCEKnownVector(t *testing.T) {
	if got := ChallengeFor("test"); got != "n4bQgYhMfWWaL-qgxVrQFaO_TxsrC4Is0V1sFbDwCgg" {
		t.Fatalf("ChallengeFor(test) = %q", got)
	}
	v, c, err := PKCEPair()
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 64 || c != ChallengeFor(v) {
		t.Fatalf("invalid PKCE pair: len=%d", len(v))
	}
}

func TestAuthorizeURLAndCodeExtraction(t *testing.T) {
	u := AuthorizeURL("abc")
	if !strings.Contains(u, "provider=discord") || !strings.Contains(u, "code_challenge_method=s256") {
		t.Fatalf("unexpected authorize URL: %s", u)
	}
	code, err := ExtractCodeFromInput("http://localhost:3000/auth/callback?code=my-code-123")
	if err != nil || code != "my-code-123" {
		t.Fatalf("ExtractCodeFromInput URL = (%q, %v)", code, err)
	}
	code, err = ExtractCodeFromInput("raw-code-456")
	if err != nil || code != "raw-code-456" {
		t.Fatalf("ExtractCodeFromInput raw = (%q, %v)", code, err)
	}
}

func TestCookieRoundtripAndChunking(t *testing.T) {
	sess := Session{
		"access_token":  strings.Repeat("a", 5000),
		"refresh_token": "r1",
		"token_type":    "bearer",
		"expires_at":    float64(1900000000),
		"user":          map[string]any{"id": "u1"},
	}
	cookie, err := CookieFromSession(sess)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cookie, "sb-auth-auth-token.0=") || !strings.Contains(cookie, "; sb-auth-auth-token.1=") {
		t.Fatalf("expected multi-chunk cookie, got: %s", cookie[:80])
	}
	back, err := SessionFromCookie(cookie)
	if err != nil {
		t.Fatal(err)
	}
	if back["access_token"] != sess["access_token"] {
		t.Fatalf("roundtrip access_token mismatch")
	}
}

func TestNeedsRefreshAndMerge(t *testing.T) {
	old := Session{
		"access_token":  "a1",
		"refresh_token": "r1",
		"expires_at":    int64(100),
		"user":          map[string]any{"id": "u"},
	}
	if !NeedsRefresh(old, 0) {
		t.Fatal("expected NeedsRefresh at t=0 for expires_at=100")
	}
	if NeedsRefresh(old, -50) {
		t.Fatal("did not expect NeedsRefresh at t=-50")
	}
	merged, err := NormalizeSession(MergeRefresh(old, Session{
		"access_token":  "a2",
		"refresh_token": "r2",
		"expires_in":    float64(3600),
	}), time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if merged["access_token"] != "a2" || merged["user"] == nil {
		t.Fatalf("merge failed: %+v", merged)
	}
}
