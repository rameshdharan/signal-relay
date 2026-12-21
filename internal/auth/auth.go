package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/store"
	"golang.org/x/crypto/argon2"
)

const (
	SessionCookieName = "sr_session"

	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
	argonSaltLen = 16
)

var (
	ErrInvalidCredentials = errors.New("invalid password")
	ErrRateLimited        = errors.New("too many login attempts; please try again later")
	ErrUnauthorized       = errors.New("unauthorized")
	ErrNoPasswordSet      = errors.New("server password is not configured; run 'signal-relay init' or set SIGNAL_RELAY_PASSWORD")
)

func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", errors.New("password must be at least 8 characters")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

func VerifyPassword(password, encodedHash string) (bool, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("unsupported password hash format")
	}
	var memory uint32
	var iterations uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallelism); err != nil {
		return false, fmt.Errorf("parse argon2 params: %w", err)
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, err
	}
	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, err
	}
	computed := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(computed, expectedHash) == 1, nil
}

func HashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

type ManagerConfig struct {
	PasswordHash      string
	EnvPassword       string
	SessionTTL        time.Duration
	DevInsecureCookie bool
	AllowedOrigins    []string
	TrustedProxies    []string
	RateLimitMax      int
	RateLimitWindow   time.Duration
}

type Manager struct {
	store             *store.Store
	passwordHash      string
	sessionTTL        time.Duration
	devInsecureCookie bool
	allowedOrigins    map[string]bool
	trustedCIDRs      []*net.IPNet
	trustedIPs        map[string]bool
	limiter           *rateLimiter
}

func NewManager(st *store.Store, cfg ManagerConfig) (*Manager, error) {
	pwHash := strings.TrimSpace(cfg.PasswordHash)
	if pwHash == "" && cfg.EnvPassword != "" {
		var err error
		pwHash, err = HashPassword(cfg.EnvPassword)
		if err != nil {
			return nil, fmt.Errorf("hash env password: %w", err)
		}
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 30 * 24 * time.Hour
	}
	if cfg.RateLimitMax <= 0 {
		cfg.RateLimitMax = 5
	}
	if cfg.RateLimitWindow <= 0 {
		cfg.RateLimitWindow = 15 * time.Minute
	}

	origins := make(map[string]bool, len(cfg.AllowedOrigins))
	for _, o := range cfg.AllowedOrigins {
		o = strings.TrimRight(strings.TrimSpace(strings.ToLower(o)), "/")
		if o != "" {
			origins[o] = true
		}
	}

	m := &Manager{
		store:             st,
		passwordHash:      pwHash,
		sessionTTL:        cfg.SessionTTL,
		devInsecureCookie: cfg.DevInsecureCookie,
		allowedOrigins:    origins,
		trustedIPs:        make(map[string]bool),
		limiter:           newRateLimiter(cfg.RateLimitMax, cfg.RateLimitWindow),
	}
	for _, p := range cfg.TrustedProxies {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.Contains(p, "/") {
			if _, cidr, err := net.ParseCIDR(p); err == nil {
				m.trustedCIDRs = append(m.trustedCIDRs, cidr)
			}
		} else {
			m.trustedIPs[p] = true
		}
	}
	return m, nil
}

func (m *Manager) HasPassword() bool {
	return m.passwordHash != ""
}

func (m *Manager) Login(ctx context.Context, clientIP, password, label, userAgent string) (string, store.Session, error) {
	if m.passwordHash == "" {
		return "", store.Session{}, ErrNoPasswordSet
	}
	if !m.limiter.Allow(clientIP) {
		return "", store.Session{}, ErrRateLimited
	}
	ok, err := VerifyPassword(password, m.passwordHash)
	if err != nil || !ok {
		return "", store.Session{}, ErrInvalidCredentials
	}
	// Reset limiter bucket on successful login
	m.limiter.Reset(clientIP)

	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return "", store.Session{}, err
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawBytes)
	now := time.Now()
	sess := store.Session{
		ID:         uuid.NewString(),
		TokenHash:  HashToken(rawToken),
		Label:      strings.TrimSpace(label),
		UserAgent:  userAgent,
		CreatedAt:  now.UnixMilli(),
		LastUsedAt: now.UnixMilli(),
		ExpiresAt:  now.Add(m.sessionTTL).UnixMilli(),
	}
	if sess.Label == "" {
		sess.Label = deriveSessionLabel(userAgent)
	}
	if err := m.store.CreateSession(ctx, sess); err != nil {
		return "", store.Session{}, err
	}
	return rawToken, sess, nil
}

