-- m7gtw.com Functions storage, D1 database m7gtw-site.
-- Applied with `wrangler d1 migrations apply m7gtw-site --remote` by
-- the site deploy workflow (.github/workflows/deploy-site.yml). Nothing here holds a visitor's IP address or an
-- m7 ai question: buckets and refusals keep keyed hashes only.

-- Contact form submissions. The analytics columns follow the analytics contract
-- (site/analytics/contract/contact-analytics.sql).
CREATE TABLE contact_submission (
  id               INTEGER PRIMARY KEY,
  created_at       TEXT    NOT NULL,
  lang             TEXT    NOT NULL CHECK (lang IN ('en', 'pt-BR')),
  name             TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  email            TEXT    NOT NULL CHECK (length(email) BETWEEN 3 AND 254),
  message          TEXT    NOT NULL CHECK (length(message) BETWEEN 10 AND 4000),
  notified         TEXT    CHECK (notified IS NULL OR notified IN ('sent', 'failed')),
  analytics_opt_in INTEGER NOT NULL DEFAULT 0 CHECK (analytics_opt_in IN (0, 1)),
  analytics_ref    TEXT    UNIQUE
                   CHECK (analytics_ref IS NULL OR (length(analytics_ref) = 24 AND substr(analytics_ref, 1, 2) = 'c_'
                          AND NOT substr(analytics_ref, 3) GLOB '*[^A-Za-z0-9]*')),
  CHECK (analytics_opt_in = 1 OR analytics_ref IS NULL)
);
CREATE INDEX contact_submission_created ON contact_submission (created_at);

-- Fixed-window rate limits: bucket = kind, window, keyed hash of the
-- connection and day, window number.
CREATE TABLE rate_bucket (
  bucket     TEXT    PRIMARY KEY,
  hits       INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX rate_bucket_expires ON rate_bucket (expires_at);

-- Daily counters: m7 ai model calls (the spend ceiling), answers, refusals,
-- errors, contact messages.
CREATE TABLE daily_usage (
  day   TEXT    NOT NULL,
  kind  TEXT    NOT NULL,
  count INTEGER NOT NULL,
  PRIMARY KEY (day, kind)
);

-- Refused m7 ai questions: the reason and a keyed hash, never the text.
CREATE TABLE ask_refusal (
  id     INTEGER PRIMARY KEY,
  day    TEXT NOT NULL,
  reason TEXT NOT NULL,
  q_hash TEXT NOT NULL
);
CREATE INDEX ask_refusal_day ON ask_refusal (day);

-- The m7 ai knowledge index: the published documentation, split by
-- section (site/scripts/build-knowledge.mjs), searched lexically.
CREATE VIRTUAL TABLE kb USING fts5(path UNINDEXED, title, heading, body, tokenize = 'porter unicode61 remove_diacritics 2');
CREATE TABLE kb_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
