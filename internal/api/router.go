package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/auth"
	"github.com/signal-relay/signal-relay/internal/linkpreview"
	"github.com/signal-relay/signal-relay/internal/media"
	"github.com/signal-relay/signal-relay/internal/push"
	"github.com/signal-relay/signal-relay/internal/realtime"
	"github.com/signal-relay/signal-relay/internal/signalcli"
	"github.com/signal-relay/signal-relay/internal/store"
)

type ServerDeps struct {
	Store      *store.Store
	Auth       *auth.Manager
	Media      *media.Store
	Hub        *realtime.Hub
	Push       *push.Service
	RPC        signalcli.RPC
	Ingestor   *signalcli.Ingestor
	Previews   *linkpreview.Fetcher
	DeviceName string
	Logger     *slog.Logger
}

type Server struct {
	deps ServerDeps
	mux  *http.ServeMux
}

func NewServer(deps ServerDeps) *Server {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.DeviceName == "" {
		deps.DeviceName = "SignalRelay"
	}
	s := &Server{
		deps: deps,
		mux:  http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.mux)
}

func (s *Server) registerRoutes() {
	// Unauthenticated
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.requireOrigin(s.handleLogin))

	// Auth & Sessions
	s.mux.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleMe))
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.requireOrigin(s.requireAuth(s.handleLogout)))
	s.mux.HandleFunc("GET /api/v1/auth/sessions", s.requireAuth(s.handleListSessions))
	s.mux.HandleFunc("DELETE /api/v1/auth/sessions/{id}", s.requireOrigin(s.requireAuth(s.handleDeleteSession)))

	// Setup & Sync
	s.mux.HandleFunc("GET /api/v1/setup/status", s.requireAuth(s.handleSetupStatus))
	s.mux.HandleFunc("POST /api/v1/setup/link/start", s.requireOrigin(s.requireAuth(s.handleLinkStart)))
	s.mux.HandleFunc("POST /api/v1/setup/link/finish", s.requireOrigin(s.requireAuth(s.handleLinkFinish)))
	s.mux.HandleFunc("POST /api/v1/sync", s.requireOrigin(s.requireAuth(s.handleSync)))

	// Conversations & Messages
	s.mux.HandleFunc("GET /api/v1/conversations", s.requireAuth(s.handleListConversations))
	s.mux.HandleFunc("POST /api/v1/conversations", s.requireOrigin(s.requireAuth(s.handleCreateConversation)))
	s.mux.HandleFunc("GET /api/v1/conversations/{id}/members", s.requireAuth(s.handleListConversationMembers))
	s.mux.HandleFunc("GET /api/v1/conversations/{id}/messages", s.requireAuth(s.handleListMessages))
	s.mux.HandleFunc("POST /api/v1/conversations/{id}/messages", s.requireOrigin(s.requireAuth(s.handleSendMessage)))
	s.mux.HandleFunc("POST /api/v1/conversations/{id}/read", s.requireOrigin(s.requireAuth(s.handleMarkRead)))
	s.mux.HandleFunc("POST /api/v1/conversations/{id}/typing", s.requireOrigin(s.requireAuth(s.handleSendTyping)))

	// Message actions
	s.mux.HandleFunc("POST /api/v1/messages/{id}/reactions", s.requireOrigin(s.requireAuth(s.handleSendReaction)))
	s.mux.HandleFunc("POST /api/v1/messages/{id}/expand-preview", s.requireOrigin(s.requireAuth(s.handleExpandMessagePreview)))
	s.mux.HandleFunc("PATCH /api/v1/messages/{id}", s.requireOrigin(s.requireAuth(s.handleEditMessage)))
	s.mux.HandleFunc("DELETE /api/v1/messages/{id}", s.requireOrigin(s.requireAuth(s.handleDeleteMessage)))

	// Link Previews / oEmbed
	s.mux.HandleFunc("POST /api/v1/link-preview", s.requireOrigin(s.requireAuth(s.handleFetchLinkPreview)))
	s.mux.HandleFunc("GET /api/v1/link-preview/staged/{id}/image", s.requireAuth(s.handleGetStagedPreviewImage))
	s.mux.HandleFunc("GET /api/v1/previews/{id}/image", s.requireAuth(s.handleGetPreviewImage))

	// Attachments & Avatars
	s.mux.HandleFunc("POST /api/v1/attachments/upload", s.requireOrigin(s.requireAuth(s.handleUploadAttachment)))
	s.mux.HandleFunc("GET /api/v1/attachments/{id}", s.requireAuth(s.handleGetAttachment))
	s.mux.HandleFunc("GET /api/v1/avatars/conversations/{id}", s.requireAuth(s.handleGetConversationAvatar))
	s.mux.HandleFunc("GET /api/v1/avatars/contacts/{id}", s.requireAuth(s.handleGetContactAvatar))

	// Contacts & Event Catch-up
	s.mux.HandleFunc("GET /api/v1/contacts", s.requireAuth(s.handleListContacts))
	s.mux.HandleFunc("GET /api/v1/events", s.requireAuth(s.handleEvents))

	// Web Push
	s.mux.HandleFunc("GET /api/v1/push/vapid-key", s.requireAuth(s.handleVAPIDKey))
	s.mux.HandleFunc("POST /api/v1/push/subscribe", s.requireOrigin(s.requireAuth(s.handlePushSubscribe)))
	s.mux.HandleFunc("DELETE /api/v1/push/subscribe", s.requireOrigin(s.requireAuth(s.handlePushUnsubscribe)))
	s.mux.HandleFunc("POST /api/v1/push/test", s.requireOrigin(s.requireAuth(s.handlePushTest)))

	// WebSocket
	s.mux.HandleFunc("GET /api/v1/ws", s.requireOrigin(s.requireAuth(s.handleWS)))

	// Embedded PWA static assets & SPA fallback
	s.mux.Handle("/", newSPAHandler())
}

