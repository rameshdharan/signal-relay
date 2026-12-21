package linkpreview

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signal-relay/signal-relay/internal/media"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSSRFProtection(t *testing.T) {
	f := NewFetcher(nil)
	blocked := []string{
		"http://127.0.0.1:8080/secret",
		"http://localhost:8443/api",
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.1.10/admin",
		"http://10.0.0.1/",
		"http://myhost.local/",
		"file:///etc/passwd",
		"javascript:alert(1)",
	}
	for _, raw := range blocked {
		_, err := f.Fetch(context.Background(), raw)
		if err == nil {
			t.Errorf("expected SSRF/scheme block for %q, got nil", raw)
		}
		if !errors.Is(err, ErrBlockedURL) && !errors.Is(err, ErrInvalidURL) {
			t.Errorf("unexpected error type for %q: %v", raw, err)
		}
	}
}

func TestExtractFirstURL(t *testing.T) {
	got := ExtractFirstURL("Check out https://example.com/post?id=42, it's cool!")
	if got != "https://example.com/post?id=42" {
		t.Fatalf("expected clean URL, got %q", got)
	}
	if got := ExtractFirstURL("no link here"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got := ExtractFirstURL("local http://127.0.0.1/test"); got != "" {
		t.Fatalf("expected private URL filtered out, got %q", got)
	}
}

func TestOEmbedAndOpenGraphFetchWithImageCache(t *testing.T) {
	dir := t.TempDir()
	ms, err := media.NewStore(filepath.Join(dir, "media"), filepath.Join(dir, "staging"), 5*1024*1024)
	if err != nil {
		t.Fatalf("media store: %v", err)
	}

	fakePNG := "\x89PNG\r\n\x1a\n" + strings.Repeat("A", 64)
	f := NewFetcher(ms)
	f.SetHTTPClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "https://video.example.com/watch/123":
				htmlDoc := `<!doctype html><html><head>
					<title>Fallback Title</title>
					<meta property="og:description" content="A scenic hike along the coastal ridge." />
					<meta property="og:site_name" content="TrailTube" />
					<link rel="alternate" type="application/json+oembed" href="/oembed.json?id=123" />
				</head><body>hello</body></html>`
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader(htmlDoc)),
				}, nil
			case "https://video.example.com/oembed.json?id=123":
				oe := `{
					"type": "video",
					"title": "Dipsea Ridge Sunset Hike",
					"author_name": "Elena Park",
					"provider_name": "TrailTube",
					"thumbnail_url": "https://cdn.example.com/thumb.png",
					"thumbnail_width": 640,
					"thumbnail_height": 360
				}`
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(oe)),
				}, nil
			case "https://cdn.example.com/thumb.png":
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"image/png"}},
					Body:       io.NopCloser(strings.NewReader(fakePNG)),
				}, nil
			default:
				return &http.Response{
					StatusCode: 404,
					Body:       io.NopCloser(strings.NewReader("not found")),
				}, nil
			}
		}),
	}, false)

	res, err := f.Fetch(context.Background(), "https://video.example.com/watch/123")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.Title != "Dipsea Ridge Sunset Hike" {
		t.Fatalf("expected oEmbed title, got %q", res.Title)
	}
	if res.AuthorName != "Elena Park" || res.OEmbedType != "video" || res.SiteName != "TrailTube" {
		t.Fatalf("unexpected oEmbed fields: %+v", res)
	}
	if res.Description != "A scenic hike along the coastal ridge." {
		t.Fatalf("expected OG description preserved, got %q", res.Description)
	}
	if !res.HasImage || res.ImagePath == "" {
		t.Fatalf("expected thumbnail downloaded and cached, got %+v", res)
	}
}