func (m *Manager) AuthenticateRequest(r *http.Request) (store.Session, error) {
	token := extractToken(r)
	if token == "" {
		return store.Session{}, ErrUnauthorized
	}
	sess, err := m.store.GetSessionByTokenHash(r.Context(), HashToken(token))
	if err != nil {
		return store.Session{}, ErrUnauthorized
	}
	now := time.Now().UnixMilli()
	if sess.ExpiresAt <= now {
		_ = m.store.DeleteSession(r.Context(), sess.ID)
		return store.Session{}, ErrUnauthorized
	}
	// Throttle last_used_at writes to at most once per minute per session
	if now-sess.LastUsedAt > int64(time.Minute/time.Millisecond) {
		_ = m.store.TouchSession(r.Context(), sess.ID, now)
		sess.LastUsedAt = now
	}
	return sess, nil
}

func (m *Manager) SetSessionCookie(w http.ResponseWriter, rawToken string, expiresAtMs int64) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  time.UnixMilli(expiresAtMs),
		MaxAge:   int(time.Until(time.UnixMilli(expiresAtMs)).Seconds()),
		HttpOnly: true,
		Secure:   !m.devInsecureCookie,
		SameSite: http.SameSiteStrictMode,
	})
}

func (m *Manager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   !m.devInsecureCookie,
		SameSite: http.SameSiteStrictMode,
	})
}

// CheckOrigin validates the Origin header on mutating requests & WebSocket upgrades.
func (m *Manager) CheckOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Non-browser API clients (curl, CLI) using Bearer auth don't send Origin.
		// For browser cookie-only requests, browsers always send Origin on POST/PUT/DELETE/WS.
		return true
	}
	normOrigin := strings.TrimRight(strings.ToLower(origin), "/")
	if m.allowedOrigins[normOrigin] {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	// Same-host check (handles reverse proxies & tunnels transparently)
	if strings.EqualFold(parsed.Host, r.Host) {
		return true
	}
	if xfHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfHost != "" && m.isTrustedProxy(r.RemoteAddr) {
		if strings.EqualFold(parsed.Host, xfHost) {
			return true
		}
	}
	return false
}

func (m *Manager) ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if m.isTrustedProxy(r.RemoteAddr) {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			return cf
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			if first := strings.TrimSpace(parts[0]); first != "" {
				return first
			}
		}
	}
	return host
}

func (m *Manager) isTrustedProxy(remoteAddr string) bool {
	if len(m.trustedIPs) == 0 && len(m.trustedCIDRs) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if m.trustedIPs[host] {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, cidr := range m.trustedCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

func extractToken(r *http.Request) string {
	if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	}
	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

func deriveSessionLabel(ua string) string {
	l := strings.ToLower(ua)
	browser := "Browser"
	switch {
	case strings.Contains(l, "edg/"):
		browser = "Edge"
	case strings.Contains(l, "firefox/"):
		browser = "Firefox"
	case strings.Contains(l, "chrome/") && !strings.Contains(l, "chromium"):
		browser = "Chrome"
	case strings.Contains(l, "safari/") && !strings.Contains(l, "chrome/"):
		browser = "Safari"
	case strings.Contains(l, "curl/"):
		browser = "curl"
	}
	osName := ""
	switch {
	case strings.Contains(l, "iphone"):
		osName = "iPhone"
	case strings.Contains(l, "ipad"):
		osName = "iPad"
	case strings.Contains(l, "android"):
		osName = "Android"
	case strings.Contains(l, "mac os x") || strings.Contains(l, "macintosh"):
		osName = "macOS"
	case strings.Contains(l, "windows"):
		osName = "Windows"
	case strings.Contains(l, "linux"):
		osName = "Linux"
	}
	if osName != "" {
		return browser + " on " + osName
	}
	return browser
}

// In-memory sliding-window rate limiter per client IP.
type rateLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string][]time.Time
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		max:     max,
		window:  window,
		entries: make(map[string][]time.Time),
	}
}

func (rl *rateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-rl.window)
	times := rl.entries[key]
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= rl.max {
		rl.entries[key] = kept
		return false
	}
	kept = append(kept, now)
	rl.entries[key] = kept
	return true
}

func (rl *rateLimiter) Reset(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	delete(rl.entries, key)
}

// Helper for context session attachment
type sessionCtxKey struct{}

func WithSession(ctx context.Context, sess store.Session) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, sess)
}

func SessionFromContext(ctx context.Context) (store.Session, bool) {
	s, ok := ctx.Value(sessionCtxKey{}).(store.Session)
	return s, ok
}

// Unused import guard for strconv if needed later
var _ = strconv.Itoa
