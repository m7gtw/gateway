---
title: Reindexing only what changed
description: How the m7 ai index on m7gtw.com went from a full reload on every deploy to writing only the sections whose text changed.
date: 2026-11-28
author: team
category: article
tags: [cloudflare, deploy, testing]
---

m7 ai, the assistant on m7gtw.com, answers from an index of the published documentation. Until 28 November 2026, every production deploy that changed the docs reloaded that index from scratch. Now a deploy writes only the sections whose text changed, and a deploy with no change writes nothing.

## Where the index lives

The site runs on Cloudflare's free plans. The index is a table in the D1 database `m7gtw-site`: `kb`, a full-text (FTS5) table with one row per section of the docs, holding its path, title, heading and text.

At build time, `site/scripts/build-knowledge.mjs` cuts the docs into those sections and writes them to `site/build/knowledge.json`, with one hash of the whole set. On a production deploy, the site deploy workflow compares that hash with the one stored in the table `kb_meta`. When they match, the index is left alone.

## What a full reload cost

Until that day, a changed hash meant: delete every row, then insert every row again. That is about 3,300 sections. An FTS5 insert also writes FTS5's own shadow tables, so each section cost more than one row written.

The free plan allows 100,000 rows written per day. On 2026-11-28 the day's deploys reached 79% of it, and Cloudflare sent a usage warning. A typo fixed on one docs page cost as much as rewriting the whole documentation.

## One hash per section

The fix starts with migration `site/migrations/0002_kb_section.sql`: a second table with one row per indexed section, keyed by the `kb` rowid, holding a hash of that section's content.

```sql
CREATE TABLE kb_section (rowid INTEGER PRIMARY KEY, h TEXT NOT NULL);
```

The hash is SHA-256 of the section's path, title, heading and body (`sectionHash` in `site/scripts/kb-diff.mjs`). When the index hash changed, the deploy reads every `rowid, h` pair from `kb_section` and the row count of `kb`, and the script then:

1. matches each new section with an existing row of the same hash, and keeps that row;
2. deletes the rows no new section matched, 200 rowids per statement;
3. inserts the new sections no row matched, with rowids after the highest one;
4. updates the stored hash and section count, and only when something changed.

::diagram[A production deploy compares the index hash with kb_meta. When they match, nothing is written. When they differ, it reads the per-section hashes from kb_section, and kb-diff.mjs writes only the difference.]{src="/blog/reindexing-only-what-changed/deploy-flow.svg" caption="What a production deploy does with the m7 ai index."}

Two identical sections count as two rows, so they stay two rows. When `kb` holds rows that `kb_section` does not describe, as an index loaded before this table existed does, the script replaces everything once and says so: its output reads `full reload` instead of `incremental`.

## Proving that no change writes nothing

The rule behind this is one of the repository's standing rules: every deploy, sync or load compares with what is already there and touches only the difference, and a second run with no change must write nothing.

`site/test/kbdiff.test.ts` checks that against a real SQLite database in memory (`node:sqlite`), with the same two migrations applied:

- a first load of 50 sections, then one changed section: one delete and one insert, and a full-text query finds the new text;
- the same sections again: zero statements;
- an index loaded before `kb_section` existed: replaced once, then compared;
- two identical sections: kept as two rows.

:::reproduce
From a clone of the repository, with Node.js 22 (the version the repository's CI pins):

```sh
node --test site/test/kbdiff.test.ts
```

The tests need no network and no Cloudflare account: the database is SQLite in memory.
:::

## What a docs change costs now

A docs change now costs a few rows per changed section instead of a full rewrite. Preview deploys never touch the database: they share it with production, so only a production run migrates it or changes the index.

The steps, the dashboard links and how to undo each part are in the maintainers' site notes.
