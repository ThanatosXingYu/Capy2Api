package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"
)

type healthResponse struct {
	Status  string `json:"status"`
	Service string `json:"service"`
	Version string `json:"version"`
}

func Run(frontendAssets fs.FS, version string) error {
	dist, err := fs.Sub(frontendAssets, "frontend/dist")
	if err != nil {
		return err
	}

	config, err := NewConfigManager(os.Getenv("CAPY2API_CONFIG"))
	if err != nil {
		return err
	}
	config.Start(time.Second)
	defer config.Close()
	snapshot := config.Snapshot()

	store, err := NewStore(snapshot.DataPath, config)
	if err != nil {
		return err
	}
	defer store.Close()
	applyConcurrencyEnv()
	capy := NewCapyClient(config, store)
	syncService := NewCapySyncService(capy, store)
	syncService.Start()
	defer syncService.Close()
	models := NewModelRouter(store)
	proxy := NewProxy(config, store, models, capy)
	api := NewAPI(store, capy, models, proxy, config)
	devicePool := NewDevicePool(config, store, capy)
	api.SetDevicePool(devicePool)
	proxy.SetDevicePool(devicePool)
	proxy.SetAccountBannedHook(devicePool.Trigger)
	devicePool.Start()
	defer devicePool.Close()
	releaseChecker := NewReleaseChecker(version)
	adminAuth := NewAdminAuth(config, store)

	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /api/dashboard", api.HandleDashboard)
	adminMux.HandleFunc("GET /api/stats", api.HandleStats)
	adminMux.HandleFunc("GET /api/audit", api.HandleAudits)
	adminMux.HandleFunc("GET /api/audit/{id}", api.HandleAuditDetail)
	adminMux.HandleFunc("POST /api/audit/cleanup/records", api.HandleAuditRecordCleanup)
	adminMux.HandleFunc("POST /api/audit/cleanup/details", api.HandleAuditDetailCleanup)
	adminMux.HandleFunc("GET /api/accounts", api.HandleAccounts)
	adminMux.HandleFunc("GET /api/accounts/export", api.HandleAccountCredentialExport)
	adminMux.HandleFunc("GET /api/accounts/{id}/export", api.HandleAccountCredentialExport)
	adminMux.HandleFunc("POST /api/accounts/import", api.HandleAccountCredentialImport)
	adminMux.HandleFunc("POST /api/accounts/login-import", api.HandleAccountLoginImport)
	adminMux.HandleFunc("POST /api/accounts/register", api.HandleAccountRegister)
	adminMux.HandleFunc("POST /api/accounts/register-batch", api.HandleAccountRegisterBatch)
	adminMux.HandleFunc("POST /api/accounts/import-credentials", api.HandleAccountCredentialBatchImport)
	adminMux.HandleFunc("GET /api/account-jobs", api.HandleAccountJobs)
	adminMux.HandleFunc("GET /api/account-jobs/{id}", api.HandleAccountJob)
	adminMux.HandleFunc("DELETE /api/accounts/errors", api.HandleErrorAccountsDelete)
	adminMux.HandleFunc("DELETE /api/accounts/banned", api.HandleBannedAccountsDelete)
	adminMux.HandleFunc("DELETE /api/accounts/cleanup", api.HandleInactiveAccountsDelete)
	adminMux.HandleFunc("GET /api/device-pool", api.HandleDevicePool)
	adminMux.HandleFunc("POST /api/device-pool/reconcile", api.HandleDevicePoolReconcile)
	adminMux.HandleFunc("PATCH /api/accounts/{id}", api.HandleAccountUpdate)
	adminMux.HandleFunc("DELETE /api/accounts/{id}", api.HandleAccountDelete)
	adminMux.HandleFunc("POST /api/accounts/sync-all", api.HandleAccountSyncAll)
	adminMux.HandleFunc("POST /api/accounts/{id}/sync", api.HandleAccountSync)
	adminMux.HandleFunc("GET /api/keys", api.HandleKeys)
	adminMux.HandleFunc("POST /api/keys", api.HandleCreateKey)
	adminMux.HandleFunc("PATCH /api/keys/{id}", api.HandleUpdateKey)
	adminMux.HandleFunc("DELETE /api/keys/{id}", api.HandleDeleteKey)
	adminMux.HandleFunc("GET /api/models", api.HandleModels)
	adminMux.HandleFunc("PUT /api/models/settings", api.HandleModelSetting)
	adminMux.HandleFunc("DELETE /api/models/settings", api.HandleDeleteModel)
	adminMux.HandleFunc("GET /api/version", releaseChecker.HandleVersion)
	adminMux.HandleFunc("GET /api/settings", handleGetSettings(config))
	adminMux.HandleFunc("PUT /api/settings", handleUpdateSettings(config))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", handleHealth(version))
	mux.HandleFunc("POST /api/auth/setup", adminAuth.HandleSetup)
	mux.HandleFunc("POST /api/auth/login", adminAuth.HandleLogin)
	mux.HandleFunc("POST /api/auth/logout", adminAuth.HandleLogout)
	mux.HandleFunc("GET /api/auth/status", adminAuth.HandleStatus)
	mux.Handle("/api/", adminAuth.Require(adminMux))
	mux.HandleFunc("GET /v1/models", api.RequireAPIKey(proxy.HandleModels))
	for _, route := range []string{
		"POST /v1/chat/completions", "POST /v1/responses", "POST /v1/completions", "POST /v1/embeddings",
	} {
		mux.HandleFunc(route, api.RequireAPIKey(proxy.HandleRequest))
	}
	mux.Handle("/", spaHandler(dist))

	address := snapshot.ListenAddress
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		address = ":" + strings.TrimPrefix(port, ":")
	}
	server := &http.Server{
		Addr: address, Handler: recoverMiddleware(securityHeaders(mux)),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20,
	}

	if !adminPasswordConfigured(snapshot.AdminPassword) {
		log.Printf("Admin password is not configured; complete first-time setup in the web console")
	}
	log.Printf("Capy API base URL: %s", snapshot.CapyAPIBaseURL)
	if strings.TrimSpace(snapshot.ProxyURL) != "" {
		log.Printf("Capy outbound proxy: %s", snapshot.ProxyURL)
	}
	log.Printf("Capy2Api is running at http://localhost%s", displayAddress(address))

	serverErrors := make(chan error, 1)
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
		}
		close(serverErrors)
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	select {
	case err := <-serverErrors:
		return err
	case <-signals:
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}
	return nil
}

func displayAddress(address string) string {
	if strings.HasPrefix(address, ":") {
		return address
	}
	return "/ (listening on " + address + ")"
}

func handleHealth(version string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err := json.NewEncoder(w).Encode(healthResponse{
			Status: "ok", Service: "capy2api", Version: version,
		}); err != nil {
			log.Printf("encode health response: %v", err)
		}
	}
}

func spaHandler(dist fs.FS) http.Handler {
	files := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath != "." && cleanPath != "" {
			if info, err := fs.Stat(dist, cleanPath); err == nil && !info.IsDir() {
				if strings.HasPrefix(cleanPath, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		request := r.Clone(r.Context())
		request.URL.Path = "/"
		files.ServeHTTP(w, request)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("panic serving %s %s: %v", r.Method, r.URL.Path, recovered)
				writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal server error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}
