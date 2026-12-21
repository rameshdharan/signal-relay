package linkpreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/signalcli"
)

const (
	maxHTMLBytes  = 1 * 1024 * 1024 // 1 MiB
	maxImageBytes = 5 * 1024 * 1024 // 5 MiB
	cacheTTL      = 30 * time.Minute
	userAgent     = "Mozilla/5.0 (compatible; SignalRelay/1.0; +https://signalrelay.app)"
)

var (
	ErrInvalidURL = errors.New("invalid or unsupported URL")
	ErrBlockedURL = errors.New("blocked private or local network URL")
	ErrNotFound   = errors.New("preview not found")
)

type Result struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	SiteName    string `json:"site_name,omitempty"`
	AuthorName  string `json:"author_name,omitempty"`
	OEmbedType  string `json:"oembed_type,omitempty"`
	HasImage    bool   `json:"has_image"`
	ImageWidth  *int   `json:"image_width,omitempty"`
	ImageHeight *int   `json:"image_height,omitempty"`
	ImagePath   string `json:"-"`
	FetchedAt   time.Time `json:"-"`
}

type Fetcher struct {
	client     *http.Client
	media      signalcli.MediaSaver
	allowLocal bool // only set in unit tests

	mu      sync.RWMutex
	byURL   map[string]Result
	byID    map[string]Result
}

func NewFetcher(ms signalcli.MediaSaver) *Fetcher {
	f := &Fetcher{
		media: ms,
		byURL: make(map[string]Result),
		byID:  make(map[string]Result),
	}
	f.client = &http.Client{
		Timeout:   8 * time.Second,
		Transport: f.safeTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return ErrInvalidURL
			}
			return nil
		},
	}
	return f
}

// SetHTTPClient overrides the HTTP client (used in unit tests).
func (f *Fetcher) SetHTTPClient(c *http.Client, allowLocal bool) {
	f.client = c
	f.allowLocal = allowLocal
}

func (f *Fetcher) safeTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if !f.allowLocal {
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, err
				}
				for _, ip := range ips {
					if isPrivateOrLocalIP(ip.IP) {
						return nil, ErrBlockedURL
					}
				}
				if len(ips) > 0 {
					return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
				}
			}
			return dialer.DialContext(ctx, network, addr)
		},
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
}

func isPrivateOrLocalIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

var urlExtractRE = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)

// ExtractFirstURL returns the first http(s) URL found in text, trimmed of trailing punctuation.
func ExtractFirstURL(text string) string {
	m := urlExtractRE.FindString(text)
	if m == "" {
		return ""
	}
	m = strings.TrimRight(m, ".,;:!?)]}>'\"")
	if _, err := validateURL(m, false); err != nil {
		return ""
	}
	return m
}

func validateURL(raw string, allowLocal bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, ErrInvalidURL
	}
	host := strings.ToLower(u.Hostname())
	if !allowLocal {
		if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
			return nil, ErrBlockedURL
		}
		if ip := net.ParseIP(host); ip != nil && isPrivateOrLocalIP(ip) {
			return nil, ErrBlockedURL
		}
	}
	return u, nil
}

func (f *Fetcher) GetCachedByID(id string) (Result, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.byID[id]
	return r, ok
}

