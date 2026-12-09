// D1 access of the m7gtw.com Functions: every statement prepared with
// bound parameters, never a string built from input. Schema in
// site/migrations/.
import type { D1 } from "./env.ts";
import type { Excerpt } from "./prompt.ts";

/**
 * Counts one hit in a fixed window and returns the count after it. The
 * bucket names a window ("ask:10m:<hash>:<n>"), so old buckets simply stop
 * being written and are swept by `sweep`.
 */
export async function hit(db: D1, bucket: string, expiresAt: number): Promise<number> {
  const row = await db
    .prepare("INSERT INTO rate_bucket (bucket, hits, expires_at) VALUES (?1, 1, ?2) ON CONFLICT(bucket) DO UPDATE SET hits = hits + 1 RETURNING hits")
    .bind(bucket, expiresAt)
    .first<{ hits: number }>();
  return row?.hits ?? 1;
}

/** Retention, as the privacy page states it: buckets past their window, refusals after 90 days, messages after 12 months. */
export async function sweep(db: D1, now: number): Promise<void> {
  await db.prepare("DELETE FROM rate_bucket WHERE expires_at < ?1").bind(now).run();
  await db.prepare("DELETE FROM ask_refusal WHERE day < ?1").bind(new Date(now * 1000 - 90 * 86400000).toISOString().slice(0, 10)).run();
  await db.prepare("DELETE FROM contact_submission WHERE created_at < ?1").bind(new Date(now * 1000 - 365 * 86400000).toISOString()).run();
}

/** Runs the sweep on about one request in ten, off the response path. */
export function maybeSweep(db: D1, now: number, waitUntil: (p: Promise<unknown>) => void): void {
  if (Math.random() < 0.1) waitUntil(sweep(db, now).catch(() => undefined));
}

/** Today's count of a kind, without adding to it. */
export async function usage(db: D1, day: string, kind: string): Promise<number> {
  const row = await db.prepare("SELECT count FROM daily_usage WHERE day = ?1 AND kind = ?2").bind(day, kind).first<{ count: number }>();
  return row?.count ?? 0;
}

/** Adds one to today's count of a kind and returns the new count. */
export async function count(db: D1, day: string, kind: string, by = 1): Promise<number> {
  const row = await db
    .prepare("INSERT INTO daily_usage (day, kind, count) VALUES (?1, ?2, ?3) ON CONFLICT(day, kind) DO UPDATE SET count = count + ?3 RETURNING count")
    .bind(day, kind, by)
    .first<{ count: number }>();
  return row?.count ?? by;
}

export async function setUsage(db: D1, day: string, kind: string, value: number): Promise<void> {
  await db
    .prepare("INSERT INTO daily_usage (day, kind, count) VALUES (?1, ?2, ?3) ON CONFLICT(day, kind) DO UPDATE SET count = MAX(count, ?3)")
    .bind(day, kind, value)
    .run();
}

export async function logRefusal(db: D1, day: string, reason: string, hash: string): Promise<void> {
  await db.prepare("INSERT INTO ask_refusal (day, reason, q_hash) VALUES (?1, ?2, ?3)").bind(day, reason, hash.slice(0, 32)).run();
}

/** The best excerpts for an FTS5 MATCH expression (built by matchExpression: quoted [a-z0-9] terms only). */
export async function retrieve(db: D1, match: string, limit = 4): Promise<(Excerpt & { score: number })[]> {
  const { results } = await db
    .prepare("SELECT path, title, heading, body, bm25(kb, 0.0, 6.0, 3.0, 1.0) AS score FROM kb WHERE kb MATCH ?1 ORDER BY score LIMIT ?2")
    .bind(match, limit)
    .all<Excerpt & { score: number }>();
  return results;
}

/** The first sections of the overview page: what m7 ai grounds a greeting on. */
export async function overview(db: D1, limit = 4): Promise<(Excerpt & { score: number })[]> {
  const { results } = await db
    .prepare("SELECT path, title, heading, body, 0 AS score FROM kb WHERE path = '/docs/start/overview/' ORDER BY rowid LIMIT ?1")
    .bind(limit)
    .all<Excerpt & { score: number }>();
  return results;
}
