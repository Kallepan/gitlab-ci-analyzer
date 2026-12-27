package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gitlab-ci-analyzer/internal/auth"
	"gitlab-ci-analyzer/internal/config"
	"gitlab-ci-analyzer/internal/server"
	"gitlab-ci-analyzer/internal/storage"
	"gitlab-ci-analyzer/internal/tlsutil"
	"gitlab-ci-analyzer/web"
)

var version = "dev"

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(cfg.LogLevel),
	}))
	slog.SetDefault(logger)

	logger.Info("starting gitlab-ci-analyzer", "version", version, "config", cfg)

	tlsCfg, err := tlsutil.LoadTLSConfig(cfg.CustomCertsDir, cfg.TLSInsecureSkipVerify)
	if err != nil {
		logger.Error("failed to load TLS configuration", "error", err)
		os.Exit(1)
	}
	if cfg.TLSInsecureSkipVerify {
		logger.Warn("GITLAB_TLS_INSECURE is enabled; TLS certificate verification is bypassed")
	}

	store, err := storage.Open(cfg.DataDir)
	if err != nil {
		logger.Error("failed to initialize storage", "error", err)
		os.Exit(1)
	}
	defer func() { _ = store.Close() }()
	if pruned, pruneErr := store.PruneExpiredCache(context.Background(), time.Now().Unix()); pruneErr == nil && pruned > 0 {
		logger.Info("pruned expired cache entries", "count", pruned)
	}
	logger.Info("storage initialized", "mode", store.Mode(), "path", store.Path())

	assets, err := web.Assets()
	if err != nil {
		logger.Error("failed to load embedded frontend assets", "error", err)
		os.Exit(1)
	}

	sessions := auth.NewSessionManager(cfg.GitLabURL, cfg.GitLabToken)
	handler := server.NewHandler(server.Options{
		Version:   version,
		Config:    cfg,
		Assets:    assets,
		Store:     store,
		Sessions:  sessions,
		TLSConfig: tlsCfg,
	})

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("HTTP server listening", "addr", cfg.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server failed", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}
	logger.Info("server stopped cleanly")
}

func parseLogLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
