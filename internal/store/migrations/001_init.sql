CREATE TABLE IF NOT EXISTS kv_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Canonical identity table: id is ACI UUID when known, otherwise E.164 phone number.
CREATE TABLE IF NOT EXISTS contacts (
    id            TEXT PRIMARY KEY,
    uuid          TEXT UNIQUE,
    phone_number  TEXT UNIQUE,
    username      TEXT,
    profile_name  TEXT NOT NULL DEFAULT '',
    contact_name  TEXT NOT NULL DEFAULT '',
    avatar_path   TEXT,
    is_self       INTEGER NOT NULL DEFAULT 0,
    updated_at    INTEGER NOT NULL
);

-- id is contact.id for direct chats, or base64 groupId for group chats.
CREATE TABLE IF NOT EXISTS conversations (
    id                 TEXT PRIMARY KEY,
    type               TEXT NOT NULL CHECK (type IN ('direct', 'group', 'note_to_self')),
    title              TEXT NOT NULL DEFAULT '',
    avatar_path        TEXT,
    last_message_id    INTEGER,
    last_message_ts    INTEGER NOT NULL DEFAULT 0,
    unread_count       INTEGER NOT NULL DEFAULT 0,
    muted              INTEGER NOT NULL DEFAULT 0,
    archived           INTEGER NOT NULL DEFAULT 0,
    updated_at         INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS group_members (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    contact_id      TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
    role            TEXT NOT NULL DEFAULT 'member',
    PRIMARY KEY (conversation_id, contact_id)
);

CREATE TABLE IF NOT EXISTS messages (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id    TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    signal_timestamp   INTEGER NOT NULL,
    sender_id          TEXT NOT NULL,
    is_outgoing        INTEGER NOT NULL DEFAULT 0,
    body               TEXT NOT NULL DEFAULT '',
    quote_timestamp    INTEGER,
    quote_author_id    TEXT,
    quote_body         TEXT,
    delivery_status    TEXT NOT NULL DEFAULT 'sent'
                       CHECK (delivery_status IN ('sending','sent','delivered','read','viewed','failed')),
    is_deleted         INTEGER NOT NULL DEFAULT 0,
    expires_in_seconds INTEGER NOT NULL DEFAULT 0,
    client_id          TEXT,
    created_at         INTEGER NOT NULL,
    UNIQUE (conversation_id, signal_timestamp, sender_id)
);
CREATE INDEX IF NOT EXISTS idx_messages_conv_ts ON messages(conversation_id, signal_timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_messages_signal_ts ON messages(signal_timestamp);

CREATE TABLE IF NOT EXISTS attachments (
    id                   TEXT PRIMARY KEY,
    message_id           INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    signal_attachment_id TEXT,
    content_type         TEXT NOT NULL,
    filename             TEXT NOT NULL DEFAULT '',
    size                 INTEGER NOT NULL DEFAULT 0,
    width                INTEGER,
    height               INTEGER,
    voice_note           INTEGER NOT NULL DEFAULT 0,
    local_path           TEXT NOT NULL,
    sha256               TEXT NOT NULL,
    created_at           INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_attachments_msg ON attachments(message_id);

CREATE TABLE IF NOT EXISTS reactions (
    message_id   INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    sender_id    TEXT NOT NULL,
    emoji        TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    PRIMARY KEY (message_id, sender_id)
);

CREATE TABLE IF NOT EXISTS sessions (
    id           TEXT PRIMARY KEY,
    token_hash   TEXT NOT NULL UNIQUE,
    label        TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS push_subscriptions (
    id           TEXT PRIMARY KEY,
    session_id   TEXT REFERENCES sessions(id) ON DELETE CASCADE,
    endpoint     TEXT NOT NULL UNIQUE,
    p256dh       TEXT NOT NULL,
    auth         TEXT NOT NULL,
    hide_preview INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL
);

-- Append-only event log for WebSocket cursor catch-up (pruned periodically, e.g. 7 days)
CREATE TABLE IF NOT EXISTS event_log (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    event_type TEXT NOT NULL,
    payload    TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_event_log_created_at ON event_log(created_at);
