package signalcli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/signal-relay/signal-relay/internal/store"
)

func TestRPCMultiplexingAndNotifications(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	// Mock JSON-RPC server
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn := serverConn
		defer conn.Close()

		var wmu sync.Mutex
		writeJSON := func(v any) {
			b, _ := json.Marshal(v)
			b = append(b, '\n')
			wmu.Lock()
			_, _ = conn.Write(b)
			wmu.Unlock()
		}

		// Send an unsolicited receive notification shortly after connect
		go func() {
			time.Sleep(30 * time.Millisecond)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"method":  "receive",
				"params": map[string]any{
					"account": "+15550001111",
					"envelope": map[string]any{
						"sourceNumber": "+15559998888",
						"sourceUuid":   "uuid-alice",
						"sourceName":   "Alice",
						"timestamp":    1700000000000,
						"dataMessage": map[string]any{
							"timestamp": 1700000000000,
							"message":   "ping from mock",
						},
					},
				},
			})
		}()

		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			var req rpcRequest
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			// Handle requests concurrently to test out-of-order responses
			go func(r rpcRequest) {
				switch r.Method {
				case "startLink":
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      r.ID,
						"result":  map[string]any{"deviceLinkUri": "sgnl://linkdevice?uuid=abc"},
					})
				case "send":
					time.Sleep(15 * time.Millisecond)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      r.ID,
						"result":  map[string]any{"timestamp": 1700000000123},
					})
				case "getAttachment":
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      r.ID,
						"result":  base64.StdEncoding.EncodeToString([]byte("hello-attachment")),
					})
				default:
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      r.ID,
						"result":  map[string]any{},
					})
				}
			}(req)
		}
	}()

	client := NewClient("unix", "pipe", "+15550001111", nil)
	recvCh := make(chan ReceiveNotification, 4)
	client.SetOnReceive(func(n ReceiveNotification) {
		recvCh <- n
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client.AttachConn(clientConn)
	defer client.Close()

	// Fire concurrent RPC calls
	var wg sync.WaitGroup
	errs := make(chan error, 3)

	wg.Add(3)
	go func() {
		defer wg.Done()
		res, err := client.StartLink(ctx)
		if err != nil || res.DeviceLinkURI != "sgnl://linkdevice?uuid=abc" {
			errs <- err
		}
	}()
	go func() {
		defer wg.Done()
		res, err := client.Send(ctx, SendParams{Recipients: []string{"+15559998888"}, Message: "hi"})
		if err != nil || res.Timestamp != 1700000000123 {
			errs <- err
		}
	}()
	go func() {
		defer wg.Done()
		data, err := client.GetAttachment(ctx, "att-1", "+15559998888", "")
		if err != nil || string(data) != "hello-attachment" {
			errs <- err
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent rpc error: %v", err)
		}
	}

	// Verify receive notification arrived
	select {
	case notif := <-recvCh:
		if notif.Envelope.DataMessage == nil || notif.Envelope.DataMessage.Message != "ping from mock" {
			t.Fatalf("unexpected notification: %+v", notif)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for receive notification")
	}
}

type fakeMediaSaver struct{}

func (fakeMediaSaver) SaveBytes(data []byte, contentTypeHint, filename string) (SavedMedia, error) {
	ct := contentTypeHint
	if ct == "" {
		ct = "application/octet-stream"
	}
	return SavedMedia{
		LocalPath:   "/tmp/fake/" + filename,
		SHA256:      "deadbeef",
		Size:        int64(len(data)),
		ContentType: ct,
	}, nil
}

func (f fakeMediaSaver) SaveReader(r io.Reader, contentTypeHint, filename string) (SavedMedia, error) {
	b, _ := io.ReadAll(r)
	return f.SaveBytes(b, contentTypeHint, filename)
}

type fakeHub struct {
	mu        sync.Mutex
	events    []string
	ephemeral []string
}

func (h *fakeHub) Publish(_ context.Context, eventType string, _ any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, eventType)
	return nil
}

func (h *fakeHub) BroadcastEphemeral(eventType string, _ any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ephemeral = append(h.ephemeral, eventType)
}

type fakePush struct {
	mu    sync.Mutex
	count int
}

func (p *fakePush) NotifyIncomingMessage(_ context.Context, _ store.Conversation, _ store.Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.count++
}

type fakeRPC struct {
	account string
}

func (f *fakeRPC) IsConnected() bool                                              { return true }
func (f *fakeRPC) Account() string                                                { return f.account }
func (f *fakeRPC) SetAccount(a string)                                            { f.account = a }
func (f *fakeRPC) StartLink(context.Context) (StartLinkResult, error)             { return StartLinkResult{}, nil }
func (f *fakeRPC) FinishLink(context.Context, string, string) (FinishLinkResult, error) { return FinishLinkResult{}, nil }
func (f *fakeRPC) ListAccounts(context.Context) ([]AccountInfo, error)            { return []AccountInfo{{Number: f.account}}, nil }
func (f *fakeRPC) ListContacts(context.Context) ([]RPCContact, error) {
	return []RPCContact{
		{Number: "+15550001111", UUID: "uuid-self", Name: "Me"},
		{Number: "+15559998888", UUID: "uuid-alice", Profile: &RPCProfile{GivenName: "Alice"}},
	}, nil
}
func (f *fakeRPC) ListGroups(context.Context) ([]RPCGroup, error) {
	return []RPCGroup{
		{
			ID:       "grp-base64-id",
			Name:     "Family",
			IsMember: true,
			Members:  []RPCGroupMember{{UUID: "uuid-self", Number: "+15550001111"}, {UUID: "uuid-alice", Number: "+15559998888"}},
			Admins:   []RPCGroupMember{{UUID: "uuid-self"}},
		},
	}, nil
}
func (f *fakeRPC) Send(context.Context, SendParams) (SendResult, error)         { return SendResult{Timestamp: 999}, nil }
func (f *fakeRPC) SendReaction(context.Context, ReactionParams) error           { return nil }
func (f *fakeRPC) SendReceipt(context.Context, ReceiptParams) error             { return nil }
func (f *fakeRPC) SendTyping(context.Context, TypingParams) error               { return nil }
func (f *fakeRPC) RemoteDelete(context.Context, RemoteDeleteParams) error       { return nil }
func (f *fakeRPC) GetAttachment(_ context.Context, _, _, _ string) ([]byte, error) { return []byte("imgdata"), nil }
func (f *fakeRPC) GetAvatar(_ context.Context, _, _, _ string) ([]byte, error)     { return []byte("avatarbytes"), nil }

func TestIngestorEnvelopes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "ingest.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	hub := &fakeHub{}
	push := &fakePush{}
	rpc := &fakeRPC{account: "+15550001111"}
	ing := NewIngestor(st, rpc, fakeMediaSaver{}, hub, push, nil)

	if err := ing.SyncContactsAndGroups(ctx); err != nil {
		t.Fatalf("SyncContactsAndGroups: %v", err)
	}

	// 1. Incoming direct dataMessage with quote & attachment
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceNumber: "+15559998888",
			SourceUUID:   "uuid-alice",
			SourceName:   "Alice",
			Timestamp:    10000,
			DataMessage: &DataMessage{
				Timestamp: 10000,
				Message:   "Check this photo",
				Attachments: []AttachmentIn{
					{ID: "att-1", ContentType: "image/jpeg", Filename: "pic.jpg", Size: 7},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("incoming dataMessage: %v", err)
	}

	msgs, _, err := st.ListMessages(ctx, "uuid-alice", 0, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d (err=%v)", len(msgs), err)
	}
	if len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0].Filename != "pic.jpg" {
		t.Fatalf("expected saved attachment, got %+v", msgs[0].Attachments)
	}

	// 2. Incoming reaction on message 10000
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceUUID: "uuid-alice",
			Timestamp:  10100,
			DataMessage: &DataMessage{
				Timestamp: 10100,
				Reaction: &ReactionIn{
					Emoji:               "❤️",
					TargetAuthorUUID:    "uuid-alice",
					TargetSentTimestamp: 10000,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("reaction: %v", err)
	}
	m, _ := st.GetMessage(ctx, msgs[0].ID)
	if len(m.Reactions) != 1 || m.Reactions[0].Emoji != "❤️" {
		t.Fatalf("expected heart reaction, got %+v", m.Reactions)
	}

	// 3. SyncMessage readMessages from phone clears unread count
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceNumber: "+15550001111",
			SourceUUID:   "uuid-self",
			Timestamp:    10200,
			SyncMessage: &SyncMessage{
				ReadMessages: []ReadMessage{{SenderUUID: "uuid-alice", Timestamp: 10000}},
			},
		},
	})
	if err != nil {
		t.Fatalf("sync read: %v", err)
	}
	conv, _ := st.GetConversation(ctx, "uuid-alice")
	if conv.UnreadCount != 0 {
		t.Fatalf("expected unread 0 after sync read, got %d", conv.UnreadCount)
	}

	// 4. SyncMessage sentMessage (from Signal Desktop) + ReceiptMessage upgrading to read
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceNumber: "+15550001111",
			SourceUUID:   "uuid-self",
			Timestamp:    11000,
			SyncMessage: &SyncMessage{
				SentMessage: &SentMessage{
					DestinationUUID:   "uuid-alice",
					DestinationNumber: "+15559998888",
					Timestamp:         11000,
					Message:           "Sent from phone",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("sync sent: %v", err)
	}

	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceUUID: "uuid-alice",
			Timestamp:  11050,
			ReceiptMessage: &ReceiptMessage{
				When:       11050,
				IsRead:     true,
				Timestamps: []int64{11000},
			},
		},
	})
	if err != nil {
		t.Fatalf("receipt: %v", err)
	}
	sentMsg, err := st.GetMessageByTimestamp(ctx, "uuid-alice", 11000)
	if err != nil || sentMsg.DeliveryStatus != "read" {
		t.Fatalf("expected delivery_status=read, got %+v (err=%v)", sentMsg, err)
	}

	// 5. Typing indicator
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceUUID: "uuid-alice",
			Timestamp:  12000,
			TypingMessage: &TypingMessage{
				Action:    "STARTED",
				Timestamp: 12000,
			},
		},
	})
	if err != nil {
		t.Fatalf("typing: %v", err)
	}
	if len(hub.ephemeral) != 1 || hub.ephemeral[0] != "typing" {
		t.Fatalf("expected typing ephemeral event, got %+v", hub.ephemeral)
	}

	// 6. Remote delete
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceUUID: "uuid-alice",
			Timestamp:  13000,
			DataMessage: &DataMessage{
				Timestamp:    13000,
				RemoteDelete: &RemoteDelete{Timestamp: 10000},
			},
		},
	})
	if err != nil {
		t.Fatalf("remoteDelete: %v", err)
	}
	deletedMsg, _ := st.GetMessage(ctx, msgs[0].ID)
	if !deletedMsg.IsDeleted || deletedMsg.Body != "" {
		t.Fatalf("expected deleted message, got %+v", deletedMsg)
	}

	// 7. Incoming mention placeholder (U+FFFC) after surrogate-pair emoji resolves using UTF-16 offsets
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceUUID: "uuid-alice",
			Timestamp:  14000,
			DataMessage: &DataMessage{
				Timestamp: 14000,
				GroupInfo: &GroupInfo{GroupID: "grp-base64-id", GroupName: "Family"},
				Message:   "👋 \uFFFC check this!",
				Mentions: []MentionIn{
					{UUID: "uuid-alice", Start: 3, Length: 1},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("incoming mention: %v", err)
	}
	mentionMsg, err := st.GetMessageByTimestamp(ctx, "grp-base64-id", 14000)
	if err != nil || mentionMsg.Body != "👋 @Alice check this!" {
		t.Fatalf("expected resolved mention body, got %q (err=%v)", mentionMsg.Body, err)
	}

	// 8. Incoming editMessage updates body, resolves mentions, and marks is_edited=true
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceUUID: "uuid-alice",
			Timestamp:  14500,
			EditMessage: &EditMessage{
				TargetSentTimestamp: 14000,
				DataMessage: &DataMessage{
					Timestamp: 14500,
					GroupInfo: &GroupInfo{GroupID: "grp-base64-id", GroupName: "Family"},
					Message:   "Edited for \uFFFC!",
					Mentions: []MentionIn{
						{UUID: "uuid-alice", Start: 11, Length: 1},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("incoming editMessage: %v", err)
	}
	editedMention, err := st.GetMessageByTimestamp(ctx, "grp-base64-id", 14000)
	if err != nil || !editedMention.IsEdited || editedMention.Body != "Edited for @Alice!" {
		t.Fatalf("expected edited mention message, got %+v (err=%v)", editedMention, err)
	}

	// 9. SyncMessage sentMessage.editMessage (edited from another device in direct chat)
	err = ing.HandleReceive(ctx, ReceiveNotification{
		Account: "+15550001111",
		Envelope: Envelope{
			SourceNumber: "+15550001111",
			SourceUUID:   "uuid-self",
			Timestamp:    15000,
			SyncMessage: &SyncMessage{
				SentMessage: &SentMessage{
					DestinationUUID:   "uuid-alice",
					DestinationNumber: "+15559998888",
					Timestamp:         15000,
					EditMessage: &EditMessage{
						TargetSentTimestamp: 11000,
						DataMessage: &DataMessage{
							Timestamp: 15000,
							Message:   "Sent from phone (edited)",
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("sync editMessage: %v", err)
	}
	editedSync, err := st.GetMessageByTimestamp(ctx, "uuid-alice", 11000)
	if err != nil || !editedSync.IsEdited || editedSync.Body != "Sent from phone (edited)" {
		t.Fatalf("expected edited sync message, got %+v (err=%v)", editedSync, err)
	}
}
