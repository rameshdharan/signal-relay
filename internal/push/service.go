package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/signal-relay/signal-relay/internal/store"
)

const (
	metaVAPIDPublicKey  = "vapid_public_key"
	metaVAPIDPrivateKey = "vapid_private_key"
	defaultVAPIDSubject = "https://signalrelay.app"
)

type FocusChecker interface {
	IsConversationFocusedBySession(sessionID, convID string) bool
}

type Service struct {
	store        *store.Store
	focus        FocusChecker
	subject      string
	vapidPublic  string
	vapidPrivate string
	httpClient   *http.Client
	logger       *slog.Logger
}

// normalizeVAPIDSubscriber ensures the value passed as webpush.Options.Subscriber
// produces a valid RFC 8292 `sub` claim accepted by Apple APNs, Google FCM, and Mozilla Autopush.
//
// Note: github.com/SherClockHolmes/webpush-go automatically prepends "mailto:" to any Subscriber
// that does not start with "https:". Passing "mailto:foo@bar.com" causes webpush-go to emit
// "mailto:mailto:foo@bar.com", which APNs and FCM reject with 400 Bad Request.
// APNs also rejects ".local" domains.
func normalizeVAPIDSubscriber(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return defaultVAPIDSubject
	}
	if strings.HasPrefix(s, "https://") {
		if strings.HasSuffix(strings.ToLower(s), ".local") {
			return defaultVAPIDSubject
		}
		return s
	}
	// Strip leading mailto: so webpush-go prepends it exactly once.
	email := strings.TrimPrefix(s, "mailto:")
	email = strings.TrimSpace(email)
	if email == "" || !strings.Contains(email, "@") || strings.HasSuffix(strings.ToLower(email), ".local") {
		return defaultVAPIDSubject
	}
	return email
}

func NewService(ctx context.Context, st *store.Store, focus FocusChecker, subject string, logger *slog.Logger) (*Service, error) {
	if logger == nil {
		logger = slog.Default()
	}
	subject = normalizeVAPIDSubscriber(subject)

	pub, errPub := st.GetMeta(ctx, metaVAPIDPublicKey)
	priv, errPriv := st.GetMeta(ctx, metaVAPIDPrivateKey)
	if errors.Is(errPub, store.ErrNotFound) || errors.Is(errPriv, store.ErrNotFound) || pub == "" || priv == "" {
		priv, pub, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return nil, fmt.Errorf("generate VAPID keys: %w", err)
		}
		if err := st.SetMeta(ctx, metaVAPIDPublicKey, pub); err != nil {
			return nil, fmt.Errorf("save VAPID public key: %w", err)
		}
		if err := st.SetMeta(ctx, metaVAPIDPrivateKey, priv); err != nil {
			return nil, fmt.Errorf("save VAPID private key: %w", err)
		}
		logger.Info("generated new VAPID keypair for Web Push")
		return &Service{
			store:        st,
			focus:        focus,
			subject:      subject,
			vapidPublic:  pub,
			vapidPrivate: priv,
			httpClient:   &http.Client{Timeout: 15 * time.Second},
			logger:       logger,
		}, nil
	}
	if errPub != nil {
		return nil, errPub
	}
	if errPriv != nil {
		return nil, errPriv
	}

	return &Service{
		store:        st,
		focus:        focus,
		subject:      subject,
		vapidPublic:  pub,
		vapidPrivate: priv,
		httpClient:   &http.Client{Timeout: 15 * time.Second},
		logger:       logger,
	}, nil
}

func (s *Service) PublicKey() string {
	return s.vapidPublic
}

func (s *Service) SetHTTPClient(c *http.Client) {
	if c != nil {
		s.httpClient = c
	}
}

type PushPayload struct {
	Title          string `json:"title"`
	Body           string `json:"body"`
	ConversationID string `json:"conversation_id"`
	MessageID      int64  `json:"message_id"`
	Tag            string `json:"tag"`
	UnreadCount    int    `json:"unread_count"`
	Timestamp      int64  `json:"timestamp"`
}

type TestResult struct {
	Sent   int      `json:"sent"`
	Failed int      `json:"failed"`
	Errors []string `json:"errors,omitempty"`
}

