package server

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"

	"gitlab-ci-analyzer/internal/auth"
	"gitlab-ci-analyzer/internal/config"
	"gitlab-ci-analyzer/internal/gitlab"
	"gitlab-ci-analyzer/internal/optimizer"
	"gitlab-ci-analyzer/internal/sourcemap"
	"gitlab-ci-analyzer/internal/storage"
	"gitlab-ci-analyzer/internal/xray"
)

const maxJSONBodyBytes = 64 * 1024

// Options configures the HTTP server handler.
type Options struct {
	Version   string
	Config    config.Config
	Assets    fs.FS
	Store     *storage.Store
	Sessions  *auth.SessionManager
	TLSConfig *tls.Config
}

type capabilitiesResponse struct {
	Version          string `json:"version"`
	PersistenceMode  string `json:"persistenceMode"`
	GitLabConfigured bool   `json:"gitlabConfigured"`
	GitLabURL        string `json:"gitlabURL"`
	AuthSource       string `json:"authSource,omitempty"`
	TLSInsecure      bool   `json:"tlsInsecure"`
	HasMasterKey     bool   `json:"hasMasterKey"`
	ZeroTelemetry    bool   `json:"zeroTelemetry"`
	AirGapSafe       bool   `json:"airGapSafe"`
}

type connectRequest struct {
	GitLabURL        string `json:"gitlabURL"`
	Token            string `json:"token"`
	PersistEncrypted bool   `json:"persistEncrypted"`
	ProfileName      string `json:"profileName"`
	Passphrase       string `json:"passphrase"`
}

type unlockRequest struct {
	Passphrase string `json:"passphrase"`
}

type authStatusResponse struct {
	Connected bool                    `json:"connected"`
	Source    string                  `json:"source,omitempty"`
	GitLabURL string                  `json:"gitlabURL,omitempty"`
	Probe     *gitlab.ConnectionProbe `json:"probe,omitempty"`
}