// Fetch resolves oEmbed + OpenGraph/HTML metadata for rawURL and caches the preview image locally.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) (Result, error) {
	parsed, err := validateURL(rawURL, f.allowLocal)
	if err != nil {
		return Result{}, err
	}
	normURL := parsed.String()

	// Check in-memory cache first
	f.mu.RLock()
	if cached, ok := f.byURL[normURL]; ok && time.Since(cached.FetchedAt) < cacheTTL {
		f.mu.RUnlock()
		return cached, nil
	}
	f.mu.RUnlock()

	res := Result{
		ID:        uuid.NewString(),
		URL:       normURL,
		SiteName:  strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www."),
		FetchedAt: time.Now(),
	}

	var imageURL string
	var oembedEndpoint string

	// 1. Check built-in oEmbed providers first (fast & reliable for YouTube, Vimeo, Spotify, etc.)
	if builtin := knownOEmbedURL(parsed); builtin != "" {
		if oe, err := f.fetchOEmbed(ctx, builtin); err == nil {
			applyOEmbed(&res, oe, &imageURL)
		}
	}

	// 2. Fetch HTML page to extract OpenGraph / Twitter / <title> and discover <link rel="alternate" type="application/json+oembed">
	if htmlMeta, discoveredOEmbed, err := f.fetchHTMLMeta(ctx, parsed); err == nil {
		if discoveredOEmbed != "" {
			oembedEndpoint = discoveredOEmbed
		}
		if res.Title == "" {
			res.Title = htmlMeta.title
		}
		if res.Description == "" {
			res.Description = htmlMeta.description
		}
		if htmlMeta.siteName != "" && (res.SiteName == "" || res.SiteName == strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www.")) {
			res.SiteName = htmlMeta.siteName
		}
		if imageURL == "" && htmlMeta.imageURL != "" {
			imageURL = resolveRelativeURL(parsed, htmlMeta.imageURL)
		}
	}

	// 3. If HTML advertised a JSON oEmbed endpoint and we haven't populated oEmbed yet, fetch it!
	if oembedEndpoint != "" && res.OEmbedType == "" {
		oembedEndpoint = resolveRelativeURL(parsed, oembedEndpoint)
		if oe, err := f.fetchOEmbed(ctx, oembedEndpoint); err == nil {
			applyOEmbed(&res, oe, &imageURL)
		}
	}

	if res.Title == "" && res.Description == "" && imageURL == "" {
		return Result{}, ErrNotFound
	}
	if res.Title == "" {
		res.Title = res.SiteName
	}

	// Truncate overly long strings cleanly
	if len(res.Title) > 200 {
		res.Title = res.Title[:197] + "..."
	}
	if len(res.Description) > 400 {
		res.Description = res.Description[:397] + "..."
	}

	// 4. Download & cache preview thumbnail locally via media.Store
	if imageURL != "" && f.media != nil {
		if imgPath, err := f.downloadImage(ctx, imageURL); err == nil && imgPath != "" {
			res.ImagePath = imgPath
			res.HasImage = true
		}
	}

	f.mu.Lock()
	f.byURL[normURL] = res
	f.byID[res.ID] = res
	f.mu.Unlock()

	return res, nil
}

type oembedResponse struct {
	Type            string `json:"type"`
	Title           string `json:"title"`
	AuthorName      string `json:"author_name"`
	ProviderName    string `json:"provider_name"`
	ThumbnailURL    string `json:"thumbnail_url"`
	ThumbnailWidth  int    `json:"thumbnail_width"`
	ThumbnailHeight int    `json:"thumbnail_height"`
	URL             string `json:"url"`
}

func applyOEmbed(res *Result, oe oembedResponse, imageURL *string) {
	if oe.Type != "" {
		res.OEmbedType = strings.ToLower(strings.TrimSpace(oe.Type))
	}
	if oe.Title != "" {
		res.Title = strings.TrimSpace(oe.Title)
	}
	if oe.AuthorName != "" {
		res.AuthorName = strings.TrimSpace(oe.AuthorName)
	}
	if oe.ProviderName != "" {
		res.SiteName = strings.TrimSpace(oe.ProviderName)
	}
	thumb := strings.TrimSpace(oe.ThumbnailURL)
	if thumb == "" && res.OEmbedType == "photo" {
		thumb = strings.TrimSpace(oe.URL)
	}
	if thumb != "" {
		*imageURL = thumb
		if oe.ThumbnailWidth > 0 {
			w := oe.ThumbnailWidth
			res.ImageWidth = &w
		}
		if oe.ThumbnailHeight > 0 {
			h := oe.ThumbnailHeight
			res.ImageHeight = &h
		}
	}
}

func knownOEmbedURL(u *url.URL) string {
	host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	encoded := url.QueryEscape(u.String())
	switch {
	case host == "youtube.com" || host == "m.youtube.com" || host == "youtu.be":
		return "https://www.youtube.com/oembed?format=json&url=" + encoded
	case host == "vimeo.com":
		return "https://vimeo.com/api/oembed.json?url=" + encoded
	case host == "open.spotify.com":
		return "https://open.spotify.com/oembed?url=" + encoded
	case host == "soundcloud.com":
		return "https://soundcloud.com/oembed?format=json&url=" + encoded
	case host == "reddit.com" || host == "old.reddit.com":
		return "https://www.reddit.com/oembed?url=" + encoded
	case host == "flickr.com" || host == "flic.kr":
		return "https://www.flickr.com/services/oembed/?format=json&url=" + encoded
	}
	return ""
}

