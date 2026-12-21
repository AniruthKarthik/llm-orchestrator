CREATE TABLE voice_sessions (
    call_id TEXT PRIMARY KEY,
    provider TEXT NOT NULL DEFAULT 'generic',
    external_user_id TEXT NOT NULL,
    member_id TEXT NOT NULL,
    room_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    consent_granted BOOLEAN NOT NULL DEFAULT false,
    consent_recorded_at TIMESTAMPTZ,
    retention_expires_at TIMESTAMPTZ NOT NULL,
    goal_run_id TEXT NOT NULL DEFAULT '',
    transcript TEXT NOT NULL DEFAULT '',
    response_text TEXT NOT NULL DEFAULT '',
    handoff_target TEXT NOT NULL DEFAULT '',
    handoff_reason TEXT NOT NULL DEFAULT '',
    audio_file_id TEXT NOT NULL DEFAULT '',
    audio_file_version INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX voice_sessions_retention_idx ON voice_sessions (retention_expires_at);
CREATE INDEX voice_sessions_member_idx ON voice_sessions (member_id);
