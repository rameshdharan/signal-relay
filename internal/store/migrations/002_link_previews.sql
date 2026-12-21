CREATE TABLE IF NOT EXISTS message_previews (
    id            TEXT PRIMARY KEY,
    message_id    INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    url           TEXT NOT NULL,
    title         TEXT NOT NULL DEFAULT '',
    description   TEXT NOT NULL DEFAULT '',
    site_name     TEXT NOT NULL DEFAULT '',
    author_name   TEXT NOT NULL DEFAULT '',
    oembed_type   TEXT NOT NULL DEFAULT '',
    image_path    TEXT,
    image_width   INTEGER,
    image_height  INTEGER,
    created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_message_previews_msg ON message_previews(message_id);