func (f *Fetcher) fetchOEmbed(ctx context.Context, endpoint string) (oembedResponse, error) {
	if _, err := validateURL(endpoint, f.allowLocal); err != nil {
		return oembedResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return oembedResponse{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := f.client.Do(req)
	if err != nil {
		return oembedResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return oembedResponse{}, fmt.Errorf("oembed status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return oembedResponse{}, err
	}
	var oe oembedResponse
	if err := json.Unmarshal(body, &oe); err != nil {
		return oembedResponse{}, err
	}
	return oe, nil
}

type parsedHTMLMeta struct {
	title       string
	description string
	siteName    string
	imageURL    string
}

var (
	metaTagRE  = regexp.MustCompile(`(?is)<meta\s+[^>]*>`)
	linkTagRE  = regexp.MustCompile(`(?is)<link\s+[^>]*>`)
	titleTagRE = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	attrRE     = regexp.MustCompile(`(?is)([a-zA-Z0-9_:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
)

func parseTagAttrs(tag string) map[string]string {
	out := make(map[string]string)
	for _, m := range attrRE.FindAllStringSubmatch(tag, -1) {
		k := strings.ToLower(m[1])
		v := m[2]
		if v == "" && m[3] != "" {
			v = m[3]
		}
		if v == "" && m[4] != "" {
			v = m[4]
		}
		out[k] = strings.TrimSpace(html.UnescapeString(v))
	}
	return out
}

func parseHTMLMetadata(doc string) (parsedHTMLMeta, string) {
	var meta parsedHTMLMeta
	var oembedHref string

	// Limit scanning to the head (or first 128 KB) for speed
	scan := doc
	if idx := strings.Index(strings.ToLower(doc), "</head>"); idx > 0 {
		scan = doc[:idx+7]
	} else if len(scan) > 128*1024 {
		scan = scan[:128*1024]
	}

	var ogTitle, twTitle, ogDesc, twDesc, stdDesc, ogImg, twImg string
	for _, tag := range metaTagRE.FindAllString(scan, 100) {
		attrs := parseTagAttrs(tag)
		content := attrs["content"]
		if content == "" {
			continue
		}
		prop := strings.ToLower(attrs["property"])
		name := strings.ToLower(attrs["name"])
		key := prop
		if key == "" {
			key = name
		}
		switch key {
		case "og:title":
			if ogTitle == "" {
				ogTitle = content
			}
		case "twitter:title":
			if twTitle == "" {
				twTitle = content
			}
		case "og:description":
			if ogDesc == "" {
				ogDesc = content
			}
		case "twitter:description":
			if twDesc == "" {
				twDesc = content
			}
		case "description":
			if stdDesc == "" {
				stdDesc = content
			}
		case "og:site_name":
			if meta.siteName == "" {
				meta.siteName = content
			}
		case "og:image", "og:image:secure_url":
			if ogImg == "" {
				ogImg = content
			}
		case "twitter:image", "twitter:image:src":
			if twImg == "" {
				twImg = content
			}
		}
	}

	for _, tag := range linkTagRE.FindAllString(scan, 80) {
		attrs := parseTagAttrs(tag)
		if strings.EqualFold(attrs["type"], "application/json+oembed") && attrs["href"] != "" {
			oembedHref = attrs["href"]
			break
		}
	}

	var htmlTitle string
	if m := titleTagRE.FindStringSubmatch(scan); len(m) > 1 {
		htmlTitle = strings.TrimSpace(html.UnescapeString(m[1]))
	}

	meta.title = firstNonEmpty(ogTitle, twTitle, htmlTitle)
	meta.description = firstNonEmpty(ogDesc, twDesc, stdDesc)
	meta.imageURL = firstNonEmpty(ogImg, twImg)
	return meta, oembedHref
}

func (f *Fetcher) fetchHTMLMeta(ctx context.Context, target *url.URL) (parsedHTMLMeta, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return parsedHTMLMeta{}, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := f.client.Do(req)
	if err != nil {
		return parsedHTMLMeta{}, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parsedHTMLMeta{}, "", fmt.Errorf("http status %d", resp.StatusCode)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.Contains(ct, "text/html") && !strings.Contains(ct, "application/xhtml") {
		return parsedHTMLMeta{}, "", errors.New("non-html content")
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLBytes))
	if err != nil {
		return parsedHTMLMeta{}, "", err
	}
	meta, oe := parseHTMLMetadata(string(bodyBytes))
	return meta, oe, nil
}

func (f *Fetcher) downloadImage(ctx context.Context, rawImgURL string) (string, error) {
	if _, err := validateURL(rawImgURL, f.allowLocal); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawImgURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "image/*")

	resp, err := f.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("image status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxImageBytes {
		return "", errors.New("invalid preview image size")
	}
	ct := http.DetectContentType(data)
	if !strings.HasPrefix(ct, "image/") {
		return "", errors.New("not an image")
	}
	saved, err := f.media.SaveBytes(data, ct, "preview.jpg")
	if err != nil {
		return "", err
	}
	return saved.LocalPath, nil
}

func resolveRelativeURL(base *url.URL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	return base.ResolveReference(r).String()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
