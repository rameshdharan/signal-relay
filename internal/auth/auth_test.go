package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/signal-relay/signal-relay/internal/store"
)

func TestPasswordHashSessionsRateLimitAndOrigin(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	hash, err := HashPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if ok, err := VerifyPassword("correct-horse-battery-staple", hash); err != nil || !ok {
		t.Fatalf("VerifyPassword valid failed: ok=%v err=%v", ok, err)
	}
	if ok, err := VerifyPassword("wrong-password", hash); err != nil || ok {
		t.Fatalf("VerifyPassword wrong should fail: ok=%v err=%v", ok, err)
	}

	mgr, err := NewManager(st, ManagerConfig{
		PasswordHash:    hash,
		SessionTTL:      time.Hour,
		AllowedOrigins:  []string{"https://signal.example.com"},
		RateLimitMax:    3,
		RateLimitWindow: time.Minute,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// Rate limit after 3 failed attempts
	for i := 0; i < 3; i++ {
		if _, _, err := mgr.Login(ctx, "1.2.3.4", "bad-pass", "", "UA"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: expected ErrInvalidCredentials, got %v", i, err)
		}
	}
	if _, _, err := mgr.Login(ctx, "1.2.3.4", "correct-horse-battery-staple", "", "UA"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited on 4th attempt, got %v", err)
	}

	// Valid login from different IP succeeds and authenticates via cookie & bearer
	token, sess, err := mgr.Login(ctx, "5.6.7.8", "correct-horse-battery-staple", "Work Laptop", "Chrome")
	if err != nil {
		t.Fatalf("valid Login: %v", err)
	}
	reqBearer := httptest.NewRequest(http.MethodGet, "/api/v1/conversations", nil)
	reqBearer.Header.Set("Authorization", "Bearer "+token)
	gotSess, err := mgr.AuthenticateRequest(reqBearer)
	if err != nil || gotSess.ID != sess.ID {
		t.Fatalf("AuthenticateRequest bearer: sess=%+v err=%v", gotSess, err)
	}

	// Revoke session -> unauthorized
	if err := st.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := mgr.AuthenticateRequest(reqBearer); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after revoke, got %v", err)
	}

	// Origin / CSRF checks
	reqGoodOrigin := httptest.NewRequest(http.MethodPost, "https://signal.example.com/api/v1/sync", nil)
	reqGoodOrigin.Header.Set("Origin", "https://signal.example.com")
	if !mgr.CheckOrigin(reqGoodOrigin) {
		t.Fatalf("expected allowed origin to pass")
	}

	reqSameHost := httptest.NewRequest(http.MethodPost, "https://my-mac.ts.net/api/v1/sync", nil)
	reqSameHost.Host = "my-mac.ts.net"
	reqSameHost.Header.Set("Origin", "https://my-mac.ts.net")
	if !mgr.CheckOrigin(reqSameHost) {
		t.Fatalf("expected same-host origin to pass")
	}

	reqEvilOrigin := httptest.NewRequest(http.MethodPost, "https://my-mac.ts.net/api/v1/sync", nil)
	reqEvilOrigin.Host = "my-mac.ts.net"
	reqEvilOrigin.Header.Set("Origin", "https://evil.attacker.com")
	if mgr.CheckOrigin(reqEvilOrigin) {
		t.Fatalf("expected cross-origin request to be rejected")
	}
}
