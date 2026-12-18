BEGIN;
ALTER TABLE wholesaler_offers ADD COLUMN currency text NOT NULL DEFAULT 'TJS' CHECK (currency IN ('TJS','USD'));
ALTER TABLE order_items ADD COLUMN expiry_date date;

CREATE TABLE web_sessions (
    token_hash bytea PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
CREATE INDEX web_sessions_expiry ON web_sessions (expires_at);

CREATE TABLE phone_challenges (
    phone text PRIMARY KEY,
    code_hash bytea NOT NULL,
    sent_at timestamptz NOT NULL DEFAULT now(),
    attempts smallint NOT NULL DEFAULT 0
);

CREATE TABLE login_limits (
    identifier text PRIMARY KEY,
    started_at timestamptz NOT NULL DEFAULT now(),
    hits integer NOT NULL DEFAULT 1
);
COMMIT;
