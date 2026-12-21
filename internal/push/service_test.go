package push

import (
	"context"
	"path/filepath"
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
