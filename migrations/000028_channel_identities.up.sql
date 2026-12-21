CREATE TABLE channel_identities (
    channel TEXT NOT NULL,
    external_user_id TEXT NOT NULL,
    member_id TEXT NOT NULL,
    allowed_channels JSONB NOT NULL DEFAULT '[]',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (channel, external_user_id)
);

CREATE TABLE channel_deliveries (
    channel TEXT NOT NULL,
    delivery_id TEXT NOT NULL,
    status TEXT NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (channel, delivery_id)
);

