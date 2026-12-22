package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/signal-relay/signal-relay/internal/auth"
	"github.com/signal-relay/signal-relay/internal/media"
	"github.com/signal-relay/signal-relay/internal/push"
	"github.com/signal-relay/signal-relay/internal/realtime"
	"github.com/signal-relay/signal-relay/internal/signalcli"
	"github.com/signal-relay/signal-relay/internal/store"
)

type mockRPC struct {
	mu          sync.Mutex
	account     string
	lastSend    signalcli.SendParams
	sendCounter int64
}

func (m *mockRPC) IsConnected() bool   { return true }
func (m *mockRPC) Account() string     { return m.account }
func (m *mockRPC) SetAccount(a string) { m.account = a }
func (m *mockRPC) StartLink(context.Context) (signalcli.StartLinkResult, error) {
	return signalcli.StartLinkResult{DeviceLinkURI: "sgnl://linkdevice?uuid=test"}, nil
}
func (m *mockRPC) FinishLink(context.Context, string, string) (signalcli.FinishLinkResult, error) {
	return signalcli.FinishLinkResult{Number: m.account}, nil
}
func (m *mockRPC) ListAccounts(context.Context) ([]signalcli.AccountInfo, error) {
	return []signalcli.AccountInfo{{Number: m.account}}, nil
}
func (m *mockRPC) ListContacts(context.Context) ([]signalcli.RPCContact, error) { return nil, nil }
func (m *mockRPC) ListGroups(context.Context) ([]signalcli.RPCGroup, error)     { return nil, nil }
func (m *mockRPC) Send(_ context.Context, p signalcli.SendParams) (signalcli.SendResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSend = p
	m.sendCounter++
	return signalcli.SendResult{Timestamp: 1700000000000 + m.sendCounter}, nil
}
func (m *mockRPC) SendReaction(context.Context, signalcli.ReactionParams) error     { return nil }
func (m *mockRPC) SendReceipt(context.Context, signalcli.ReceiptParams) error       { return nil }
func (m *mockRPC) SendTyping(context.Context, signalcli.TypingParams) error         { return nil }
func (m *mockRPC) RemoteDelete(context.Context, signalcli.RemoteDeleteParams) error { return nil }
func (m *mockRPC) GetAttachment(context.Context, string, string, string) ([]byte, error) {
	return nil, nil
}
func (m *mockRPC) GetAvatar(context.Context, string, string, string) ([]byte, error) {
	return nil, nil
}

type pipeListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	serverSide, clientSide := net.Pipe()
	select {
	case l.ch <- serverSide:
		return clientSide, nil
	case <-l.closed:
		_ = serverSide.Close()
		_ = clientSide.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = serverSide.Close()
		_ = clientSide.Close()
		return nil, ctx.Err()
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "127.0.0.1:0" }

