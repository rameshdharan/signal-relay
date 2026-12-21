package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/signalcli"
	"github.com/signal-relay/signal-relay/internal/store"
)

var (
	ErrTooLarge       = errors.New("attachment exceeds maximum allowed size")
	ErrStagedNotFound = errors.New("staged attachment not found")
)

type StagedUpload struct {
	ID          string    `json:"id"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	LocalPath   string    `json:"-"`
	CreatedAt   time.Time `json:"-"`
}

type Store struct {
	mediaDir   string
	stagingDir string
	maxBytes   int64

	mu     sync.RWMutex
	staged map[string]StagedUpload
}

func NewStore(mediaDir, stagingDir string, maxBytes int64) (*Store, error) {
	if err := os.MkdirAll(mediaDir, 0o700); err != nil {
		return nil, fmt.Errorf("create media dir: %w", err)
	}
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	if maxBytes <= 0 {
		maxBytes = 100 * 1024 * 1024
	}
	return &Store{
		mediaDir:   mediaDir,
		stagingDir: stagingDir,
		maxBytes:   maxBytes,
		staged:     make(map[string]StagedUpload),
	}, nil
}

func (s *Store) MaxBytes() int64 {
	return s.maxBytes
}

func (s *Store) SaveBytes(data []byte, contentTypeHint, filename string) (signalcli.SavedMedia, error) {
	return s.SaveReader(bytes.NewReader(data), contentTypeHint, filename)
}

func (s *Store) SaveReader(r io.Reader, contentTypeHint, filename string) (signalcli.SavedMedia, error) {
	tmpFile, err := os.CreateTemp(s.stagingDir, "ingest-*")
	if err != nil {
		return signalcli.SavedMedia{}, fmt.Errorf("create temp media file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	// Peek first 512 bytes for MIME sniffing if needed.
	head := make([]byte, 512)
	nHead, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return signalcli.SavedMedia{}, err
	}
	head = head[:nHead]

	hasher := sha256.New()
	mw := io.MultiWriter(tmpFile, hasher)

	var total int64
	if len(head) > 0 {
		nw, err := mw.Write(head)
		if err != nil {
			return signalcli.SavedMedia{}, err
		}
		total += int64(nw)
	}
	nw, err := io.Copy(mw, r)
	if err != nil {
		return signalcli.SavedMedia{}, err
	}
	total += nw

	if err := tmpFile.Close(); err != nil {
		return signalcli.SavedMedia{}, err
	}

	digest := hex.EncodeToString(hasher.Sum(nil))
	subDir := filepath.Join(s.mediaDir, digest[:2])
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		return signalcli.SavedMedia{}, fmt.Errorf("create media subdir: %w", err)
	}
	finalPath := filepath.Join(subDir, digest)

	// Deduplicate: if content-addressed blob already exists, remove tmp and reuse.
	if _, err := os.Stat(finalPath); err == nil {
		_ = os.Remove(tmpPath)
		cleanupTmp = false
	} else {
		if err := os.Rename(tmpPath, finalPath); err != nil {
			return signalcli.SavedMedia{}, fmt.Errorf("move media into store: %w", err)
		}
		cleanupTmp = false
	}

	ct := normalizeContentType(contentTypeHint, head, filename)
	return signalcli.SavedMedia{
		LocalPath:   finalPath,
		SHA256:      digest,
		Size:        total,
		ContentType: ct,
	}, nil
}

// StageUpload streams an outbound upload into the staging directory while enforcing maxBytes.
func (s *Store) StageUpload(r io.Reader, contentTypeHint, filename string) (StagedUpload, error) {
	id := uuid.NewString()
	safeName := sanitizeFilename(filename)
	ext := filepath.Ext(safeName)
	stagePath := filepath.Join(s.stagingDir, id+ext)

	f, err := os.OpenFile(stagePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return StagedUpload{}, fmt.Errorf("create staged file: %w", err)
	}
	cleanup := true
	defer func() {
		_ = f.Close()
		if cleanup {
			_ = os.Remove(stagePath)
		}
	}()

	limited := io.LimitReader(r, s.maxBytes+1)
	head := make([]byte, 512)
	nHead, err := io.ReadFull(limited, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return StagedUpload{}, err
	}
	head = head[:nHead]

	var total int64
	if len(head) > 0 {
		nw, err := f.Write(head)
		if err != nil {
			return StagedUpload{}, err
		}
		total += int64(nw)
	}
	nw, err := io.Copy(f, limited)
	if err != nil {
		return StagedUpload{}, err
	}
	total += nw

	if total > s.maxBytes {
		return StagedUpload{}, ErrTooLarge
	}
	if err := f.Close(); err != nil {
		return StagedUpload{}, err
	}
	cleanup = false

	ct := normalizeContentType(contentTypeHint, head, safeName)
	up := StagedUpload{
		ID:          id,
		Filename:    safeName,
		ContentType: ct,
		Size:        total,
		LocalPath:   stagePath,
		CreatedAt:   time.Now(),
	}

	s.mu.Lock()
	s.staged[id] = up
	s.mu.Unlock()
	return up, nil
}

func (s *Store) GetStaged(id string) (StagedUpload, error) {
	s.mu.RLock()
	up, ok := s.staged[id]
	s.mu.RUnlock()
	if !ok {
		return StagedUpload{}, ErrStagedNotFound
	}
	return up, nil
}

// PromoteStaged copies a staged upload into the content-addressed media store and removes the staged copy.
func (s *Store) PromoteStaged(id string) (signalcli.SavedMedia, StagedUpload, error) {
	s.mu.Lock()
	up, ok := s.staged[id]
	if ok {
		delete(s.staged, id)
	}
	s.mu.Unlock()
	if !ok {
		return signalcli.SavedMedia{}, StagedUpload{}, ErrStagedNotFound
	}
	defer func() { _ = os.Remove(up.LocalPath) }()

	f, err := os.Open(up.LocalPath)
	if err != nil {
		return signalcli.SavedMedia{}, StagedUpload{}, err
	}
	defer f.Close()

	saved, err := s.SaveReader(f, up.ContentType, up.Filename)
	if err != nil {
		return signalcli.SavedMedia{}, StagedUpload{}, err
	}
	return saved, up, nil
}

func (s *Store) CleanupStaged(maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, up := range s.staged {
		if up.CreatedAt.Before(cutoff) {
			_ = os.Remove(up.LocalPath)
			delete(s.staged, id)
		}
	}
}

var safeInlineMIME = map[string]bool{
	"image/jpeg":      true,
	"image/png":       true,
	"image/gif":       true,
	"image/webp":      true,
	"image/avif":      true,
	"video/mp4":       true,
	"video/webm":      true,
	"video/quicktime": true,
	"audio/mpeg":      true,
	"audio/mp4":       true,
	"audio/aac":       true,
	"audio/ogg":       true,
	"audio/webm":      true,
	"audio/wav":       true,
	"audio/x-m4a":     true,
	"application/pdf": true,
}

// ServeAttachment streams an attachment with HTTP Range support and safe MIME / Content-Disposition headers.
func ServeAttachment(w http.ResponseWriter, r *http.Request, att store.Attachment) {
	f, err := os.Open(att.LocalPath)
	if err != nil {
		http.Error(w, "attachment file not found", http.StatusNotFound)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "attachment stat failed", http.StatusInternalServerError)
		return
	}

	mediaType, _, err := mime.ParseMediaType(att.ContentType)
	if err != nil || mediaType == "" {
		mediaType = "application/octet-stream"
	}
	mediaType = strings.ToLower(mediaType)

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("Content-Type", mediaType)

	filename := sanitizeFilename(att.Filename)
	if filename == "" {
		filename = att.ID
	}

	forceDownload := r.URL.Query().Get("download") == "1" || !safeInlineMIME[mediaType]
	if forceDownload {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	} else {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": filename}))
	}

	http.ServeContent(w, r, filename, info.ModTime(), f)
}

// ServeAvatar streams an avatar image file with safe image Content-Type detection and private caching.
func ServeAvatar(w http.ResponseWriter, r *http.Request, localPath string) {
	if localPath == "" {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(localPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "avatar stat failed", http.StatusInternalServerError)
		return
	}

	head := make([]byte, 512)
	n, _ := f.Read(head)
	_, _ = f.Seek(0, io.SeekStart)

	ct := http.DetectContentType(head[:n])
	if !strings.HasPrefix(ct, "image/") {
		ct = "image/jpeg"
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, "avatar", info.ModTime(), f)
}

func normalizeContentType(hint string, head []byte, filename string) string {
	if hint != "" {
		if mt, _, err := mime.ParseMediaType(hint); err == nil && mt != "" && mt != "application/octet-stream" {
			return strings.ToLower(mt)
		}
	}
	if len(head) > 0 {
		detected := http.DetectContentType(head)
		if mt, _, err := mime.ParseMediaType(detected); err == nil && mt != "" && mt != "application/octet-stream" {
			return strings.ToLower(mt)
		}
	}
	if ext := filepath.Ext(filename); ext != "" {
		if byExt := mime.TypeByExtension(ext); byExt != "" {
			if mt, _, err := mime.ParseMediaType(byExt); err == nil && mt != "" {
				return strings.ToLower(mt)
			}
		}
	}
	return "application/octet-stream"
}

func sanitizeFilename(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || name == ".." {
		return "attachment"
	}
	return strings.Map(func(r rune) rune {
		if r < 32 || r == '/' || r == '\\' || r == '"' {
			return '_'
		}
		return r
	}, name)
}
