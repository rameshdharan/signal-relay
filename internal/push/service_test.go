package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signal-relay/signal-relay/internal/store"
)

func TestVAPIDKeyPersistence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "push.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	s1, err := NewService(ctx, st, nil, "mailto:test@example.com", nil)
	if err != nil {
		t.Fatalf("NewService 1: %v", err)
	}
	if s1.PublicKey() == "" {
		t.Fatalf("expected non-empty VAPID public key")
	}

	s2, err := NewService(ctx, st, nil, "mailto:test@example.com", nil)
	if err != nil {
		t.Fatalf("NewService 2: %v", err)
	}
	if s2.PublicKey() != s1.PublicKey() {
		t.Fatalf("expected persisted VAPID key %q, got %q", s1.PublicKey(), s2.PublicKey())
	}
}

func TestNormalizeVAPIDSubscriber(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", defaultVAPIDSubject},
		{"mailto:admin@signalrelay.local", defaultVAPIDSubject},
		{"admin@signalrelay.local", defaultVAPIDSubject},
		{"mailto:alerts@example.com", "alerts@example.com"},
		{"alerts@example.com", "alerts@example.com"},
		{"https://relay.example.com", "https://relay.example.com"},
	}
	for _, tc := range cases {
		if got := normalizeVAPIDSubscriber(tc.in); got != tc.want {
			t.Errorf("normalizeVAPIDSubscriber(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVAPIDJWTSubjectNotDoubled(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "push-jwt.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Intentionally pass legacy "mailto:admin@signalrelay.local" to verify normalization
	svc, err := NewService(ctx, st, nil, "mailto:admin@signalrelay.local", nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var capturedAuth string
	svc.SetHTTPClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			capturedAuth = req.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusCreated,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		}),
	})

	// Create valid P-256 client subscription keypair
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate p256: %v", err)
	}
	authSecret := make([]byte, 16)
	_, _ = rand.Read(authSecret)

	err = st.UpsertPushSubscription(ctx, store.PushSubscription{
		ID:       "sub-1",
		Endpoint: "https://web.push.apple.com/QTestEndpoint",
		P256DH:   base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(authSecret),
	})
	if err != nil {
		t.Fatalf("UpsertPushSubscription: %v", err)
	}

	res := svc.SendTest(ctx, "")
	if res.Sent != 1 || res.Failed != 0 {
		t.Fatalf("expected 1 sent, 0 failed, got %+v", res)
	}
	if !strings.HasPrefix(capturedAuth, "vapid t=") {
		t.Fatalf("expected vapid Authorization header, got %q", capturedAuth)
	}

	// Decode JWT payload (second dot-separated segment) and inspect `sub` claim
	tokenPart := strings.TrimPrefix(strings.Split(capturedAuth, ",")[0], "vapid t=")
	segments := strings.Split(tokenPart, ".")
	if len(segments) != 3 {
		t.Fatalf("invalid JWT format: %q", tokenPart)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		t.Fatalf("decode JWT payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		t.Fatalf("unmarshal JWT claims: %v", err)
	}
	sub, _ := claims["sub"].(string)
	if strings.Contains(sub, "mailto:mailto:") || strings.HasSuffix(sub, ".local") || sub == "" {
		t.Fatalf("invalid VAPID JWT sub claim: %q", sub)
	}
	if sub != defaultVAPIDSubject {
		t.Fatalf("expected sub %q, got %q", defaultVAPIDSubject, sub)
	}
}