// NewHandler constructs the HTTP handler with API routes, security headers, CSRF checks, and SPA fallback.
func NewHandler(opts Options) http.Handler {
	mux := http.NewServeMux()
	version := opts.Version
	if version == "" {
		version = "dev"
	}

	sessions := opts.Sessions
	if sessions == nil {
		sessions = auth.NewSessionManager(opts.Config.GitLabURL, opts.Config.GitLabToken)
	}

	persistenceMode := storage.ModeMemory
	if opts.Store != nil {
		persistenceMode = opts.Store.Mode()
	}

	newGitLabClient := func(creds auth.Credentials) (*gitlab.Client, error) {
		return gitlab.NewClient(gitlab.Options{
			BaseURL:   creds.GitLabURL,
			Token:     creds.Token,
			TLSConfig: opts.TLSConfig,
			Store:     opts.Store,
		})
	}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "ok",
			"version": version,
		})
	})

	mux.HandleFunc("GET /api/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		creds, connected := sessions.Resolve(r)
		gitlabURL := opts.Config.GitLabURL
		authSource := ""
		if connected {
			gitlabURL = creds.GitLabURL
			authSource = creds.Source
		}

		writeJSON(w, http.StatusOK, capabilitiesResponse{
			Version:          version,
			PersistenceMode:  persistenceMode,
			GitLabConfigured: connected,
			GitLabURL:        gitlabURL,
			AuthSource:       authSource,
			TLSInsecure:      opts.Config.TLSInsecureSkipVerify,
			HasMasterKey:     opts.Config.MasterKey != "",
			ZeroTelemetry:    true,
			AirGapSafe:       true,
		})
	})

	mux.HandleFunc("GET /api/v1/auth/status", func(w http.ResponseWriter, r *http.Request) {
		creds, connected := sessions.Resolve(r)
		if !connected {
			writeJSON(w, http.StatusOK, authStatusResponse{Connected: false})
			return
		}
		resp := authStatusResponse{
			Connected: true,
			Source:    creds.Source,
			GitLabURL: creds.GitLabURL,
		}
		if strings.EqualFold(r.URL.Query().Get("verify"), "true") {
			client, err := newGitLabClient(creds)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			probe, err := client.ProbeConnection(r.Context())
			if err != nil {
				writeGitLabError(w, err)
				return
			}
			resp.Probe = probe
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.Handle("POST /api/v1/auth/connect", requireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req connectRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		normalizedURL, err := config.NormalizeGitLabURL(req.GitLabURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Invalid GitLab URL: "+err.Error())
			return
		}
		token := strings.TrimSpace(req.Token)
		if token == "" {
			writeError(w, http.StatusBadRequest, "GitLab access token is required (read_api scope).")
			return
		}

		creds := auth.Credentials{
			GitLabURL: normalizedURL,
			Token:     token,
			Source:    auth.SourceSession,
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		probe, err := client.ProbeConnection(r.Context())
		if err != nil {
			writeGitLabError(w, err)
			return
		}

		var savedProfile *storage.ProfileMetadata
		if req.PersistEncrypted {
			if opts.Store == nil || opts.Store.Mode() != storage.ModeSQLite {
				writeError(w, http.StatusConflict, "Encrypted persistence requires a writable /data volume (currently running in memory mode).")
				return
			}
			passphrase := req.Passphrase
			if passphrase == "" {
				passphrase = opts.Config.MasterKey
			}
			if passphrase == "" {
				writeError(w, http.StatusBadRequest, "A passphrase (or ANALYZER_MASTER_KEY) is required to encrypt and save the profile.")
				return
			}
			salt, nonce, ct, err := storage.EncryptSecret(passphrase, token)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to encrypt token.")
				return
			}
			profileName := strings.TrimSpace(req.ProfileName)
			if profileName == "" {
				profileName = normalizedURL
			}
			id, err := newProfileID()
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to generate profile ID.")
				return
			}
			profile := storage.EncryptedProfile{
				ID:         id,
				Name:       profileName,
				GitLabURL:  normalizedURL,
				Salt:       salt,
				Nonce:      nonce,
				Ciphertext: ct,
			}
			if err := opts.Store.SaveEncryptedProfile(r.Context(), profile); err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to save encrypted profile.")
				return
			}
			savedProfile = &storage.ProfileMetadata{
				ID:        profile.ID,
				Name:      profile.Name,
				GitLabURL: profile.GitLabURL,
			}
			creds.Source = auth.SourceEncryptedProfile
		}

		sid, err := sessions.Create(creds)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to create session.")
			return
		}
		auth.SetCookie(w, r, sid)

		writeJSON(w, http.StatusOK, map[string]any{
			"connected":    true,
			"source":       creds.Source,
			"gitlabURL":    normalizedURL,
			"probe":        probe,
			"savedProfile": savedProfile,
		})
	})))

	mux.Handle("POST /api/v1/auth/disconnect", requireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions.Delete(auth.CookieValue(r))
		auth.ClearCookie(w, r)
		writeJSON(w, http.StatusOK, map[string]bool{"connected": false})
	})))

	mux.HandleFunc("GET /api/v1/auth/profiles", func(w http.ResponseWriter, r *http.Request) {
		if opts.Store == nil {
			writeJSON(w, http.StatusOK, map[string]any{"profiles": []storage.ProfileMetadata{}})
			return
		}
		profiles, err := opts.Store.ListEncryptedProfiles(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to list encrypted profiles.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
	})

	mux.Handle("POST /api/v1/auth/profiles/{id}/unlock", requireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.Store == nil {
			writeError(w, http.StatusNotFound, "Profile storage unavailable.")
			return
		}
		id := r.PathValue("id")
		profile, ok, err := opts.Store.GetEncryptedProfile(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read profile.")
			return
		}
		if !ok {
			writeError(w, http.StatusNotFound, "Profile not found.")
			return
		}

		var req unlockRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		passphrase := req.Passphrase
		if passphrase == "" {
			passphrase = opts.Config.MasterKey
		}
		token, err := storage.DecryptSecret(passphrase, profile.Salt, profile.Nonce, profile.Ciphertext)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "Failed to unlock profile: invalid passphrase.")
			return
		}

		creds := auth.Credentials{
			GitLabURL: profile.GitLabURL,
			Token:     token,
			Source:    auth.SourceEncryptedProfile,
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		probe, err := client.ProbeConnection(r.Context())
		if err != nil {
			writeGitLabError(w, err)
			return
		}

		sid, err := sessions.Create(creds)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to create session.")
			return
		}
		auth.SetCookie(w, r, sid)

		writeJSON(w, http.StatusOK, map[string]any{
			"connected": true,
			"source":    creds.Source,
			"gitlabURL": profile.GitLabURL,
			"probe":     probe,
		})
	})))

	mux.Handle("DELETE /api/v1/auth/profiles/{id}", requireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.Store == nil {
			writeError(w, http.StatusNotFound, "Profile storage unavailable.")
			return
		}
		deleted, err := opts.Store.DeleteEncryptedProfile(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to delete profile.")
			return
		}
		if !deleted {
			writeError(w, http.StatusNotFound, "Profile not found.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	})))

	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		creds, ok := sessions.Resolve(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "Not connected to GitLab.")
			return
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		perPage, _ := strconv.Atoi(q.Get("per_page"))
		projects, err := client.ListProjects(r.Context(), q.Get("search"), page, perPage)
		if err != nil {
			writeGitLabError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
	})

	mux.HandleFunc("GET /api/v1/projects/{id}/pipelines", func(w http.ResponseWriter, r *http.Request) {
		creds, ok := sessions.Resolve(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "Not connected to GitLab.")
			return
		}
		projectID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || projectID <= 0 {
			writeError(w, http.StatusBadRequest, "Invalid project ID.")
			return
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		perPage, _ := strconv.Atoi(q.Get("per_page"))
		pipelines, err := client.ListPipelines(r.Context(), projectID, q.Get("ref"), page, perPage)
		if err != nil {
			writeGitLabError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pipelines": pipelines})
	})

	mux.HandleFunc("GET /api/v1/projects/{id}/pipelines/{pipeline_id}/xray", func(w http.ResponseWriter, r *http.Request) {
		creds, ok := sessions.Resolve(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "Not connected to GitLab.")
			return
		}
		projectID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || projectID <= 0 {
			writeError(w, http.StatusBadRequest, "Invalid project ID.")
			return
		}
		pipelineID, err := strconv.ParseInt(r.PathValue("pipeline_id"), 10, 64)
		if err != nil || pipelineID <= 0 {
			writeError(w, http.StatusBadRequest, "Invalid pipeline ID.")
			return
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		forceRefresh := strings.EqualFold(r.URL.Query().Get("refresh"), "true")
		svc := xray.NewService(client, opts.Store, opts.Config.TraceWorkers)
		report, err := svc.AnalyzePipeline(r.Context(), projectID, pipelineID, forceRefresh)
		if err != nil {
			writeGitLabError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})

	mux.HandleFunc("GET /api/v1/projects/{id}/sourcemap", func(w http.ResponseWriter, r *http.Request) {
		creds, ok := sessions.Resolve(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "Not connected to GitLab.")
			return
		}
		projectID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || projectID <= 0 {
			writeError(w, http.StatusBadRequest, "Invalid project ID.")
			return
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		q := r.URL.Query()
		forceRefresh := strings.EqualFold(q.Get("refresh"), "true")
		svc := sourcemap.NewService(client, opts.Store)
		report, err := svc.Analyze(r.Context(), projectID, q.Get("ref"), q.Get("sha"), q.Get("file"), forceRefresh)
		if err != nil {
			writeGitLabError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})

	mux.HandleFunc("GET /api/v1/projects/{id}/optimize", func(w http.ResponseWriter, r *http.Request) {
		creds, ok := sessions.Resolve(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "Not connected to GitLab.")
			return
		}
		projectID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || projectID <= 0 {
			writeError(w, http.StatusBadRequest, "Invalid project ID.")
			return
		}
		client, err := newGitLabClient(creds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		q := r.URL.Query()
		forceRefresh := strings.EqualFold(q.Get("refresh"), "true")
		var pipelineID int64
		if rawPID := strings.TrimSpace(q.Get("pipeline_id")); rawPID != "" {
			pipelineID, err = strconv.ParseInt(rawPID, 10, 64)
			if err != nil || pipelineID <= 0 {
				writeError(w, http.StatusBadRequest, "Invalid pipeline_id.")
				return
			}
		}

		smSvc := sourcemap.NewService(client, opts.Store)
		var xrSvc *xray.Service
		if pipelineID > 0 {
			xrSvc = xray.NewService(client, opts.Store, opts.Config.TraceWorkers)
		}
		optSvc := optimizer.NewService(smSvc, xrSvc, optimizer.NewEngine())
		report, err := optSvc.Analyze(r.Context(), projectID, q.Get("ref"), q.Get("sha"), q.Get("file"), pipelineID, forceRefresh)
		if err != nil {
			writeGitLabError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})

	mux.Handle("GET /", spaHandler(opts.Assets))

	return securityHeaders(mux)
}

func requireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Requested-With") != "fetch" {
			writeError(w, http.StatusForbidden, "Missing X-Requested-With: fetch header.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func decodeJSON(r *http.Request, out any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return errors.New("invalid JSON request body")
	}
	return nil
}

func newProfileID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func writeGitLabError(w http.ResponseWriter, err error) {
	var apiErr *gitlab.APIError
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		writeError(w, status, apiErr.Message)
		return
	}
	writeError(w, http.StatusBadGateway, err.Error())
}

func spaHandler(assets fs.FS) http.Handler {
	if assets == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("GitLab CI Analyzer API is running. Build web/dist to serve the dashboard UI.\n"))
		})
	}

	fileServer := http.FileServer(http.FS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath == "" || cleanPath == "." {
			cleanPath = "index.html"
		}

		if info, err := fs.Stat(assets, cleanPath); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}

		indexBytes, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("GitLab CI Analyzer API is running. Run `just build-frontend` to bundle the UI.\n"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexBytes)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