// SendTest sends an immediate test Web Push notification to all subscriptions (or just matching sessionID if provided).
func (s *Service) SendTest(ctx context.Context, sessionID string) TestResult {
	subs, err := s.store.ListPushSubscriptions(ctx)
	if err != nil {
		return TestResult{Failed: 1, Errors: []string{err.Error()}}
	}

	var targets []store.PushSubscription
	for _, sub := range subs {
		if sessionID == "" || sub.SessionID == sessionID {
			targets = append(targets, sub)
		}
	}
	if len(targets) == 0 && len(subs) > 0 {
		targets = subs
	}
	if len(targets) == 0 {
		return TestResult{Failed: 1, Errors: []string{"no push subscriptions registered on server"}}
	}

	payload := PushPayload{
		Title:     "SignalRelay",
		Body:      "Push notifications are working!",
		Tag:       "signal-relay-test",
		Timestamp: time.Now().UnixMilli(),
	}
	encoded, _ := json.Marshal(payload)

	var res TestResult
	for _, sub := range targets {
		if err := s.sendOne(ctx, sub, encoded); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, err.Error())
		} else {
			res.Sent++
		}
	}
	return res
}

func (s *Service) NotifyIncomingMessage(ctx context.Context, conv store.Conversation, msg store.Message) {
	if conv.Muted || msg.IsOutgoing {
		return
	}
	subs, err := s.store.ListPushSubscriptions(ctx)
	if err != nil || len(subs) == 0 {
		return
	}

	title := conv.Title
	if title == "" {
		title = msg.SenderName
	}
	if title == "" {
		title = "SignalRelay"
	}

	body := strings.TrimSpace(msg.Body)
	if body == "" && len(msg.Attachments) > 0 {
		att := msg.Attachments[0]
		switch {
		case att.VoiceNote:
			body = "Voice message"
		case strings.HasPrefix(att.ContentType, "image/"):
			body = "Photo"
		case strings.HasPrefix(att.ContentType, "video/"):
			body = "Video"
		default:
			body = "Attachment"
		}
	}
	if conv.Type == "group" && msg.SenderName != "" {
		body = msg.SenderName + ": " + body
	}
	if len(body) > 180 {
		body = body[:177] + "..."
	}

	for _, sub := range subs {
		if s.focus != nil && sub.SessionID != "" && s.focus.IsConversationFocusedBySession(sub.SessionID, conv.ID) {
			continue
		}

		payload := PushPayload{
			Title:          title,
			Body:           body,
			ConversationID: conv.ID,
			MessageID:      msg.ID,
			Tag:            conv.ID,
			UnreadCount:    conv.UnreadCount,
			Timestamp:      msg.SignalTimestamp,
		}
		if sub.HidePreview {
			payload.Title = "SignalRelay"
			payload.Body = "New message"
		}

		encoded, err := json.Marshal(payload)
		if err != nil {
			continue
		}

		if err := s.sendOne(ctx, sub, encoded); err != nil {
			s.logger.Warn("web push delivery failed", "endpoint", sub.Endpoint, "err", err)
		}
	}
}

func (s *Service) sendOne(ctx context.Context, sub store.PushSubscription, encoded []byte) error {
	wpSub := &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: webpush.Keys{
			P256dh: sub.P256DH,
			Auth:   sub.Auth,
		},
	}

	resp, err := webpush.SendNotificationWithContext(ctx, encoded, wpSub, &webpush.Options{
		HTTPClient:      s.httpClient,
		Subscriber:      s.subject,
		VAPIDPublicKey:  s.vapidPublic,
		VAPIDPrivateKey: s.vapidPrivate,
		TTL:             86400,
		Urgency:         webpush.UrgencyHigh,
	})
	if err != nil {
		return fmt.Errorf("send push: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound {
		s.logger.Info("pruning expired push subscription", "endpoint", sub.Endpoint, "status", resp.StatusCode)
		_ = s.store.DeletePushSubscriptionByEndpoint(ctx, sub.Endpoint)
		return fmt.Errorf("subscription expired (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("push service rejected request (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	s.logger.Debug("web push delivered", "endpoint", sub.Endpoint, "status", resp.StatusCode)
	return nil
}