func TestEndToEndHTTPWebSocketAndCatchUp(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	st, err := store.Open(filepath.Join(tmp, "e2e.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ms, err := media.NewStore(filepath.Join(tmp, "media"), filepath.Join(tmp, "staging"), 5*1024*1024)
	if err != nil {
		t.Fatalf("media store: %v", err)
	}

	pwHash, _ := auth.HashPassword("test-password-123")
	authMgr, err := auth.NewManager(st, auth.ManagerConfig{
		PasswordHash:      pwHash,
		DevInsecureCookie: true,
	})
	if err != nil {
		t.Fatalf("auth manager: %v", err)
	}

	hub := realtime.NewHub(st, nil)
	pushSvc, err := push.NewService(ctx, st, hub, "mailto:test@example.com", nil)
	if err != nil {
		t.Fatalf("push service: %v", err)
	}

	rpc := &mockRPC{account: "+15550001111"}
	ing := signalcli.NewIngestor(st, rpc, ms, hub, pushSvc, nil)

	srv := NewServer(ServerDeps{
		Store:    st,
		Auth:     authMgr,
		Media:    ms,
		Hub:      hub,
		Push:     pushSvc,
		RPC:      rpc,
		Ingestor: ing,
	})

	// Seed self & a group with base64 special chars ('/', '+', '=') and an avatar
	_, _ = st.UpsertContact(ctx, store.Contact{UUID: "self-uuid", PhoneNumber: "+15550001111", IsSelf: true})
	groupID := "Abc+Def/1234=="
	savedAvatar, _ := ms.SaveBytes([]byte("\x89PNG\r\n\x1a\nfake-png-avatar"), "image/png", "group.png")
	_, _ = st.UpsertConversation(ctx, store.Conversation{ID: groupID, Type: "group", Title: "Core Team", AvatarPath: savedAvatar.LocalPath})

	pipeLn := newPipeListener()
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.Listener = pipeLn
	ts.Start()
	defer ts.Close()

	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: pipeLn.DialContext,
		},
	}

	// 1. Login and get bearer token + cookie
	loginBody := `{"password":"test-password-123","label":"Test Client","include_token":true}`
	resp, err := httpClient.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: status=%v err=%v", resp, err)
	}
	var loginRes struct {
		Token   string        `json:"token"`
		Session store.Session `json:"session"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&loginRes)
	_ = resp.Body.Close()
	if loginRes.Token == "" {
		t.Fatalf("expected token from login")
	}

	authDo := func(method, path string, body io.Reader, contentType string) *http.Response {
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+loginRes.Token)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		r, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		return r
	}

	// 2. Connect WebSocket client
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/api/v1/ws"
	wsCtx, wsCancel := context.WithTimeout(ctx, 5*time.Second)
	defer wsCancel()
	wsConn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		HTTPClient: httpClient,
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + loginRes.Token}},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer wsConn.CloseNow()

	// Read initial connected hello frame
	_, helloBytes, err := wsConn.Read(wsCtx)
	if err != nil {
		t.Fatalf("ws read hello: %v", err)
	}
	var hello struct {
		Type string `json:"type"`
		Seq  int64  `json:"seq"`
	}
	_ = json.Unmarshal(helloBytes, &hello)
	if hello.Type != "connected" {
		t.Fatalf("expected connected frame, got %s", string(helloBytes))
	}

	// 3. Upload an attachment
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "note.txt")
	_, _ = fw.Write([]byte("hello attachment content"))
	_ = mw.Close()

	upResp := authDo(http.MethodPost, "/api/v1/attachments/upload", &mpBuf, mw.FormDataContentType())
	if upResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(upResp.Body)
		t.Fatalf("upload failed: %d %s", upResp.StatusCode, string(b))
	}
	var upRes struct {
		Attachments []media.StagedUpload `json:"attachments"`
	}
	_ = json.NewDecoder(upResp.Body).Decode(&upRes)
	_ = upResp.Body.Close()
	if len(upRes.Attachments) != 1 {
		t.Fatalf("expected 1 staged attachment, got %d", len(upRes.Attachments))
	}

	// 4. Send message with attachment to group ID containing '/' (URL-encoded)
	sendPayload, _ := json.Marshal(map[string]any{
		"body":           "Hello group!",
		"attachment_ids": []string{upRes.Attachments[0].ID},
		"client_id":      "client-req-1",
	})
	escapedGroup := url.PathEscape(groupID)
	sendResp := authDo(http.MethodPost, "/api/v1/conversations/"+escapedGroup+"/messages", bytes.NewReader(sendPayload), "application/json")
	if sendResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(sendResp.Body)
		t.Fatalf("send failed: %d %s", sendResp.StatusCode, string(b))
	}
	var sentMsg store.Message
	_ = json.NewDecoder(sendResp.Body).Decode(&sentMsg)
	_ = sendResp.Body.Close()
	if sentMsg.Body != "Hello group!" || sentMsg.ClientID != "client-req-1" || len(sentMsg.Attachments) != 1 {
		t.Fatalf("unexpected sent message: %+v", sentMsg)
	}

	// 5. Verify WebSocket received message.created broadcast
	_, evBytes, err := wsConn.Read(wsCtx)
	if err != nil {
		t.Fatalf("ws read message.created: %v", err)
	}
	var wsEv struct {
		Seq  int64  `json:"seq"`
		Type string `json:"type"`
	}
	_ = json.Unmarshal(evBytes, &wsEv)
	if wsEv.Type != "message.created" || wsEv.Seq == 0 {
		t.Fatalf("expected message.created with seq>0, got %s", string(evBytes))
	}

	// 6. Verify /api/v1/events?since=0 returns missed events for reconnect catch-up
	evResp := authDo(http.MethodGet, "/api/v1/events?since=0", nil, "")
	var evList struct {
		Events    []map[string]any `json:"events"`
		LatestSeq int64            `json:"latest_seq"`
	}
	_ = json.NewDecoder(evResp.Body).Decode(&evList)
	_ = evResp.Body.Close()
	if len(evList.Events) < 2 || evList.LatestSeq < 2 {
		t.Fatalf("expected at least 2 catch-up events, got %d (latest_seq=%d)", len(evList.Events), evList.LatestSeq)
	}

	// 7. Verify authenticated attachment download
	attResp := authDo(http.MethodGet, "/api/v1/attachments/"+sentMsg.Attachments[0].ID, nil, "")
	attBody, _ := io.ReadAll(attResp.Body)
	_ = attResp.Body.Close()
	if attResp.StatusCode != http.StatusOK || string(attBody) != "hello attachment content" {
		t.Fatalf("unexpected attachment download: status=%d body=%q", attResp.StatusCode, string(attBody))
	}

	// 7b. Verify authenticated group avatar download (with URL-escaped base64 group ID)
	avResp := authDo(http.MethodGet, "/api/v1/avatars/conversations/"+escapedGroup, nil, "")
	avBody, _ := io.ReadAll(avResp.Body)
	_ = avResp.Body.Close()
	if avResp.StatusCode != http.StatusOK || !bytes.HasPrefix(avBody, []byte("\x89PNG")) {
		t.Fatalf("unexpected avatar download: status=%d len=%d", avResp.StatusCode, len(avBody))
	}

	// 8. Verify reaction, edit, & remote delete endpoints
	rxResp := authDo(http.MethodPost, "/api/v1/messages/"+url.PathEscape("1")+"/reactions", strings.NewReader(`{"emoji":"👍"}`), "application/json")
	if rxResp.StatusCode != http.StatusOK {
		t.Fatalf("reaction failed: %d", rxResp.StatusCode)
	}
	_ = rxResp.Body.Close()

	editResp := authDo(http.MethodPatch, "/api/v1/messages/1", strings.NewReader(`{"body":"Hello edited!"}`), "application/json")
	if editResp.StatusCode != http.StatusOK {
		t.Fatalf("edit failed: %d", editResp.StatusCode)
	}
	var editedMsg store.Message
	_ = json.NewDecoder(editResp.Body).Decode(&editedMsg)
	_ = editResp.Body.Close()
	if !editedMsg.IsEdited || editedMsg.Body != "Hello edited!" {
		t.Fatalf("unexpected edited message response: %+v", editedMsg)
	}
	if rpc.lastSend.EditTimestamp != sentMsg.SignalTimestamp || rpc.lastSend.Message != "Hello edited!" {
		t.Fatalf("expected RPC Send with editTimestamp=%d, got %+v", sentMsg.SignalTimestamp, rpc.lastSend)
	}

	delResp := authDo(http.MethodDelete, "/api/v1/messages/1", nil, "")
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("remote delete failed: %d", delResp.StatusCode)
	}
	_ = delResp.Body.Close()
}