// --- Middleware ---

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.deps.Auth.CheckOrigin(r) {
			writeError(w, http.StatusForbidden, "origin not allowed")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.deps.Auth.AuthenticateRequest(r)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next(w, r.WithContext(auth.WithSession(r.Context(), sess)))
	}
}

// --- Handlers ---

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	daemonConnected := s.deps.RPC != nil && s.deps.RPC.IsConnected()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"daemon_connected": daemonConnected,
		"password_set":     s.deps.Auth.HasPassword(),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password     string `json:"password"`
		Label        string `json:"label"`
		IncludeToken bool   `json:"include_token"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	clientIP := s.deps.Auth.ClientIP(r)
	token, sess, err := s.deps.Auth.Login(r.Context(), clientIP, body.Password, body.Label, r.UserAgent())
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			writeError(w, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, auth.ErrNoPasswordSet):
			writeError(w, http.StatusServiceUnavailable, err.Error())
		default:
			writeError(w, http.StatusUnauthorized, "invalid password")
		}
		return
	}

	s.deps.Auth.SetSessionCookie(w, token, sess.ExpiresAt)
	resp := map[string]any{
		"session": sess,
	}
	if body.IncludeToken {
		resp["token"] = token
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, _ := auth.SessionFromContext(r.Context())
	daemonConnected := s.deps.RPC != nil && s.deps.RPC.IsConnected()
	account := s.currentAccount(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"session":          sess,
		"daemon_connected": daemonConnected,
		"linked":           account != "",
		"account":          account,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	sess, ok := auth.SessionFromContext(r.Context())
	if ok {
		_ = s.deps.Store.DeleteSession(r.Context(), sess.ID)
	}
	s.deps.Auth.ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	cur, _ := auth.SessionFromContext(r.Context())
	sessions, err := s.deps.Store.ListSessions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current_session_id": cur.ID,
		"sessions":           sessions,
	})
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing session id")
		return
	}
	if err := s.deps.Store.DeleteSession(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	connected := s.deps.RPC != nil && s.deps.RPC.IsConnected()
	account := s.currentAccount(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"daemon_connected": connected,
		"linked":           account != "",
		"account":          account,
		"device_name":      s.deps.DeviceName,
	})
}

func (s *Server) handleLinkStart(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.deps.RPC.StartLink(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("startLink failed: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_link_uri": res.DeviceLinkURI,
	})
}

func (s *Server) handleLinkFinish(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}
	var body struct {
		DeviceLinkURI string `json:"device_link_uri"`
		DeviceName    string `json:"device_name"`
	}
	if err := decodeJSON(r, &body); err != nil || body.DeviceLinkURI == "" {
		writeError(w, http.StatusBadRequest, "device_link_uri is required")
		return
	}
	devName := strings.TrimSpace(body.DeviceName)
	if devName == "" {
		devName = s.deps.DeviceName
	}

	// finishLink blocks until the user scans the QR code on their phone (up to 2 minutes).
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res, err := s.deps.RPC.FinishLink(ctx, body.DeviceLinkURI, devName)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("finishLink failed: %v", err))
		return
	}
	if res.Number != "" {
		_ = s.deps.Store.SetMeta(r.Context(), "linked_account", res.Number)
	}
	if s.deps.Ingestor != nil {
		go func() {
			sctx, scancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer scancel()
			if err := s.deps.Ingestor.SyncContactsAndGroups(sctx); err != nil {
				s.deps.Logger.Warn("post-link sync failed", "err", err)
			}
		}()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"linked":  true,
		"account": res.Number,
	})
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	if s.deps.Ingestor == nil || s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.deps.Ingestor.SyncContactsAndGroups(ctx); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("sync failed: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	includeArchived := r.URL.Query().Get("archived") == "1" || r.URL.Query().Get("archived") == "true"
	convs, err := s.deps.Store.ListConversations(r.Context(), q, includeArchived)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": convs})
}

func (s *Server) handleCreateConversation(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PhoneNumber string `json:"phone_number"`
		ContactID   string `json:"contact_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.PhoneNumber = strings.TrimSpace(body.PhoneNumber)
	body.ContactID = strings.TrimSpace(body.ContactID)
	if body.PhoneNumber == "" && body.ContactID == "" {
		writeError(w, http.StatusBadRequest, "phone_number or contact_id is required")
		return
	}

	var contact store.Contact
	var err error
	if body.ContactID != "" {
		contact, err = s.deps.Store.GetContact(r.Context(), body.ContactID)
		if err != nil {
			writeError(w, http.StatusNotFound, "contact not found")
			return
		}
	} else {
		contact, err = s.deps.Store.GetContact(r.Context(), body.PhoneNumber)
		if errors.Is(err, store.ErrNotFound) {
			contact, err = s.deps.Store.UpsertContact(r.Context(), store.Contact{
				PhoneNumber: body.PhoneNumber,
			})
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	convType := "direct"
	title := contact.DisplayName()
	if contact.IsSelf {
		convType = "note_to_self"
		title = "Note to Self"
	}

	conv, err := s.deps.Store.UpsertConversation(r.Context(), store.Conversation{
		ID:    contact.ID,
		Type:  convType,
		Title: title,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "conversation.updated", conv)
	}
	writeJSON(w, http.StatusOK, conv)
}

func (s *Server) handleListConversationMembers(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if convID == "" {
		writeError(w, http.StatusBadRequest, "missing conversation id")
		return
	}
	members, err := s.deps.Store.ListGroupMembers(r.Context(), convID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if convID == "" {
		writeError(w, http.StatusBadRequest, "missing conversation id")
		return
	}
	var beforeTS int64
	if raw := r.URL.Query().Get("before_ts"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			beforeTS = v
		}
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v <= 200 {
			limit = v
		}
	}

	msgs, hasMore, err := s.deps.Store.ListMessages(r.Context(), convID, beforeTS, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": msgs,
		"has_more": hasMore,
	})
}

