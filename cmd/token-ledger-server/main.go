package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jbmay/token-ledger/internal/auth"
	"github.com/jbmay/token-ledger/internal/server"
	"github.com/jbmay/token-ledger/internal/store"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		runHashPassword(os.Args[2:])
		return
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	addr := envOr("LISTEN_ADDR", ":8080")
	dsn := envOr("DATABASE_URL", "./data/token-ledger.db")

	adminPassword := strings.TrimSpace(os.Getenv("ADMIN_PASSWORD"))
	if pwFile := strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_FILE")); pwFile != "" && adminPassword == "" {
		v, err := auth.ReadSecretFile(pwFile)
		if err != nil {
			logger.Error("failed to read ADMIN_PASSWORD_FILE", "error", err)
			os.Exit(1)
		}
		adminPassword = v
	}

	adminPasswordHash := strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_HASH"))
	if hashFile := strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_HASH_FILE")); hashFile != "" && adminPasswordHash == "" {
		v, err := auth.ReadSecretFile(hashFile)
		if err != nil {
			logger.Error("failed to read ADMIN_PASSWORD_HASH_FILE", "error", err)
			os.Exit(1)
		}
		adminPasswordHash = v
	}

	oidcClientSecret := strings.TrimSpace(os.Getenv("OIDC_CLIENT_SECRET"))
	if secFile := strings.TrimSpace(os.Getenv("OIDC_CLIENT_SECRET_FILE")); secFile != "" && oidcClientSecret == "" {
		v, err := auth.ReadSecretFile(secFile)
		if err != nil {
			logger.Error("failed to read OIDC_CLIENT_SECRET_FILE", "error", err)
			os.Exit(1)
		}
		oidcClientSecret = v
	}

	oidcCfg := auth.OIDCConfig{
		IssuerURL:     strings.TrimSpace(os.Getenv("OIDC_ISSUER_URL")),
		ClientID:      strings.TrimSpace(os.Getenv("OIDC_CLIENT_ID")),
		ClientSecret:  oidcClientSecret,
		RedirectURL:   strings.TrimSpace(os.Getenv("OIDC_REDIRECT_URL")),
		Scopes:        splitCSV(os.Getenv("OIDC_SCOPES")),
		AllowedEmails: splitCSV(os.Getenv("OIDC_ALLOWED_EMAILS")),
		AllowedSubs:   splitCSV(os.Getenv("OIDC_ALLOWED_SUBS")),
		AllowAnyUser:  parseBoolEnv("OIDC_ALLOW_ANY_USER"),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, dsn)
	if err != nil {
		logger.Error("failed to initialize database", "error", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()

	var oidcProvider *auth.OIDCProvider
	if oidcCfg.Enabled() {
		initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		oidcProvider, err = auth.NewOIDCProvider(initCtx, oidcCfg)
		cancel()
		if err != nil {
			logger.Error("failed to initialize OIDC provider", "error", err)
			os.Exit(1)
		}
		logger.Info("OIDC login enabled", "issuer", oidcCfg.IssuerURL)
	}

	authMgr, err := auth.NewManager(auth.Config{
		AdminUsername:     envOr("ADMIN_USERNAME", "admin"),
		AdminPassword:     adminPassword,
		AdminPasswordHash: adminPasswordHash,
		CookieSecureMode:  envOr("COOKIE_SECURE", "auto"),
		DisableUIAuth:     parseBoolEnv("DISABLE_UI_AUTH"),
		StateSecret:       strings.TrimSpace(os.Getenv("APP_SECRET")),
		OIDC:              oidcCfg,
	}, oidcProvider)
	if err != nil {
		logger.Error("invalid auth configuration", "error", err)
		os.Exit(1)
	}

	devStaticDir := strings.TrimSpace(os.Getenv("DEV_STATIC_DIR"))
	srv := server.NewWithOptions(st, authMgr, server.Options{
		DevStaticDir: devStaticDir,
		ShutdownCh:   ctx.Done(),
	})
	if syncSources := splitCSV(os.Getenv("PRICING_SYNC_SOURCES")); len(syncSources) > 0 {
		interval := 24 * time.Hour
		if rawInt := strings.TrimSpace(os.Getenv("PRICING_SYNC_INTERVAL")); rawInt != "" {
			if parsed, parseErr := time.ParseDuration(rawInt); parseErr == nil {
				interval = parsed
			} else {
				logger.Warn("invalid PRICING_SYNC_INTERVAL, using 24h", "value", rawInt, "error", parseErr)
			}
		}
		if interval < 15*time.Minute {
			interval = 15 * time.Minute
		}
		syncScope := envOr("PRICING_SYNC_SCOPE", "used")
		syncMode := envOr("PRICING_SYNC_MODE", "add_missing")
		go runBackgroundPricingSync(ctx, logger, srv, syncSources, interval, syncScope, syncMode)
	}

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("token-ledger-server listening",
			"version", version,
			"addr", addr,
			"dialect", st.Dialect(),
			"password_auth", authMgr.PasswordEnabled(),
			"oidc_auth", authMgr.OIDCEnabled(),
			"dev_static_dir", devStaticDir,
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down gracefully")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	case err := <-errCh:
		if err != nil {
			logger.Error("server exited with error", "error", err)
			os.Exit(1)
		}
	}
}

func runBackgroundPricingSync(
	ctx context.Context,
	logger *slog.Logger,
	srv *server.Server,
	sources []string,
	interval time.Duration,
	scope string,
	mode string,
) {
	syncOnce := func() {
		syncCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		res, err := srv.SyncCatalog(syncCtx, server.CatalogSyncRequest{
			Sources: sources,
			Scope:   scope,
			Mode:    mode,
		})
		if err != nil {
			logger.Warn("background pricing catalog sync failed", "sources", sources, "error", err)
			return
		}
		logger.Info("background pricing catalog sync complete",
			"sources", res.Sources,
			"added", res.Added,
			"updated", res.Updated,
			"unchanged", res.Unchanged,
			"unmatched", len(res.UnmatchedModels),
		)
	}

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		syncOnce()
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			syncOnce()
		}
	}
}

func runHashPassword(args []string) {
	fs := flag.NewFlagSet("hash-password", flag.ExitOnError)
	pw := fs.String("password", "", "plaintext password to hash (or read from ADMIN_PASSWORD env)")
	_ = fs.Parse(args)
	plain := *pw
	if plain == "" {
		plain = os.Getenv("ADMIN_PASSWORD")
	}
	if plain == "" {
		fmt.Fprintln(os.Stderr, "usage: token-ledger-server hash-password --password <secret>")
		os.Exit(1)
	}
	h, err := auth.HashPassword(plain)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(h)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseBoolEnv(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
