package store

type Contact struct {
	ID          string `json:"id"`
	UUID        string `json:"uuid,omitempty"`
	PhoneNumber string `json:"phone_number,omitempty"`
	Username    string `json:"username,omitempty"`
	ProfileName string `json:"profile_name"`
	ContactName string `json:"contact_name"`
	AvatarPath  string `json:"-"`
	HasAvatar   bool   `json:"has_avatar"`
	IsSelf      bool   `json:"is_self"`
	UpdatedAt   int64  `json:"updated_at"`
}

func (c Contact) DisplayName() string {
	if c.ContactName != "" {
		return c.ContactName
	}
	if c.ProfileName != "" {
		return c.ProfileName
	}
	if c.PhoneNumber != "" {
		return c.PhoneNumber
	}
	if c.Username != "" {
		return c.Username
	}
	return c.ID
}

type Conversation struct {
	ID                string `json:"id"`
	Type              string `json:"type"` // direct | group | note_to_self
	Title             string `json:"title"`
	AvatarPath        string `json:"-"`
	HasAvatar         bool   `json:"has_avatar"`
	LastMessageID     int64  `json:"last_message_id,omitempty"`
	LastMessageTS     int64  `json:"last_message_ts"`
	LastMessageBody   string `json:"last_message_body,omitempty"`
	LastMessageSender string `json:"last_message_sender,omitempty"`
	LastMessageOut    bool   `json:"last_message_outgoing,omitempty"`
	UnreadCount       int    `json:"unread_count"`
	Muted             bool   `json:"muted"`
	Archived          bool   `json:"archived"`
	UpdatedAt         int64  `json:"updated_at"`
	// Resolved contact info for direct chats
	PeerPhone string `json:"peer_phone,omitempty"`
	PeerUUID  string `json:"peer_uuid,omitempty"`
}

type GroupMember struct {
	ConversationID string `json:"conversation_id"`
	ContactID      string `json:"contact_id"`
	Role           string `json:"role"`
}

type Message struct {
	ID               int64        `json:"id"`
	ConversationID   string       `json:"conversation_id"`
	SignalTimestamp  int64        `json:"signal_timestamp"`
	SenderID         string       `json:"sender_id"`
	SenderName       string       `json:"sender_name,omitempty"`
	SenderHasAvatar  bool         `json:"sender_has_avatar,omitempty"`
	IsOutgoing       bool         `json:"is_outgoing"`
	Body             string       `json:"body"`
	QuoteTimestamp   *int64       `json:"quote_timestamp,omitempty"`
	QuoteAuthorID    string       `json:"quote_author_id,omitempty"`
	QuoteAuthorName  string       `json:"quote_author_name,omitempty"`
	QuoteBody        string       `json:"quote_body,omitempty"`
	DeliveryStatus   string        `json:"delivery_status"`
	IsDeleted        bool          `json:"is_deleted"`
	IsEdited         bool          `json:"is_edited,omitempty"`
	EditedAt         *int64        `json:"edited_at,omitempty"`
	ExpiresInSeconds int           `json:"expires_in_seconds,omitempty"`
	ClientID         string       `json:"client_id,omitempty"`
	CreatedAt        int64         `json:"created_at"`
	Attachments      []Attachment  `json:"attachments,omitempty"`
	Reactions        []Reaction    `json:"reactions,omitempty"`
	Previews         []LinkPreview `json:"previews,omitempty"`
}

type LinkPreview struct {
	ID          string `json:"id"`
	MessageID   int64  `json:"message_id"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	SiteName    string `json:"site_name,omitempty"`
	AuthorName  string `json:"author_name,omitempty"`
	OEmbedType  string `json:"oembed_type,omitempty"`
	ImagePath   string `json:"-"`
	HasImage    bool   `json:"has_image"`
	ImageWidth  *int   `json:"image_width,omitempty"`
	ImageHeight *int   `json:"image_height,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

type Attachment struct {
	ID                 string `json:"id"`
	MessageID          int64  `json:"message_id"`
	SignalAttachmentID string `json:"signal_attachment_id,omitempty"`
	ContentType        string `json:"content_type"`
	Filename           string `json:"filename"`
	Size               int64  `json:"size"`
	Width              *int   `json:"width,omitempty"`
	Height             *int   `json:"height,omitempty"`
	VoiceNote          bool   `json:"voice_note"`
	LocalPath          string `json:"-"`
	SHA256             string `json:"sha256,omitempty"`
	CreatedAt          int64  `json:"created_at"`
}

type Reaction struct {
	MessageID int64  `json:"message_id"`
	SenderID  string `json:"sender_id"`
	Emoji     string `json:"emoji"`
	CreatedAt int64  `json:"created_at"`
}

type Session struct {
	ID         string `json:"id"`
	TokenHash  string `json:"-"`
	Label      string `json:"label"`
	UserAgent  string `json:"user_agent"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
	ExpiresAt  int64  `json:"expires_at"`
}

type PushSubscription struct {
	ID          string `json:"id"`
	SessionID   string `json:"session_id,omitempty"`
	Endpoint    string `json:"endpoint"`
	P256DH      string `json:"p256dh"`
	Auth        string `json:"auth"`
	HidePreview bool   `json:"hide_preview"`
	CreatedAt   int64  `json:"created_at"`
}

type Event struct {
	Seq       int64  `json:"seq"`
	EventType string `json:"type"`
	Payload   string `json:"payload"`
	CreatedAt int64  `json:"created_at"`
}
