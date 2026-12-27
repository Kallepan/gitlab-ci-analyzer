package auth

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// CookieName stores the random opaque session ID (never the GitLab token itself).
	CookieName     = "gca_session"
	defaultIdleTTL = 24 * time.Hour

	SourceEnv              = "env"
	SourceSession          = "session"
	SourceEncryptedProfile = "encrypted_profile"
)

// Credentials holds the active GitLab endpoint and access token inside backend memory.
type Credentials struct {
	GitLabURL string
	Token     string
	Source    string
}

type sessionEntry struct {
	creds     Credentials
	expiresAt time.Time
}

// SessionManager keeps UI-entered credentials strictly in memory (ADR-0003).
type SessionManager struct {
	mu       sync.RWMutex
	sessions map[string]sessionEntry
	envCreds Credentials
	idleTTL  time.Duration
	now      func() time.Time
}

// NewSessionManager creates a session manager with optional env fallback credentials.
func NewSessionManager(envURL, envToken string) *SessionManager {
	var envCreds Credentials
	if strings.TrimSpace(envToken) != "" {
		envCreds = Credentials{
			GitLabURL: strings.TrimSpace(envURL),
			Token:     strings.TrimSpace(envToken),
			Source:    SourceEnv,
		}
	}
	return &SessionManager{
		sessions: make(map[string]sessionEntry),
		envCreds: envCreds,
		idleTTL:  defaultIdleTTL,
		now:      time.Now,
	}
}

// Create stores credentials under a new CSPRNG session identifier.
func (m *SessionManager) Create(creds Credentials) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate session id: %w", err)
	}
	sid := base64.RawURLEncoding.EncodeToString(raw)

	if creds.Source == "" {
		creds.Source = SourceSession
	}

	m.mu.Lock()
	m.pruneLocked(m.now())
	m.sessions[sid] = sessionEntry{
		creds:     creds,
		expiresAt: m.now().Add(m.idleTTL),
	}
	m.mu.Unlock()

	return sid, nil
}

// Delete removes a session from memory.
func (m *SessionManager) Delete(sid string) {
	if sid == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, sid)
	m.mu.Unlock()
}

// Resolve returns the active credentials from the session cookie, falling back
// to configured environment credentials if present.
func (m *SessionManager) Resolve(r *http.Request) (Credentials, bool) {
	if sid := CookieValue(r); sid != "" {
		now := m.now()
		m.mu.Lock()
		entry, ok := m.sessions[sid]
		if ok {
			if now.After(entry.expiresAt) {
				delete(m.sessions, sid)
				ok = false
			} else {
				entry.expiresAt = now.Add(m.idleTTL)
				m.sessions[sid] = entry
			}
		}
		m.mu.Unlock()
		if ok {
			return entry.creds, true
		}
	}

	if m.envCreds.Token != "" {
		return m.envCreds, true
	}
	return Credentials{}, false
}

// SetCookie writes the session cookie with strict HttpOnly and SameSite attributes.
func SetCookie(w http.ResponseWriter, r *http.Request, sid string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isHTTPS(r),
		MaxAge:   int(defaultIdleTTL.Seconds()),
	})
}

// ClearCookie expires the session cookie on the client.
func ClearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isHTTPS(r),
		MaxAge:   -1,
	})
}

// CookieValue returns the session cookie value from r, or empty string if absent.
func CookieValue(r *http.Request) string {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func (m *SessionManager) pruneLocked(now time.Time) {
	for id, entry := range m.sessions {
		if now.After(entry.expiresAt) {
			delete(m.sessions, id)
		}
	}
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
