package signalcli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var ErrNotConnected = errors.New("signal-cli daemon not connected")

// RPC defines the JSON-RPC operations exposed by the signal-cli daemon client.
type RPC interface {
	IsConnected() bool
	Account() string
	SetAccount(account string)
	StartLink(ctx context.Context) (StartLinkResult, error)
	FinishLink(ctx context.Context, deviceLinkURI, deviceName string) (FinishLinkResult, error)
	ListAccounts(ctx context.Context) ([]AccountInfo, error)
	ListContacts(ctx context.Context) ([]RPCContact, error)
	ListGroups(ctx context.Context) ([]RPCGroup, error)
	Send(ctx context.Context, params SendParams) (SendResult, error)
	SendReaction(ctx context.Context, params ReactionParams) error
	SendReceipt(ctx context.Context, params ReceiptParams) error
	SendTyping(ctx context.Context, params TypingParams) error
	RemoteDelete(ctx context.Context, params RemoteDeleteParams) error
	GetAttachment(ctx context.Context, id, recipient, groupID string) ([]byte, error)
	GetAvatar(ctx context.Context, contact, profile, groupID string) ([]byte, error)
}

type Client struct {
	network string // "unix" or "tcp"
	address string
	logger  *slog.Logger

	mu           sync.RWMutex
	conn         net.Conn
	connected    bool
	account      string
	onReceive    func(ReceiveNotification)
	onStatus     func(connected bool, errMsg string)
	writeMu      sync.Mutex
	pendingMu    sync.Mutex
	pending      map[int64]chan rpcMessage
	nextID       atomic.Int64
	dialTimeout  time.Duration
	closed       atomic.Bool
	cancelLoop   context.CancelFunc
	loopDone     chan struct{}
}

func NewClient(network, address, account string, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		network:     network,
		address:     address,
		account:     account,
		logger:      logger,
		pending:     make(map[int64]chan rpcMessage),
		dialTimeout: 5 * time.Second,
	}
}

func (c *Client) SetOnReceive(fn func(ReceiveNotification)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onReceive = fn
}

func (c *Client) SetOnStatusChange(fn func(connected bool, errMsg string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onStatus = fn
}

func (c *Client) Account() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.account
}

func (c *Client) SetAccount(account string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.account = strings.TrimSpace(account)
}

func (c *Client) IsConnected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected
}

// Start launches the background connection + auto-reconnect loop.
func (c *Client) Start(ctx context.Context) {
	loopCtx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.cancelLoop = cancel
	c.loopDone = make(chan struct{})
	c.mu.Unlock()

	go c.runLoop(loopCtx)
}

func (c *Client) Close() error {
	c.closed.Store(true)
	c.mu.Lock()
	cancel := c.cancelLoop
	conn := c.conn
	done := c.loopDone
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	if done != nil {
		<-done
	}
	return nil
}

// ConnectOnce dials the socket once and starts reading until closed or EOF.
// Useful in unit tests or short-lived CLI commands.
func (c *Client) ConnectOnce(ctx context.Context) error {
	dialer := net.Dialer{Timeout: c.dialTimeout}
	conn, err := dialer.DialContext(ctx, c.network, c.address)
	if err != nil {
		return err
	}
	c.AttachConn(conn)
	return nil
}

// AttachConn attaches an already-open net.Conn (e.g. net.Pipe in tests) and starts reading.
func (c *Client) AttachConn(conn net.Conn) {
	c.setConn(conn, true, "")
	go c.readLoop(conn)
}

