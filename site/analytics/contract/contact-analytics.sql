-- Contract between the contact form and analytics, for D1.
--
-- Only a visitor who ticks the form's unticked opt-in box is linked to the
-- analytics of that visit. The contact Worker then mints an opaque reference,
-- stores it with the submission, and returns it to the page, which calls
-- analytics.identifyContact(ref). Umami receives only the reference, as the
-- session property `contact_ref`; the e-mail, the name and the message never
-- leave D1. Reading a contact's journey means looking the reference up here
-- and filtering Umami's sessions by `contact_ref`.
--
-- The reference format is fixed: "c_" followed by 22 base-62 characters
-- (about 131 bits from crypto.getRandomValues), never derived from the
-- e-mail or any other field, so it cannot be reversed or guessed. The client
-- refuses any other shape (CONTACT_REF in site/analytics/src/client.ts).
--
-- The contact form owns the full table; these are the columns and rules
-- analytics depends on.

CREATE TABLE IF NOT EXISTS contact_submission (
  id             INTEGER PRIMARY KEY,
  created_at     TEXT    NOT NULL,               -- ISO 8601, UTC
  -- ... the form's own fields ...
  analytics_opt_in INTEGER NOT NULL DEFAULT 0 CHECK (analytics_opt_in IN (0, 1)),
  -- Set only when analytics_opt_in = 1; NULL otherwise.
  analytics_ref  TEXT    UNIQUE
                 CHECK (analytics_ref IS NULL OR (length(analytics_ref) = 24 AND substr(analytics_ref, 1, 2) = 'c_'
                        AND NOT substr(analytics_ref, 3) GLOB '*[^A-Za-z0-9]*')),
  CHECK (analytics_opt_in = 1 OR analytics_ref IS NULL)
);

-- Erasure: deleting a submission (a data-subject request) deletes the only
-- link between the person and the reference; the Umami session keeps an
-- opaque value that no longer points to anyone.
