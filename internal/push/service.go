package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func NewService(ctx context.Context, st *store.Store, focus FocusChecker, subject string, logger *slog.Logger) (*Service, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if subject == "" {
		subject = "mailto:admin@signalrelay.local"
	}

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

type PushPayload struct {
	Title          string `json:"title"`
	Body           string `json:"body"`
	ConversationID string `json:"conversation_id"`
	MessageID      int64  `json:"message_id"`
	Tag            string `json:"tag"`
	UnreadCount    int    `json:"unread_count"`
	Timestamp      int64  `json:"timestamp"`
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
			s.logger.Warn("web push send error", "endpoint", sub.Endpoint, "err", err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound {
			s.logger.Info("pruning expired push subscription", "endpoint", sub.Endpoint, "status", resp.StatusCode)
			_ = s.store.DeletePushSubscriptionByEndpoint(ctx, sub.Endpoint)
		} else if resp.StatusCode >= 400 {
			s.logger.Warn("web push rejected", "endpoint", sub.Endpoint, "status", resp.StatusCode)
		}
	}
}
