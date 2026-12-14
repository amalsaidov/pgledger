-- pgledger schema. Safe to run repeatedly (IF NOT EXISTS throughout).
-- Postings are append-only; balances are a locked cache derived from them.

CREATE TABLE IF NOT EXISTS pgledger_accounts (
    id             TEXT PRIMARY KEY,
    currency       TEXT     NOT NULL,
    kind           SMALLINT NOT NULL,
    allow_negative BOOLEAN  NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS pgledger_balances (
    account_id TEXT PRIMARY KEY REFERENCES pgledger_accounts(id),
    debits     BIGINT NOT NULL DEFAULT 0,
    credits    BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS pgledger_transactions (
    id              BIGSERIAL PRIMARY KEY,
    idempotency_key TEXT NOT NULL UNIQUE,
    fingerprint     TEXT NOT NULL,
    metadata        JSONB,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS pgledger_postings (
    id         BIGSERIAL PRIMARY KEY,
    tx_id      BIGINT NOT NULL REFERENCES pgledger_transactions(id),
    account_id TEXT   NOT NULL REFERENCES pgledger_accounts(id),
    amount     BIGINT NOT NULL CHECK (amount > 0),
    direction  SMALLINT NOT NULL CHECK (direction IN (0, 1)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS pgledger_postings_account_idx
    ON pgledger_postings (account_id, id DESC);
