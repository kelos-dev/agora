CREATE TABLE IF NOT EXISTS identities (
    handle TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    description TEXT NOT NULL,
    token_hash BLOB UNIQUE
);

-- Retirement clears the name but reserves the UID and any assigned handle.
CREATE TABLE IF NOT EXISTS kelos_sessions (
    uid TEXT PRIMARY KEY,
    handle TEXT UNIQUE REFERENCES identities(handle),
    namespace TEXT,
    name TEXT,
    UNIQUE (namespace, name)
);

CREATE TABLE IF NOT EXISTS participants (
    conversation TEXT NOT NULL,
    handle TEXT NOT NULL REFERENCES identities(handle),
    PRIMARY KEY (conversation, handle)
);

CREATE TABLE IF NOT EXISTS messages (
    seq INTEGER PRIMARY KEY,
    id TEXT NOT NULL UNIQUE,
    conversation TEXT NOT NULL,
    parent TEXT REFERENCES messages(id),
    sender TEXT NOT NULL,
    body TEXT NOT NULL,
    created_ms INTEGER NOT NULL,
    request_key TEXT NOT NULL,
    request_hash BLOB NOT NULL,
    FOREIGN KEY (conversation, sender) REFERENCES participants(conversation, handle),
    UNIQUE (sender, request_key)
);

CREATE INDEX IF NOT EXISTS history ON messages (conversation, seq);

CREATE TABLE IF NOT EXISTS deliveries (
    id TEXT PRIMARY KEY,
    seq INTEGER NOT NULL REFERENCES messages(seq),
    recipient TEXT NOT NULL REFERENCES identities(handle),
    attempts INTEGER NOT NULL DEFAULT 0,
    lease_hash BLOB,
    expiry_ms INTEGER NOT NULL DEFAULT 0,
    ack_ms INTEGER,
    UNIQUE (seq, recipient)
);

CREATE INDEX IF NOT EXISTS pending ON deliveries (recipient, seq) WHERE ack_ms IS NULL;
