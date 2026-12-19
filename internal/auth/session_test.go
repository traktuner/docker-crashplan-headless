package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWebSessionIsIndependentAndCookieIsProtected(t *testing.T) {
	m, err := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	session, err := m.Login("operator", "fixture-password-12345")
	if err != nil {
		t.Fatal(err)
	}
	cookie := m.Cookie(session)
	if !cookie.HttpOnly || !cookie.Secure || cookie.Path != "/" || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unprotected session cookie: %+v", cookie)
	}
	r := httptest.NewRequest("POST", "https://backup.fixture.invalid/api/scan", nil)
	r.AddCookie(cookie)
	r.Header.Set("Origin", "https://backup.fixture.invalid")
	r.Header.Set("X-CSRF-Token", session.CSRF)
	principal, err := m.Authorize(r, true)
	if err != nil || principal.ID != session.ID {
		t.Fatal("own web session rejected", err)
	}
	r.Header.Set("Authorization", "token native-token-canary")
	r.Header.Del("Cookie")
	if _, err := m.Authorize(r, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("native token accepted as local UI authentication")
	}
}

func TestUnrelatedClientFailuresDoNotLockOutAdmin(t *testing.T) {
	m, _ := NewOrigins("operator", "fixture-password-12345", []string{"https://backup.fixture.invalid", "https://alias.fixture.invalid"}, 30*time.Minute)
	for i := 0; i < 5; i++ {
		m.LoginFrom(context.Background(), "192.0.2.1", "operator", "wrong")
	}
	session, err := m.LoginFrom(context.Background(), "192.0.2.2", "operator", "fixture-password-12345")
	if err != nil {
		t.Fatal("unrelated failures locked out admin", err)
	}
	r := httptest.NewRequest("GET", "https://alias.fixture.invalid/api/v1/state", nil)
	r.AddCookie(m.Cookie(session))
	r.Header.Set("X-Forwarded-Host", "attacker.invalid")
	if _, err := m.Authorize(r, false); err != nil {
		t.Fatal("approved alias not usable", err)
	}
}

func TestSessionIdleLimitSlidesButAbsoluteLimitDoesNot(t *testing.T) {
	m, _ := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", 30*time.Minute)
	now := time.Now()
	m.now = func() time.Time { return now }
	s, err := m.Login("operator", "fixture-password-12345")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "https://backup.fixture.invalid/api/v1/state", nil)
	r.AddCookie(m.Cookie(s))
	for i := 0; i < 35; i++ {
		now = now.Add(20 * time.Minute)
		if _, err := m.Authorize(r, false); err != nil {
			t.Fatal("active session expired early", err)
		}
	}
	now = now.Add(20 * time.Minute)
	if _, err := m.Authorize(r, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("absolute 12h limit not enforced")
	}
}

func TestCrossOriginAndMissingCSRFAreRejected(t *testing.T) {
	m, _ := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", time.Hour)
	session, _ := m.Login("operator", "fixture-password-12345")
	for _, origin := range []string{"", "https://attacker.invalid", "https://backup.fixture.invalid.attacker.invalid"} {
		r := httptest.NewRequest("POST", "https://backup.fixture.invalid/api/scan", nil)
		r.AddCookie(m.Cookie(session))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-CSRF-Token", session.CSRF)
		if _, err := m.Authorize(r, true); !errors.Is(err, ErrCSRF) {
			t.Errorf("origin %q: %v", origin, err)
		}
	}
	r := httptest.NewRequest("POST", "https://backup.fixture.invalid/api/scan", nil)
	r.AddCookie(m.Cookie(session))
	r.Header.Set("Origin", "https://backup.fixture.invalid")
	if _, err := m.Authorize(r, true); !errors.Is(err, ErrCSRF) {
		t.Fatal("missing CSRF accepted", err)
	}
}

func TestDNSRebindingHostAndExpiredOrLoggedOutSessionsFail(t *testing.T) {
	m, _ := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", time.Hour)
	session, _ := m.Login("operator", "fixture-password-12345")
	r := httptest.NewRequest("GET", "https://attacker.invalid/api/status", nil)
	r.AddCookie(m.Cookie(session))
	if _, err := m.Authorize(r, false); !errors.Is(err, ErrOrigin) {
		t.Fatal("unapproved host accepted")
	}
	r = httptest.NewRequest("GET", "https://backup.fixture.invalid/api/status", nil)
	r.AddCookie(m.Cookie(session))
	m.Logout(session.ID)
	if _, err := m.Authorize(r, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("logged-out session still works")
	}
	expiring, _ := m.Login("operator", "fixture-password-12345")
	r = httptest.NewRequest("GET", "https://backup.fixture.invalid/api/status", nil)
	r.AddCookie(m.Cookie(expiring))
	m.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := m.Authorize(r, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("expired session accepted")
	}
}

