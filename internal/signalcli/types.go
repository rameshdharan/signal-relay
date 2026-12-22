package signalcli

import "encoding/json"

// JSON-RPC 2.0 wire types

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	return e.Message
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// High-level signal-cli RPC types

type AccountInfo struct {
	Number string `json:"number"`
}

type StartLinkResult struct {
	DeviceLinkURI string `json:"deviceLinkUri"`
}

type FinishLinkResult struct {
	Number string `json:"number"`
}

type RPCProfile struct {
	GivenName  string `json:"givenName"`
	FamilyName string `json:"familyName"`
	Name       string `json:"name"`
}

type RPCContact struct {
	Number     string      `json:"number"`
	UUID       string      `json:"uuid"`
	Username   string      `json:"username"`
	Name       string      `json:"name"`
	GivenName  string      `json:"givenName"`
	FamilyName string      `json:"familyName"`
	NickName   string      `json:"nickName"`
	Profile    *RPCProfile `json:"profile,omitempty"`
	Blocked    bool        `json:"isBlocked"`
}

func (c RPCContact) EffectiveContactName() string {
	if c.Name != "" {
		return c.Name
	}
	if c.GivenName != "" || c.FamilyName != "" {
		if c.FamilyName == "" {
			return c.GivenName
		}
		if c.GivenName == "" {
			return c.FamilyName
		}
		return c.GivenName + " " + c.FamilyName
	}
	return c.NickName
}

func (c RPCContact) EffectiveProfileName() string {
	if c.Profile == nil {
		return ""
	}
	if c.Profile.Name != "" {
		return c.Profile.Name
	}
	if c.Profile.GivenName != "" || c.Profile.FamilyName != "" {
		if c.Profile.FamilyName == "" {
			return c.Profile.GivenName
		}
		if c.Profile.GivenName == "" {
			return c.Profile.FamilyName
		}
		return c.Profile.GivenName + " " + c.Profile.FamilyName
	}
	return ""
}

type RPCGroupMember struct {
	Number string `json:"number"`
	UUID   string `json:"uuid"`
}

type RPCGroup struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	IsMember    bool             `json:"isMember"`
	IsBlocked   bool             `json:"isBlocked"`
	Members     []RPCGroupMember `json:"members"`
	Admins      []RPCGroupMember `json:"admins"`
}

type SendParams struct {
	Recipients     []string `json:"recipient,omitempty"`
	GroupID        string   `json:"groupId,omitempty"`
	NoteToSelf     bool     `json:"noteToSelf,omitempty"`
	Message        string   `json:"message,omitempty"`
	Attachments    []string `json:"attachments,omitempty"`
	QuoteTimestamp int64    `json:"quoteTimestamp,omitempty"`
	QuoteAuthor    string   `json:"quoteAuthor,omitempty"`
	QuoteMessage       string   `json:"quoteMessage,omitempty"`
	EditTimestamp      int64    `json:"editTimestamp,omitempty"`
	VoiceNote          bool     `json:"voiceNote,omitempty"`
	Mentions           []string `json:"mention,omitempty"` // format: "start:length:recipient" (UTF-16 code units)
	PreviewURL         string   `json:"previewUrl,omitempty"`
	PreviewTitle       string   `json:"previewTitle,omitempty"`
	PreviewDescription string   `json:"previewDescription,omitempty"`
	PreviewImage       string   `json:"previewImage,omitempty"`
}

type SendResult struct {
	Timestamp int64 `json:"timestamp"`
}

type ReactionParams struct {
	Recipients      []string `json:"recipient,omitempty"`
	GroupID         string   `json:"groupId,omitempty"`
	NoteToSelf      bool     `json:"noteToSelf,omitempty"`
	Emoji           string   `json:"emoji"`
	TargetAuthor    string   `json:"targetAuthor"`
	TargetTimestamp int64    `json:"targetTimestamp"`
	Remove          bool     `json:"remove,omitempty"`
}

type ReceiptParams struct {
	Recipient        string  `json:"recipient"`
	TargetTimestamps []int64 `json:"targetTimestamps"`
	Type             string  `json:"type"` // "read" | "viewed"
}

type TypingParams struct {
	Recipients []string `json:"recipient,omitempty"`
	GroupID    string   `json:"groupId,omitempty"`
	Stop       bool     `json:"stop,omitempty"`
}

type RemoteDeleteParams struct {
	Recipients      []string `json:"recipient,omitempty"`
	GroupID         string   `json:"groupId,omitempty"`
	NoteToSelf      bool     `json:"noteToSelf,omitempty"`
	TargetTimestamp int64    `json:"targetTimestamp"`
}

// Receive notification envelope types

type ReceiveNotification struct {
	Account  string   `json:"account"`
	Envelope Envelope `json:"envelope"`
}

