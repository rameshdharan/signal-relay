package realtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/signal-relay/signal-relay/internal/store"
)

type ServerEnvelope struct {
	Seq  int64  `json:"seq,omitempty"`
	Type string `json:"type"`
	Data any    `json:"data"`
}

type ClientCommand struct {
	Type           string `json:"type"` // "focus" | "ping"
	ConversationID string `json:"conversation_id,omitempty"`
}

type clientConn struct {
	sessionID string
	focusedID string
	send      chan []byte
}

type Hub struct {
	store  *store.Store
	logger *slog.Logger

	mu           sync.RWMutex
	clients      map[*clientConn]struct{}
	typingTimers map[string]*time.Timer
}

func NewHub(st *store.Store, logger *slog.Logger) *Hub {
	if logger == nil {
		logger = slog.Default()
	}
	return &Hub{
		store:        st,
		logger:       logger,
		clients:      make(map[*clientConn]struct{}),
		typingTimers: make(map[string]*time.Timer),
	}
}

// Publish persists the event into event_log for cursor catch-up and broadcasts it to all connected clients.
func (h *Hub) Publish(ctx context.Context, eventType string, data any) error {
	rawData, err := json.Marshal(data)
	if err != nil {
		return err
	}
	ev, err := h.store.AppendEvent(ctx, eventType, string(rawData))
	if err != nil {
		return err
	}
	frame, err := json.Marshal(ServerEnvelope{
		Seq:  ev.Seq,
		Type: eventType,
		Data: json.RawMessage(rawData),
	})
	if err != nil {
		return err
	}
	h.broadcastRaw(frame)
	return nil
}

// BroadcastEphemeral sends a transient event (e.g., typing indicator, daemon.status) without writing to event_log.
func (h *Hub) BroadcastEphemeral(eventType string, data any) {
	frame, err := json.Marshal(ServerEnvelope{
		Type: eventType,
		Data: data,
	})
	if err != nil {
		return
	}
	h.broadcastRaw(frame)

	// Server-side 15s auto-expiry for typing STARTED events
	if eventType == "typing" {
		if m, ok := data.(map[string]any); ok {
			convID, _ := m["conversation_id"].(string)
			senderID, _ := m["sender_id"].(string)
			action, _ := m["action"].(string)
			if convID != "" && senderID != "" {
				key := convID + "|" + senderID
				h.mu.Lock()
				if old, exists := h.typingTimers[key]; exists {
					old.Stop()
					delete(h.typingTimers, key)
				}
				if action == "STARTED" {
					senderName, _ := m["sender_name"].(string)
					h.typingTimers[key] = time.AfterFunc(15*time.Second, func() {
						h.mu.Lock()
						delete(h.typingTimers, key)
						h.mu.Unlock()
						h.BroadcastEphemeral("typing", map[string]any{
							"conversation_id": convID,
							"sender_id":       senderID,
							"sender_name":     senderName,
							"action":          "STOPPED",
							"timestamp":       time.Now().UnixMilli(),
						})
					})
				}
				h.mu.Unlock()
			}
		}
	}
}

func (h *Hub) broadcastRaw(frame []byte) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for cl := range h.clients {
		select {
		case cl.send <- frame:
		default:
			// Slow client; drop frame so it catches up via /api/v1/events on reconnect.
		}
	}
}

// IsConversationFocusedBySession reports whether a given authenticated session currently has convID focused.
func (h *Hub) IsConversationFocusedBySession(sessionID, convID string) bool {
	if sessionID == "" || convID == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for cl := range h.clients {
		if cl.sessionID == sessionID && cl.focusedID == convID {
			return true
		}
	}
	return false
}

func (h *Hub) ConnectedCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// ServeWS upgrades the HTTP connection and manages read/write pumps.
// Origin checking should already be validated by the caller middleware.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request, session store.Session) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin already verified by auth.Manager.CheckOrigin
	})
	if err != nil {
		h.logger.Debug("websocket accept failed", "err", err)
		return
	}
	defer conn.CloseNow()

	cl := &clientConn{
		sessionID: session.ID,
		send:      make(chan []byte, 128),
	}

	h.mu.Lock()
	h.clients[cl] = struct{}{}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.clients, cl)
		h.mu.Unlock()
	}()

	// Send initial hello with latest seq so client knows if it needs catch-up.
	latestSeq, _ := h.store.LatestEventSeq(r.Context())
	if hello, err := json.Marshal(ServerEnvelope{
		Seq:  latestSeq,
		Type: "connected",
		Data: map[string]any{"latest_seq": latestSeq},
	}); err == nil {
		cl.send <- hello
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Writer goroutine
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-cl.send:
				wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
				err := conn.Write(wctx, websocket.MessageText, msg)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Reader loop (client focus / ping commands)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		var cmd ClientCommand
		if err := json.Unmarshal(data, &cmd); err != nil {
			continue
		}
		switch cmd.Type {
		case "focus":
			h.mu.Lock()
			cl.focusedID = cmd.ConversationID
			h.mu.Unlock()
		case "ping":
			if pong, err := json.Marshal(ServerEnvelope{Type: "pong", Data: map[string]any{"ts": time.Now().UnixMilli()}}); err == nil {
				select {
				case cl.send <- pong:
				default:
				}
			}
		}
	}

	cancel()
	<-writeDone
	_ = conn.Close(websocket.StatusNormalClosure, "")
}
