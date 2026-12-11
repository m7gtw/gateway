-- One row per section of the m7 ai index (kb, FTS5), keyed by the kb rowid,
-- with the hash of its content. The site deploy workflow loads only the sections
-- whose hash changed (site/scripts/kb-diff.mjs) instead of deleting and
-- re-inserting all of them: every FTS5 insert also writes its shadow tables,
-- and a full reload per deploy took 79% of the free plan's 100,000 rows
-- written per day on 2026-11-28.
CREATE TABLE kb_section (rowid INTEGER PRIMARY KEY, h TEXT NOT NULL);
