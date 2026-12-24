package app

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const adminCookieName = "capy2api_admin"

type adminSession struct {
	ExpiresAt time.Time
}

type loginAttempt struct {
	Count       int
	WindowStart time.Time
}

type AdminAuth struct {
	config   *ConfigManager
	store    *Store
	mu       sync.Mutex
	sessions map[string]adminSession
	attempts map[string]loginAttempt
}

func NewAdminAuth(config *ConfigManager, stores ...*Store) *AdminAuth {
	auth := &AdminAuth{config: config, sessions: map[string]adminSession{}, attempts: map[string]loginAttempt{}}
	if len(stores) > 0 {
		auth.store = stores[0]
	}
	if auth.store != nil {
		now := time.Now()
		if sessions, err := auth.store.LoadAdminSessions(); err == nil {
			for token, expires := range sessions {
				if now.Before(expires) {
					auth.sessions[token] = adminSession{ExpiresAt: expires}
				}
			}
		}
		_ = auth.store.PruneAdminSessions(now)
	}
	return auth
}

func (a *AdminAuth) passwordConfigured() bool {
	return adminPasswordConfigured(a.config.Snapshot().AdminPassword)
}

func (a *AdminAuth) HandleSetup(w http.ResponseWriter, r *http.Request) {
	if a.passwordConfigured() {
		writeJSON(w, http.StatusConflict, errorResponse{Error: "管理密码已经设置，请直接登录"})
		return
	}
	ip := clientIP(r)
	if !a.allowAttempt(ip) {
		writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "too many attempts; try again later"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var request struct {
		Password string `json:"password"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || ensureJSONEOF(decoder) != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid request body"})
		return
	}
	password := request.Password
	if len(password) < 6 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "管理密码至少需要 6 位"})
		return
	}
	if len([]byte(password)) > 72 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "管理密码不能超过 72 字节"})
		return
	}
	updated := a.config.Snapshot().Config
	updated.AdminPassword = password
	if err := a.config.Update(updated); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}
	a.clearFailures(ip)
	if _, err := a.issueSession(w, r); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "could not create session"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

func (a *AdminAuth) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !a.passwordConfigured() {
		writeJSON(w, http.StatusConflict, errorResponse{Error: "系统尚未设置管理密码，请先完成首次设置"})
		return
	}
	ip := clientIP(r)
	if !a.allowAttempt(ip) {
		writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "too many login attempts; try again later"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var request struct {
		Password string `json:"password"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || ensureJSONEOF(decoder) != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid request body"})
		return
	}
	if !adminPasswordMatches(a.config.Snapshot().AdminPassword, request.Password) {
		a.recordFailure(ip)
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "invalid password"})
		return
	}
	a.clearFailures(ip)
	expires, err := a.issueSession(w, r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "could not create session"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "expires_at": expires})
}

func (a *AdminAuth) issueSession(w http.ResponseWriter, r *http.Request) (time.Time, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	expires := time.Now().Add(24 * time.Hour)
	a.mu.Lock()
	a.pruneLocked(time.Now())
	a.sessions[token] = adminSession{ExpiresAt: expires}
	a.mu.Unlock()
	if a.store != nil {
		if err := a.store.SaveAdminSession(token, expires); err != nil {
			a.mu.Lock()
			delete(a.sessions, token)
			a.mu.Unlock()
			return time.Time{}, err
		}
		_ = a.store.PruneAdminSessions(time.Now())
	}
	http.SetCookie(w, &http.Cookie{
		Name: adminCookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: requestIsHTTPS(r), SameSite: http.SameSiteStrictMode,
		Expires: expires, MaxAge: int((24 * time.Hour).Seconds()),
	})
	return expires, nil
}

func (a *AdminAuth) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(adminCookieName); err == nil {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
		if a.store != nil {
			_ = a.store.DeleteAdminSession(cookie.Value)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name: adminCookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: requestIsHTTPS(r), SameSite: http.SameSiteStrictMode,
		Expires: time.Unix(1, 0), MaxAge: -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (a *AdminAuth) HandleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"authenticated":       a.Authenticated(r),
		"setup_required":      !a.passwordConfigured(),
		"password_configured": a.passwordConfigured(),
	})
}

func (a *AdminAuth) Authenticated(r *http.Request) bool {
	cookie, err := r.Cookie(adminCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[cookie.Value]
	if !ok || now.After(session.ExpiresAt) {
		delete(a.sessions, cookie.Value)
		if a.store != nil {
			_ = a.store.DeleteAdminSession(cookie.Value)
		}
		return false
	}
	return true
}

func (a *AdminAuth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.Authenticated(r) {
			writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *AdminAuth) allowAttempt(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	attempt := a.attempts[ip]
	if now.Sub(attempt.WindowStart) > 10*time.Minute {
		delete(a.attempts, ip)
		return true
	}
	return attempt.Count < 10
}

func (a *AdminAuth) recordFailure(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	attempt := a.attempts[ip]
	if attempt.WindowStart.IsZero() || now.Sub(attempt.WindowStart) > 10*time.Minute {
		attempt = loginAttempt{WindowStart: now}
	}
	attempt.Count++
	a.attempts[ip] = attempt
}

func (a *AdminAuth) clearFailures(ip string) {
	a.mu.Lock()
	delete(a.attempts, ip)
	a.mu.Unlock()
}

func (a *AdminAuth) pruneLocked(now time.Time) {
	for token, session := range a.sessions {
		if now.After(session.ExpiresAt) {
			delete(a.sessions, token)
		}
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func requestIsHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