func TestWrongPasswordAndRepeatedFailuresStayUnauthorized(t *testing.T) {
	m, _ := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", time.Hour)
	for i := 0; i < 5; i++ {
		if _, err := m.Login("operator", "wrong-password"); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	if _, err := m.Login("operator", "fixture-password-12345"); err != nil {
		t.Fatal("earlier failures locked out a valid login", err)
	}
}

func TestPassiveEventStreamDoesNotRenewIdleSession(t *testing.T) {
	m, _ := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", 30*time.Minute)
	now := time.Now()
	m.now = func() time.Time { return now }
	session, _ := m.Login("operator", "fixture-password-12345")
	r := httptest.NewRequest("GET", "https://backup.fixture.invalid/api/v1/events", nil)
	r.AddCookie(m.Cookie(session))
	now = now.Add(20 * time.Minute)
	if _, err := m.AuthorizePassive(r); err != nil {
		t.Fatal(err)
	}
	now = now.Add(11 * time.Minute)
	if _, err := m.AuthorizePassive(r); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("SSE heartbeat extended idle login")
	}
}

func TestCookieUsesTheSelectedApprovedOrigin(t *testing.T) {
	m, _ := NewOrigins("operator", "fixture-password-12345", []string{"https://backup.fixture.invalid", "http://backup.fixture.invalid"}, time.Hour)
	s, _ := m.Login("operator", "fixture-password-12345")
	r := httptest.NewRequest("POST", "http://backup.fixture.invalid/api/v1/session", nil)
	r.Header.Set("Origin", "http://backup.fixture.invalid")
	if m.CookieFor(s, r).Secure {
		t.Fatal("explicit HTTP origin cannot use its login cookie")
	}
	r.Header.Set("Origin", "https://backup.fixture.invalid")
	if !m.CookieFor(s, r).Secure {
		t.Fatal("HTTPS cookie not secure")
	}
}

func TestRejectsWeakPasswordAndNonCanonicalOrigins(t *testing.T) {
	for _, origin := range []string{"https://backup.fixture.invalid/path", "https://user:password@backup.fixture.invalid", "https://backup.fixture.invalid?token=x", "javascript:alert(1)", "https://backup.fixture.invalid#x"} {
		if _, err := New("operator", "fixture-password-12345", origin, time.Hour); err == nil {
			t.Errorf("unsafe origin accepted: %s", origin)
		}
	}
	if _, err := New("operator", "short", "https://backup.fixture.invalid", time.Hour); err == nil {
		t.Fatal("weak web password accepted")
	}
}

// A flood of sign-ins from one peer must not block another peer.
func TestLoginFloodFromOnePeerDoesNotBlockAnother(t *testing.T) {
	m, err := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var releases []func()
	for i := 0; i < maxInflightPerPeer; i++ {
		release, err := m.AdmitLogin("192.0.2.66")
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	if _, err := m.AdmitLogin("192.0.2.66"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("a third open request from one peer was admitted: %v", err)
	}
	release, err := m.AdmitLogin("192.0.2.7")
	if err != nil {
		t.Fatalf("another peer was blocked: %v", err)
	}
	release()
	for _, r := range releases {
		r()
		r() // a second release is a no-op
	}
	if len(m.inflight) != 0 {
		t.Fatalf("open requests not released: %v", m.inflight)
	}
	// Fill the flooding peer's hashing queue past its limit.
	limited := false
	for i := 0; i < 40 && !limited; i++ {
		m.mu.Lock()
		b := m.buckets["192.0.2.66"]
		b.window = time.Now()
		b.nextHash = time.Now().Add(3 * time.Second)
		m.buckets["192.0.2.66"] = b
		m.mu.Unlock()
		_, err := m.LoginFrom(context.Background(), "192.0.2.66", "operator", "wrong")
		limited = errors.Is(err, ErrRateLimited)
	}
	if !limited {
		t.Fatal("the flooding peer was never rate limited")
	}
	m.mu.Lock()
	own := m.buckets["192.0.2.7"]
	m.mu.Unlock()
	if own.nextHash.After(time.Now().Add(time.Second)) {
		t.Fatal("another peer's queue delays the operator")
	}
	if _, err := m.LoginFrom(context.Background(), "192.0.2.7", "operator", "fixture-password-12345"); err != nil {
		t.Fatalf("operator sign-in failed during another peer's flood: %v", err)
	}
}

func TestIPv6PeersShareTheir64(t *testing.T) {
	if peerKey("2001:db8:1:2::a") != peerKey("2001:db8:1:2:ffff::1") {
		t.Fatal("addresses of one /64 are separate peers")
	}
	if peerKey("2001:db8:1:2::a") == peerKey("2001:db8:1:3::a") {
		t.Fatal("different /64 networks share a peer")
	}
	if peerKey("192.0.2.7") != "192.0.2.7" || peerKey("not-an-address") != "not-an-address" {
		t.Fatal("IPv4 or unparsable peers changed")
	}
	m, err := New("operator", "fixture-password-12345", "https://backup.fixture.invalid", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxInflightPerPeer; i++ {
		if _, err := m.AdmitLogin(fmt.Sprintf("2001:db8:1:2::%x", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.AdmitLogin("2001:db8:1:2::ff"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("a third address of the same /64 was admitted: %v", err)
	}
}