func (s *Server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}

	convID := r.PathValue("id")
	conv, err := s.deps.Store.GetConversation(r.Context(), convID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "conversation not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	type mentionReq struct {
		Start     int    `json:"start"`
		Length    int    `json:"length"`
		Recipient string `json:"recipient"`
	}
	type previewReq struct {
		StagedID    string `json:"staged_id"`
		URL         string `json:"url"`
		Title       string `json:"title"`
		Description string `json:"description"`
		SiteName    string `json:"site_name"`
		AuthorName  string `json:"author_name"`
		OEmbedType  string `json:"oembed_type"`
	}
	var body struct {
		Body           string       `json:"body"`
		AttachmentIDs  []string     `json:"attachment_ids"`
		QuoteTimestamp int64        `json:"quote_timestamp"`
		QuoteAuthorID  string       `json:"quote_author_id"`
		QuoteBody      string       `json:"quote_body"`
		VoiceNote      bool         `json:"voice_note"`
		ClientID       string       `json:"client_id"`
		Mentions       []mentionReq `json:"mentions"`
		Preview        *previewReq  `json:"preview"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.Body = strings.TrimSpace(body.Body)
	if body.Body == "" && len(body.AttachmentIDs) == 0 {
		writeError(w, http.StatusBadRequest, "message body or attachments required")
		return
	}

	// Resolve staged attachments to local paths for signal-cli
	type promotedAtt struct {
		staged media.StagedUpload
		saved  signalcli.SavedMedia
	}
	promoted := make([]promotedAtt, 0, len(body.AttachmentIDs))
	attPaths := make([]string, 0, len(body.AttachmentIDs))
	for _, aid := range body.AttachmentIDs {
		saved, staged, err := s.deps.Media.PromoteStaged(aid)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid attachment_id %q: %v", aid, err))
			return
		}
		promoted = append(promoted, promotedAtt{staged: staged, saved: saved})
		attPaths = append(attPaths, saved.LocalPath)
	}

	sendParams := signalcli.SendParams{
		Message:     body.Body,
		Attachments: attPaths,
		VoiceNote:   body.VoiceNote,
	}
	switch conv.Type {
	case "group":
		sendParams.GroupID = conv.ID
	case "note_to_self":
		sendParams.NoteToSelf = true
	default:
		target := conv.PeerPhone
		if target == "" {
			target = conv.PeerUUID
		}
		if target == "" {
			target = conv.ID
		}
		sendParams.Recipients = []string{target}
	}

	if conv.Type == "group" && len(body.Mentions) > 0 {
		mentions := make([]string, 0, len(body.Mentions))
		for _, m := range body.Mentions {
			if m.Start < 0 || m.Length <= 0 || strings.TrimSpace(m.Recipient) == "" {
				continue
			}
			recipient := strings.TrimSpace(m.Recipient)
			if c, err := s.deps.Store.GetContact(r.Context(), recipient); err == nil {
				if c.PhoneNumber != "" {
					recipient = c.PhoneNumber
				} else if c.UUID != "" {
					recipient = c.UUID
				}
			}
			mentions = append(mentions, fmt.Sprintf("%d:%d:%s", m.Start, m.Length, recipient))
		}
		sendParams.Mentions = mentions
	}

	var resolvedPreview *store.LinkPreview
	if body.Preview != nil && body.Preview.URL != "" {
		pv := store.LinkPreview{
			ID:          uuid.NewString(),
			URL:         strings.TrimSpace(body.Preview.URL),
			Title:       strings.TrimSpace(body.Preview.Title),
			Description: strings.TrimSpace(body.Preview.Description),
			SiteName:    strings.TrimSpace(body.Preview.SiteName),
			AuthorName:  strings.TrimSpace(body.Preview.AuthorName),
			OEmbedType:  strings.TrimSpace(body.Preview.OEmbedType),
		}
		if body.Preview.StagedID != "" && s.deps.Previews != nil {
			if cached, ok := s.deps.Previews.GetCachedByID(body.Preview.StagedID); ok {
				pv.ImagePath = cached.ImagePath
				pv.ImageWidth = cached.ImageWidth
				pv.ImageHeight = cached.ImageHeight
				if pv.Title == "" {
					pv.Title = cached.Title
				}
				if pv.Description == "" {
					pv.Description = cached.Description
				}
				if pv.SiteName == "" {
					pv.SiteName = cached.SiteName
				}
				if pv.AuthorName == "" {
					pv.AuthorName = cached.AuthorName
				}
				if pv.OEmbedType == "" {
					pv.OEmbedType = cached.OEmbedType
				}
			}
		}
		// signal-cli requires previewUrl to appear inside message body and previewTitle to be non-empty
		if strings.Contains(body.Body, pv.URL) && pv.Title != "" {
			sendParams.PreviewURL = pv.URL
			sendParams.PreviewTitle = pv.Title
			sendParams.PreviewDescription = pv.Description
			sendParams.PreviewImage = pv.ImagePath
		}
		resolvedPreview = &pv
	}

	if body.QuoteTimestamp > 0 {
		sendParams.QuoteTimestamp = body.QuoteTimestamp
		sendParams.QuoteMessage = body.QuoteBody
		quoteAuthor := body.QuoteAuthorID
		if c, err := s.deps.Store.GetContact(r.Context(), quoteAuthor); err == nil {
			if c.PhoneNumber != "" {
				quoteAuthor = c.PhoneNumber
			} else if c.UUID != "" {
				quoteAuthor = c.UUID
			}
		}
		sendParams.QuoteAuthor = quoteAuthor
	}

	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	res, err := s.deps.RPC.Send(ctx, sendParams)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("signal send failed: %v", err))
		return
	}

	ts := res.Timestamp
	if ts == 0 {
		ts = time.Now().UnixMilli()
	}

	senderID := s.selfSenderID(r.Context())
	msg := store.Message{
		ConversationID:  conv.ID,
		SignalTimestamp: ts,
		SenderID:        senderID,
		IsOutgoing:      true,
		Body:            body.Body,
		DeliveryStatus:  "sent",
		ClientID:        body.ClientID,
		CreatedAt:       ts,
	}
	if body.QuoteTimestamp > 0 {
		qts := body.QuoteTimestamp
		msg.QuoteTimestamp = &qts
		msg.QuoteAuthorID = body.QuoteAuthorID
		msg.QuoteBody = body.QuoteBody
	}

	persisted, _, err := s.deps.Store.UpsertMessage(r.Context(), msg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	for _, p := range promoted {
		_ = s.deps.Store.AddAttachment(r.Context(), store.Attachment{
			ID:          uuid.NewString(),
			MessageID:   persisted.ID,
			ContentType: p.saved.ContentType,
			Filename:    p.staged.Filename,
			Size:        p.saved.Size,
			VoiceNote:   body.VoiceNote,
			LocalPath:   p.saved.LocalPath,
			SHA256:      p.saved.SHA256,
			CreatedAt:   ts,
		})
	}
	if resolvedPreview != nil {
		resolvedPreview.MessageID = persisted.ID
		resolvedPreview.CreatedAt = ts
		_ = s.deps.Store.AddLinkPreview(r.Context(), *resolvedPreview)
	}
	if refreshed, err := s.deps.Store.GetMessage(r.Context(), persisted.ID); err == nil {
		persisted = refreshed
	}
	updatedConv, _ := s.deps.Store.GetConversation(r.Context(), conv.ID)

	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "message.created", persisted)
		_ = s.deps.Hub.Publish(r.Context(), "conversation.updated", updatedConv)
	}

	writeJSON(w, http.StatusOK, persisted)
}

func (s *Server) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	var body struct {
		UpToTS int64 `json:"up_to_ts"`
	}
	_ = decodeJSON(r, &body)

	receipts, err := s.deps.Store.MarkConversationRead(r.Context(), convID, body.UpToTS)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "conversation not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "conversation.read", map[string]any{
			"conversation_id": convID,
			"unread_count":    0,
		})
	}

	// Emit read receipts asynchronously via signal-cli
	if s.deps.RPC != nil && s.deps.RPC.IsConnected() && len(receipts) > 0 {
		go func() {
			rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			for _, item := range receipts {
				if len(item.Timestamps) == 0 {
					continue
				}
				recipient := item.SenderID
				if c, err := s.deps.Store.GetContact(rctx, item.SenderID); err == nil {
					if c.PhoneNumber != "" {
						recipient = c.PhoneNumber
					} else if c.UUID != "" {
						recipient = c.UUID
					}
				}
				_ = s.deps.RPC.SendReceipt(rctx, signalcli.ReceiptParams{
					Recipient:        recipient,
					TargetTimestamps: item.Timestamps,
					Type:             "read",
				})
			}
		}()
	}

	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleSendTyping(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored"})
		return
	}
	convID := r.PathValue("id")
	conv, err := s.deps.Store.GetConversation(r.Context(), convID)
	if err != nil {
		writeError(w, http.StatusNotFound, "conversation not found")
		return
	}
	var body struct {
		Action string `json:"action"` // "started" | "stopped"
	}
	_ = decodeJSON(r, &body)
	stop := strings.EqualFold(body.Action, "stopped") || strings.EqualFold(body.Action, "stop")

	params := signalcli.TypingParams{Stop: stop}
	switch conv.Type {
	case "group":
		params.GroupID = conv.ID
	case "note_to_self":
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	default:
		target := conv.PeerPhone
		if target == "" {
			target = conv.PeerUUID
		}
		if target == "" {
			target = conv.ID
		}
		params.Recipients = []string{target}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_ = s.deps.RPC.SendTyping(ctx, params)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleSendReaction(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}
	msgID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid message id")
		return
	}
	msg, err := s.deps.Store.GetMessage(r.Context(), msgID)
	if err != nil {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	conv, err := s.deps.Store.GetConversation(r.Context(), msg.ConversationID)
	if err != nil {
		writeError(w, http.StatusNotFound, "conversation not found")
		return
	}

	var body struct {
		Emoji  string `json:"emoji"`
		Remove bool   `json:"remove"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Emoji == "" {
		writeError(w, http.StatusBadRequest, "emoji is required")
		return
	}

	targetAuthor := msg.SenderID
	if c, err := s.deps.Store.GetContact(r.Context(), msg.SenderID); err == nil {
		if c.PhoneNumber != "" {
			targetAuthor = c.PhoneNumber
		} else if c.UUID != "" {
			targetAuthor = c.UUID
		}
	}

	params := signalcli.ReactionParams{
		Emoji:           body.Emoji,
		TargetAuthor:    targetAuthor,
		TargetTimestamp: msg.SignalTimestamp,
		Remove:          body.Remove,
	}
	switch conv.Type {
	case "group":
		params.GroupID = conv.ID
	case "note_to_self":
		params.NoteToSelf = true
	default:
		target := conv.PeerPhone
		if target == "" {
			target = conv.PeerUUID
		}
		if target == "" {
			target = conv.ID
		}
		params.Recipients = []string{target}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.deps.RPC.SendReaction(ctx, params); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("sendReaction failed: %v", err))
		return
	}

	selfID := s.selfSenderID(r.Context())
	if body.Remove {
		_ = s.deps.Store.DeleteReaction(r.Context(), msg.ID, selfID)
	} else {
		_ = s.deps.Store.UpsertReaction(r.Context(), store.Reaction{
			MessageID: msg.ID,
			SenderID:  selfID,
			Emoji:     body.Emoji,
			CreatedAt: time.Now().UnixMilli(),
		})
	}
	updated, _ := s.deps.Store.GetMessage(r.Context(), msg.ID)
	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "reaction.updated", map[string]any{
			"conversation_id": msg.ConversationID,
			"message_id":      msg.ID,
			"reactions":       updated.Reactions,
		})
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleEditMessage(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}
	msgID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid message id")
		return
	}
	msg, err := s.deps.Store.GetMessage(r.Context(), msgID)
	if err != nil {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	if !msg.IsOutgoing {
		writeError(w, http.StatusForbidden, "only outgoing messages can be edited")
		return
	}
	if msg.IsDeleted {
		writeError(w, http.StatusBadRequest, "cannot edit a deleted message")
		return
	}
	conv, err := s.deps.Store.GetConversation(r.Context(), msg.ConversationID)
	if err != nil {
		writeError(w, http.StatusNotFound, "conversation not found")
		return
	}

	type mentionReq struct {
		Start     int    `json:"start"`
		Length    int    `json:"length"`
		Recipient string `json:"recipient"`
	}
	var body struct {
		Body     string       `json:"body"`
		Mentions []mentionReq `json:"mentions"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.Body = strings.TrimSpace(body.Body)
	if body.Body == "" {
		writeError(w, http.StatusBadRequest, "message body is required")
		return
	}

	sendParams := signalcli.SendParams{
		Message:       body.Body,
		EditTimestamp: msg.SignalTimestamp,
	}
	switch conv.Type {
	case "group":
		sendParams.GroupID = conv.ID
	case "note_to_self":
		sendParams.NoteToSelf = true
	default:
		target := conv.PeerPhone
		if target == "" {
			target = conv.PeerUUID
		}
		if target == "" {
			target = conv.ID
		}
		sendParams.Recipients = []string{target}
	}

	if conv.Type == "group" && len(body.Mentions) > 0 {
		mentions := make([]string, 0, len(body.Mentions))
		for _, m := range body.Mentions {
			if m.Start < 0 || m.Length <= 0 || strings.TrimSpace(m.Recipient) == "" {
				continue
			}
			recipient := strings.TrimSpace(m.Recipient)
			if c, err := s.deps.Store.GetContact(r.Context(), recipient); err == nil {
				if c.PhoneNumber != "" {
					recipient = c.PhoneNumber
				} else if c.UUID != "" {
					recipient = c.UUID
				}
			}
			mentions = append(mentions, fmt.Sprintf("%d:%d:%s", m.Start, m.Length, recipient))
		}
		sendParams.Mentions = mentions
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := s.deps.RPC.Send(ctx, sendParams); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("signal edit failed: %v", err))
		return
	}

	updated, err := s.deps.Store.EditMessageByID(r.Context(), msg.ID, body.Body, time.Now().UnixMilli())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "message.updated", updated)
		if updatedConv, err := s.deps.Store.GetConversation(r.Context(), conv.ID); err == nil {
			_ = s.deps.Hub.Publish(r.Context(), "conversation.updated", updatedConv)
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	if s.deps.RPC == nil || !s.deps.RPC.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "signal-cli daemon is not connected")
		return
	}
	msgID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid message id")
		return
	}
	msg, err := s.deps.Store.GetMessage(r.Context(), msgID)
	if err != nil {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	if !msg.IsOutgoing {
		writeError(w, http.StatusForbidden, "only outgoing messages can be remotely deleted")
		return
	}
	conv, err := s.deps.Store.GetConversation(r.Context(), msg.ConversationID)
	if err != nil {
		writeError(w, http.StatusNotFound, "conversation not found")
		return
	}

	params := signalcli.RemoteDeleteParams{
		TargetTimestamp: msg.SignalTimestamp,
	}
	switch conv.Type {
	case "group":
		params.GroupID = conv.ID
	case "note_to_self":
		params.NoteToSelf = true
	default:
		target := conv.PeerPhone
		if target == "" {
			target = conv.PeerUUID
		}
		if target == "" {
			target = conv.ID
		}
		params.Recipients = []string{target}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.deps.RPC.RemoteDelete(ctx, params); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("remoteDelete failed: %v", err))
		return
	}

	updated, err := s.deps.Store.MarkMessageDeletedByID(r.Context(), msg.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "message.updated", updated)
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.deps.Media.MaxBytes()+4*1024*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected multipart/form-data")
		return
	}

	uploads := make([]media.StagedUpload, 0, 1)
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FileName() == "" {
			_ = part.Close()
			continue
		}
		up, stageErr := s.deps.Media.StageUpload(part, part.Header.Get("Content-Type"), part.FileName())
		_ = part.Close()
		if stageErr != nil {
			if errors.Is(stageErr, media.ErrTooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, stageErr.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, stageErr.Error())
			return
		}
		uploads = append(uploads, up)
	}
	if len(uploads) == 0 {
		writeError(w, http.StatusBadRequest, "no file uploaded")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attachments": uploads})
}

func (s *Server) handleGetAttachment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	att, err := s.deps.Store.GetAttachment(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "attachment not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	media.ServeAttachment(w, r, att)
}

func (s *Server) handleGetConversationAvatar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conv, err := s.deps.Store.GetConversation(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if conv.AvatarPath == "" {
		http.NotFound(w, r)
		return
	}
	media.ServeAvatar(w, r, conv.AvatarPath)
}

func (s *Server) handleGetContactAvatar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ct, err := s.deps.Store.GetContact(r.Context(), id)
	if err != nil || ct.AvatarPath == "" {
		http.NotFound(w, r)
		return
	}
	media.ServeAvatar(w, r, ct.AvatarPath)
}

func (s *Server) handleFetchLinkPreview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Previews == nil {
		writeError(w, http.StatusServiceUnavailable, "link previews unavailable")
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, "url is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	res, err := s.deps.Previews.Fetch(ctx, body.URL)
	if err != nil {
		switch {
		case errors.Is(err, linkpreview.ErrBlockedURL), errors.Is(err, linkpreview.ErrInvalidURL):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusNotFound, "no preview metadata found")
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetStagedPreviewImage(w http.ResponseWriter, r *http.Request) {
	if s.deps.Previews == nil {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	res, ok := s.deps.Previews.GetCachedByID(id)
	if !ok || res.ImagePath == "" {
		http.NotFound(w, r)
		return
	}
	media.ServeAvatar(w, r, res.ImagePath)
}

func (s *Server) handleGetPreviewImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	pv, err := s.deps.Store.GetLinkPreview(r.Context(), id)
	if err != nil || pv.ImagePath == "" {
		http.NotFound(w, r)
		return
	}
	media.ServeAvatar(w, r, pv.ImagePath)
}

func (s *Server) handleExpandMessagePreview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Previews == nil {
		writeError(w, http.StatusServiceUnavailable, "link previews unavailable")
		return
	}
	msgID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid message id")
		return
	}
	msg, err := s.deps.Store.GetMessage(r.Context(), msgID)
	if err != nil {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	if len(msg.Previews) > 0 {
		writeJSON(w, http.StatusOK, msg)
		return
	}

	var body struct {
		URL string `json:"url"`
	}
	_ = decodeJSON(r, &body)
	targetURL := strings.TrimSpace(body.URL)
	if targetURL == "" {
		targetURL = linkpreview.ExtractFirstURL(msg.Body)
	}
	if targetURL == "" {
		writeError(w, http.StatusBadRequest, "no previewable URL in message")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	res, err := s.deps.Previews.Fetch(ctx, targetURL)
	if err != nil {
		writeError(w, http.StatusNotFound, "no preview metadata found")
		return
	}

	_ = s.deps.Store.AddLinkPreview(r.Context(), store.LinkPreview{
		ID:          uuid.NewString(),
		MessageID:   msg.ID,
		URL:         res.URL,
		Title:       res.Title,
		Description: res.Description,
		SiteName:    res.SiteName,
		AuthorName:  res.AuthorName,
		OEmbedType:  res.OEmbedType,
		ImagePath:   res.ImagePath,
		ImageWidth:  res.ImageWidth,
		ImageHeight: res.ImageHeight,
		CreatedAt:   time.Now().UnixMilli(),
	})
	updated, err := s.deps.Store.GetMessage(r.Context(), msg.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.Hub != nil {
		_ = s.deps.Hub.Publish(r.Context(), "message.updated", updated)
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListContacts(w http.ResponseWriter, r *http.Request) {
	contacts, err := s.deps.Store.ListContacts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"contacts": contacts})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	var since int64
	if raw := r.URL.Query().Get("since"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			since = v
		}
	}
	limit := 500
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v <= 1000 {
			limit = v
		}
	}

	events, err := s.deps.Store.ListEventsSince(r.Context(), since, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	latestSeq, _ := s.deps.Store.LatestEventSeq(r.Context())

	// Decode payload strings to json.RawMessage so clients get structured JSON envelopes matching WS frames
	type wireEvent struct {
		Seq  int64           `json:"seq"`
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	out := make([]wireEvent, 0, len(events))
	for _, ev := range events {
		out = append(out, wireEvent{
			Seq:  ev.Seq,
			Type: ev.EventType,
			Data: json.RawMessage(ev.Payload),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":     out,
		"latest_seq": latestSeq,
	})
}

func (s *Server) handleVAPIDKey(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Push == nil {
		writeError(w, http.StatusServiceUnavailable, "web push unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"public_key": s.deps.Push.PublicKey(),
	})
}

func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	sess, _ := auth.SessionFromContext(r.Context())
	var body struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		HidePreview bool `json:"hide_preview"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Endpoint == "" || body.Keys.P256DH == "" || body.Keys.Auth == "" {
		writeError(w, http.StatusBadRequest, "valid push subscription required")
		return
	}
	sub := store.PushSubscription{
		ID:          uuid.NewString(),
		SessionID:   sess.ID,
		Endpoint:    body.Endpoint,
		P256DH:      body.Keys.P256DH,
		Auth:        body.Keys.Auth,
		HidePreview: body.HidePreview,
		CreatedAt:   time.Now().UnixMilli(),
	}
	if err := s.deps.Store.UpsertPushSubscription(r.Context(), sub); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Endpoint == "" {
		writeError(w, http.StatusBadRequest, "endpoint is required")
		return
	}
	if err := s.deps.Store.DeletePushSubscriptionByEndpoint(r.Context(), body.Endpoint); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handlePushTest(w http.ResponseWriter, r *http.Request) {
	if s.deps.Push == nil {
		writeError(w, http.StatusServiceUnavailable, "web push unavailable")
		return
	}
	sess, _ := auth.SessionFromContext(r.Context())
	res := s.deps.Push.SendTest(r.Context(), sess.ID)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	sess, _ := auth.SessionFromContext(r.Context())
	s.deps.Hub.ServeWS(w, r, sess)
}

// --- Helpers ---

func (s *Server) currentAccount(ctx context.Context) string {
	if s.deps.RPC != nil && s.deps.RPC.Account() != "" {
		return s.deps.RPC.Account()
	}
	if acc, err := s.deps.Store.GetMeta(ctx, "linked_account"); err == nil && acc != "" {
		return acc
	}
	if self, err := s.deps.Store.GetSelfContact(ctx); err == nil && self.PhoneNumber != "" {
		return self.PhoneNumber
	}
	return ""
}

func (s *Server) selfSenderID(ctx context.Context) string {
	if self, err := s.deps.Store.GetSelfContact(ctx); err == nil && self.ID != "" {
		return self.ID
	}
	return s.currentAccount(ctx)
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
