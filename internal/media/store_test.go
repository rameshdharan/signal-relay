package media

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signal-relay/signal-relay/internal/store"
)

func TestMediaDedupSizeLimitSafetyAndRange(t *testing.T) {
	dir := t.TempDir()
	ms, err := NewStore(filepath.Join(dir, "media"), filepath.Join(dir, "staging"), 1024)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// 1. Content-addressed dedup
	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	s1, err := ms.SaveBytes(payload, "application/octet-stream", "a.bin")
	if err != nil {
		t.Fatalf("SaveBytes 1: %v", err)
	}
	s2, err := ms.SaveBytes(payload, "application/octet-stream", "b.bin")
	if err != nil {
		t.Fatalf("SaveBytes 2: %v", err)
	}
	if s1.SHA256 != s2.SHA256 || s1.LocalPath != s2.LocalPath {
		t.Fatalf("expected identical content-addressed path, got %+v vs %+v", s1, s2)
	}

	// 2. Max upload size enforcement on StageUpload
	oversized := bytes.Repeat([]byte("A"), 2048)
	if _, err := ms.StageUpload(bytes.NewReader(oversized), "text/plain", "big.txt"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}

	// Valid stage & promote
	up, err := ms.StageUpload(bytes.NewReader([]byte("<html><script>alert(1)</script></html>")), "text/html", "evil.html")
	if err != nil {
		t.Fatalf("StageUpload: %v", err)
	}
	promoted, _, err := ms.PromoteStaged(up.ID)
	if err != nil {
		t.Fatalf("PromoteStaged: %v", err)
	}

	// 3. MIME safety: text/html must be served with Content-Disposition: attachment + nosniff
	attHTML := store.Attachment{
		ID:          "att-html",
		ContentType: "text/html",
		Filename:    "evil.html",
		LocalPath:   promoted.LocalPath,
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/attachments/att-html", nil)
	ServeAttachment(rec, req, attHTML)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("expected attachment disposition for text/html, got %q", rec.Header().Get("Content-Disposition"))
	}

	// 4. HTTP Range serving (206 Partial Content) for inline media
	attAudio := store.Attachment{
		ID:          "att-audio",
		ContentType: "audio/mp4",
		Filename:    "voice.m4a",
		LocalPath:   s1.LocalPath,
	}
	recRange := httptest.NewRecorder()
	reqRange := httptest.NewRequest(http.MethodGet, "/api/v1/attachments/att-audio", nil)
	reqRange.Header.Set("Range", "bytes=0-9")
	ServeAttachment(recRange, reqRange, attAudio)
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", recRange.Code)
	}
	if recRange.Body.String() != "0123456789" {
		t.Fatalf("expected range body '0123456789', got %q", recRange.Body.String())
	}
	if !strings.HasPrefix(recRange.Header().Get("Content-Disposition"), "inline;") {
		t.Fatalf("expected inline disposition for audio/mp4, got %q", recRange.Header().Get("Content-Disposition"))
	}
}