func (c *Client) runLoop(ctx context.Context) {
	defer close(c.loopDone)

	backoff := 500 * time.Millisecond
	maxBackoff := 10 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		dialer := net.Dialer{Timeout: c.dialTimeout}
		conn, err := dialer.DialContext(ctx, c.network, c.address)
		if err != nil {
			c.setConn(nil, false, err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				backoff = min(backoff*2, maxBackoff)
			}
			continue
		}

		backoff = 500 * time.Millisecond
		c.setConn(conn, true, "")
		c.logger.Info("connected to signal-cli daemon", "network", c.network, "address", c.address)

		// Block in readLoop until disconnected or context cancelled
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			c.readLoop(conn)
		}()

		select {
		case <-ctx.Done():
			_ = conn.Close()
			<-readDone
			return
		case <-readDone:
			c.setConn(nil, false, "connection closed")
			c.logger.Warn("signal-cli daemon connection closed; reconnecting")
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

func (c *Client) setConn(conn net.Conn, connected bool, errMsg string) {
	c.mu.Lock()
	prev := c.connected
	c.conn = conn
	c.connected = connected
	cb := c.onStatus
	c.mu.Unlock()

	if !connected {
		c.failAllPending(ErrNotConnected)
	}
	if cb != nil && (prev != connected || errMsg != "") {
		cb(connected, errMsg)
	}
}

func (c *Client) readLoop(conn net.Conn) {
	reader := bufio.NewReaderSize(conn, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if !errors.Is(err, io.EOF) && !c.closed.Load() {
				c.logger.Debug("signal-cli read error", "err", err)
			}
			return
		}
		line = []byte(strings.TrimSpace(string(line)))
		if len(line) == 0 {
			continue
		}

		var msg rpcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			c.logger.Warn("invalid json-rpc message from signal-cli", "err", err)
			continue
		}

		if msg.ID != nil {
			c.pendingMu.Lock()
			ch, ok := c.pending[*msg.ID]
			if ok {
				delete(c.pending, *msg.ID)
			}
			c.pendingMu.Unlock()
			if ok {
				ch <- msg
			}
			continue
		}

		// Server-initiated notification
		if msg.Method == "receive" && len(msg.Params) > 0 {
			var notif ReceiveNotification
			if err := json.Unmarshal(msg.Params, &notif); err != nil {
				c.logger.Warn("parse receive notification", "err", err)
				continue
			}
			c.mu.RLock()
			cb := c.onReceive
			c.mu.RUnlock()
			if cb != nil {
				// Dispatch asynchronously so receive handlers can make RPC calls (e.g. getAttachment)
				// without deadlocking readLoop!
				go cb(notif)
			}
		}
	}
}

func (c *Client) failAllPending(err error) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	for id, ch := range c.pending {
		ch <- rpcMessage{Error: &rpcError{Code: -32000, Message: err.Error()}}
		delete(c.pending, id)
	}
}

func (c *Client) call(ctx context.Context, method string, params map[string]any, result any) error {
	c.mu.RLock()
	conn := c.conn
	connected := c.connected
	c.mu.RUnlock()
	if !connected || conn == nil {
		return ErrNotConnected
	}

	id := c.nextID.Add(1)
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	ch := make(chan rpcMessage, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	c.writeMu.Lock()
	_, writeErr := conn.Write(payload)
	c.writeMu.Unlock()
	if writeErr != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return fmt.Errorf("write rpc %s: %w", method, writeErr)
	}

	select {
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return fmt.Errorf("signal-cli %s (code %d): %s", method, resp.Error.Code, resp.Error.Message)
		}
		if result != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
			if err := json.Unmarshal(resp.Result, result); err != nil {
				return fmt.Errorf("decode rpc %s result: %w", method, err)
			}
		}
		return nil
	}
}

func (c *Client) accountParams(base map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	if acc := c.Account(); acc != "" {
		if _, exists := base["account"]; !exists {
			base["account"] = acc
		}
	}
	return base
}

func (c *Client) StartLink(ctx context.Context) (StartLinkResult, error) {
	var res StartLinkResult
	err := c.call(ctx, "startLink", nil, &res)
	return res, err
}

func (c *Client) FinishLink(ctx context.Context, deviceLinkURI, deviceName string) (FinishLinkResult, error) {
	params := map[string]any{
		"deviceLinkUri": deviceLinkURI,
	}
	if deviceName != "" {
		params["deviceName"] = deviceName
	}
	var res FinishLinkResult
	if err := c.call(ctx, "finishLink", params, &res); err != nil {
		return FinishLinkResult{}, err
	}
	if res.Number != "" {
		c.SetAccount(res.Number)
	}
	return res, nil
}