type Envelope struct {
	Source                   string          `json:"source"`
	SourceNumber             string          `json:"sourceNumber"`
	SourceUUID               string          `json:"sourceUuid"`
	SourceName               string          `json:"sourceName"`
	SourceDevice             int             `json:"sourceDevice"`
	Timestamp                int64           `json:"timestamp"`
	ServerReceivedTimestamp  int64           `json:"serverReceivedTimestamp"`
	ServerDeliveredTimestamp int64           `json:"serverDeliveredTimestamp"`
	DataMessage              *DataMessage    `json:"dataMessage,omitempty"`
	SyncMessage              *SyncMessage    `json:"syncMessage,omitempty"`
	ReceiptMessage           *ReceiptMessage `json:"receiptMessage,omitempty"`
	TypingMessage            *TypingMessage  `json:"typingMessage,omitempty"`
	EditMessage              *EditMessage    `json:"editMessage,omitempty"`
}

type DataMessage struct {
	Timestamp        int64          `json:"timestamp"`
	Message          string         `json:"message"`
	ExpiresInSeconds int            `json:"expiresInSeconds"`
	ViewOnce         bool           `json:"viewOnce"`
	GroupInfo        *GroupInfo     `json:"groupInfo,omitempty"`
	Attachments      []AttachmentIn `json:"attachments,omitempty"`
	Quote            *QuoteIn       `json:"quote,omitempty"`
	Reaction         *ReactionIn    `json:"reaction,omitempty"`
	RemoteDelete     *RemoteDelete  `json:"remoteDelete,omitempty"`
	Mentions         []MentionIn    `json:"mentions,omitempty"`
	Previews         []PreviewIn    `json:"previews,omitempty"`
}

type PreviewIn struct {
	URL         string        `json:"url"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Image       *AttachmentIn `json:"image,omitempty"`
}

type MentionIn struct {
	Name   string `json:"name"`
	Number string `json:"number"`
	UUID   string `json:"uuid"`
	Start  int    `json:"start"`
	Length int    `json:"length"`
}

type GroupInfo struct {
	GroupID   string `json:"groupId"`
	GroupName string `json:"groupName"`
	Type      string `json:"type"`
}

type AttachmentIn struct {
	ContentType     string `json:"contentType"`
	Filename        string `json:"filename"`
	ID              string `json:"id"`
	Size            int64  `json:"size"`
	Width           *int   `json:"width,omitempty"`
	Height          *int   `json:"height,omitempty"`
	VoiceNote       bool   `json:"voiceNote"`
	StoredFilename  string `json:"storedFilename,omitempty"`
	UploadTimestamp int64  `json:"uploadTimestamp,omitempty"`
}

type QuoteIn struct {
	ID           int64  `json:"id"`
	Author       string `json:"author"`
	AuthorNumber string `json:"authorNumber"`
	AuthorUUID   string `json:"authorUuid"`
	Text         string `json:"text"`
}

type ReactionIn struct {
	Emoji               string `json:"emoji"`
	TargetAuthor        string `json:"targetAuthor"`
	TargetAuthorNumber  string `json:"targetAuthorNumber"`
	TargetAuthorUUID    string `json:"targetAuthorUuid"`
	TargetSentTimestamp int64  `json:"targetSentTimestamp"`
	IsRemove            bool   `json:"isRemove"`
}

type RemoteDelete struct {
	Timestamp int64 `json:"timestamp"`
}

type SyncMessage struct {
	SentMessage   *SentMessage   `json:"sentMessage,omitempty"`
	ReadMessages  []ReadMessage  `json:"readMessages,omitempty"`
	TypingMessage *TypingMessage `json:"typingMessage,omitempty"`
}

type SentMessage struct {
	Destination       string         `json:"destination"`
	DestinationNumber string         `json:"destinationNumber"`
	DestinationUUID   string         `json:"destinationUuid"`
	Timestamp         int64          `json:"timestamp"`
	Message           string         `json:"message"`
	ExpiresInSeconds  int            `json:"expiresInSeconds"`
	ViewOnce          bool           `json:"viewOnce"`
	GroupInfo         *GroupInfo     `json:"groupInfo,omitempty"`
	Attachments       []AttachmentIn `json:"attachments,omitempty"`
	Quote             *QuoteIn       `json:"quote,omitempty"`
	Reaction          *ReactionIn    `json:"reaction,omitempty"`
	RemoteDelete      *RemoteDelete  `json:"remoteDelete,omitempty"`
	EditMessage       *EditMessage   `json:"editMessage,omitempty"`
	Mentions          []MentionIn    `json:"mentions,omitempty"`
	Previews          []PreviewIn    `json:"previews,omitempty"`
}

type ReadMessage struct {
	Sender       string `json:"sender"`
	SenderNumber string `json:"senderNumber"`
	SenderUUID   string `json:"senderUuid"`
	Timestamp    int64  `json:"timestamp"`
}

type ReceiptMessage struct {
	When       int64   `json:"when"`
	IsDelivery bool    `json:"isDelivery"`
	IsRead     bool    `json:"isRead"`
	IsViewed   bool    `json:"isViewed"`
	Timestamps []int64 `json:"timestamps"`
}

type TypingMessage struct {
	Action    string `json:"action"` // STARTED | STOPPED
	Timestamp int64  `json:"timestamp"`
	GroupID   string `json:"groupId,omitempty"`
}

type EditMessage struct {
	TargetSentTimestamp int64        `json:"targetSentTimestamp"`
	DataMessage         *DataMessage `json:"dataMessage,omitempty"`
}
