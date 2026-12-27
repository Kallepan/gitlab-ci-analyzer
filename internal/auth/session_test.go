package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSessionManager_LifecycleAndCookieAttributes(t *testing.T) {
	m := NewSessionManager("https://gitlab.com", "glpat-env-token")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }

	// Without cookie, falls back to env credentials.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	creds, ok := m.Resolve(req)
	if !ok || creds.Source != SourceEnv || creds.Token != "glpat-env-token" {
		t.Fatalf("expected env fallback, got (%+v, %v)", creds, ok)
	}

	// Create session overrides env fallback.
	sid, err := m.Create(Credentials{
		GitLabURL: "https://gitlab.corp.internal",
		Token:     "glpat-session-token",
		Source:    SourceSession,
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	SetCookie(rec, req, sid)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Name != CookieName {
		t.Fatalf("unexpected cookie attributes: %+v", c)
	}

	reqWithCookie := httptest.NewRequest(http.MethodGet, "/", nil)
	reqWithCookie.AddCookie(c)
	creds, ok = m.Resolve(reqWithCookie)
	if !ok || creds.Source != SourceSession || creds.Token != "glpat-session-token" {
		t.Fatalf("expected session creds, got (%+v, %v)", creds, ok)
	}

	// Expiry falls back to env credentials.
	now = now.Add(25 * time.Hour)
	creds, ok = m.Resolve(reqWithCookie)
	if !ok || creds.Source != SourceEnv {
		t.Fatalf("expected fallback after expiry, got (%+v, %v)", creds, ok)
	}

	// Delete removes active session cleanly.
	sid2, err := m.Create(Credentials{GitLabURL: "https://gitlab.corp.internal", Token: "t2"})
	if err != nil {
		t.Fatal(err)
	}
	m.Delete(sid2)
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.AddCookie(&http.Cookie{Name: CookieName, Value: sid2})
	creds, ok = m.Resolve(req2)
	if !ok || creds.Source != SourceEnv {
		t.Fatalf("expected env fallback after delete, got (%+v, %v)", creds, ok)
	}
}
