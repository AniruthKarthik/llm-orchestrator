CREATE TABLE workspace_members (
    id text PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('user', 'service', 'sso')),
    role text NOT NULL CHECK (role IN ('reader', 'builder', 'operator', 'approver')),
    subject_digest text UNIQUE,
    CHECK ((kind = 'sso') = (subject_digest IS NOT NULL)),
    key_digest text NOT NULL UNIQUE
);