func (c *Client) ListAccounts(ctx context.Context) ([]AccountInfo, error) {
	var res []AccountInfo
	if err := c.call(ctx, "listAccounts", nil, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func (c *Client) ListContacts(ctx context.Context) ([]RPCContact, error) {
	var res []RPCContact
	params := c.accountParams(map[string]any{"allRecipients": true})
	if err := c.call(ctx, "listContacts", params, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func (c *Client) ListGroups(ctx context.Context) ([]RPCGroup, error) {
	var res []RPCGroup
	params := c.accountParams(nil)
	if err := c.call(ctx, "listGroups", params, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func (c *Client) Send(ctx context.Context, p SendParams) (SendResult, error) {
	params := c.accountParams(map[string]any{})
	if p.NoteToSelf {
		params["noteToSelf"] = true
	} else if p.GroupID != "" {
		params["groupId"] = p.GroupID
	} else if len(p.Recipients) > 0 {
		params["recipient"] = p.Recipients
	}
	if p.Message != "" {
		params["message"] = p.Message
	}
	if len(p.Attachments) > 0 {
		params["attachments"] = p.Attachments
	}
	if p.QuoteTimestamp > 0 {
		params["quoteTimestamp"] = p.QuoteTimestamp
		if p.QuoteAuthor != "" {
			params["quoteAuthor"] = p.QuoteAuthor
		}
		if p.QuoteMessage != "" {
			params["quoteMessage"] = p.QuoteMessage
		}
	}
	if p.EditTimestamp > 0 {
		params["editTimestamp"] = p.EditTimestamp
	}
	if p.VoiceNote {
		params["voiceNote"] = true
	}
	if len(p.Mentions) > 0 {
		params["mention"] = p.Mentions
	}
	if p.PreviewURL != "" && p.PreviewTitle != "" {
		params["previewUrl"] = p.PreviewURL
		params["previewTitle"] = p.PreviewTitle
		if p.PreviewDescription != "" {
			params["previewDescription"] = p.PreviewDescription
		}
		if p.PreviewImage != "" {
			params["previewImage"] = p.PreviewImage
		}
	}

	var res SendResult
	if err := c.call(ctx, "send", params, &res); err != nil {
		return SendResult{}, err
	}
	return res, nil
}

func (c *Client) SendReaction(ctx context.Context, p ReactionParams) error {
	params := c.accountParams(map[string]any{
		"emoji":           p.Emoji,
		"targetAuthor":    p.TargetAuthor,
		"targetTimestamp": p.TargetTimestamp,
	})
	if p.NoteToSelf {
		params["noteToSelf"] = true
	} else if p.GroupID != "" {
		params["groupId"] = p.GroupID
	} else if len(p.Recipients) > 0 {
		params["recipient"] = p.Recipients
	}
	if p.Remove {
		params["remove"] = true
	}
	return c.call(ctx, "sendReaction", params, nil)
}

func (c *Client) SendReceipt(ctx context.Context, p ReceiptParams) error {
	typ := p.Type
	if typ == "" {
		typ = "read"
	}
	params := c.accountParams(map[string]any{
		"recipient":        p.Recipient,
		"targetTimestamps": p.TargetTimestamps,
		"type":             typ,
	})
	return c.call(ctx, "sendReceipt", params, nil)
}

func (c *Client) SendTyping(ctx context.Context, p TypingParams) error {
	params := c.accountParams(map[string]any{})
	if p.GroupID != "" {
		params["groupId"] = p.GroupID
	} else if len(p.Recipients) > 0 {
		params["recipient"] = p.Recipients
	}
	if p.Stop {
		params["stop"] = true
	}
	return c.call(ctx, "sendTyping", params, nil)
}

func (c *Client) RemoteDelete(ctx context.Context, p RemoteDeleteParams) error {
	params := c.accountParams(map[string]any{
		"targetTimestamp": p.TargetTimestamp,
	})
	if p.NoteToSelf {
		params["noteToSelf"] = true
	} else if p.GroupID != "" {
		params["groupId"] = p.GroupID
	} else if len(p.Recipients) > 0 {
		params["recipient"] = p.Recipients
	}
	return c.call(ctx, "remoteDelete", params, nil)
}

func (c *Client) GetAttachment(ctx context.Context, id, recipient, groupID string) ([]byte, error) {
	params := c.accountParams(map[string]any{
		"id": id,
	})
	if groupID != "" {
		params["groupId"] = groupID
	} else if recipient != "" {
		params["recipient"] = recipient
	}
	var raw json.RawMessage
	if err := c.call(ctx, "getAttachment", params, &raw); err != nil {
		return nil, err
	}

	// signal-cli returns either a JSON string (base64) or an object {"data": "<base64>"} depending on version
	var b64 string
	if err := json.Unmarshal(raw, &b64); err != nil {
		var obj struct {
			Data string `json:"data"`
		}
		if err2 := json.Unmarshal(raw, &obj); err2 != nil {
			return nil, fmt.Errorf("unexpected getAttachment response: %w", err)
		}
		b64 = obj.Data
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
}

func (c *Client) GetAvatar(ctx context.Context, contact, profile, groupID string) ([]byte, error) {
	params := c.accountParams(map[string]any{})
	switch {
	case groupID != "":
		params["groupId"] = groupID
	case profile != "":
		params["profile"] = profile
	case contact != "":
		params["contact"] = contact
	default:
		return nil, errors.New("getAvatar requires contact, profile, or groupId")
	}

	var raw json.RawMessage
	if err := c.call(ctx, "getAvatar", params, &raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}

	var b64 string
	if err := json.Unmarshal(raw, &b64); err != nil {
		var obj struct {
			Data string `json:"data"`
		}
		if err2 := json.Unmarshal(raw, &obj); err2 != nil {
			return nil, fmt.Errorf("unexpected getAvatar response: %w", err)
		}
		b64 = obj.Data
	}
	b64 = strings.TrimSpace(b64)
	if b64 == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(b64)
}
