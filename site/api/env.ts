// Bindings and settings of the m7gtw.com Pages Functions. Bindings
// and plain settings are in site/wrangler.toml; secrets live in the Pages
// project's secret store only, never in the repository.

export interface D1Result<T> {
  results: T[];
}
export interface D1Statement {
  bind(...values: unknown[]): D1Statement;
  first<T = Record<string, unknown>>(): Promise<T | null>;
  all<T = Record<string, unknown>>(): Promise<D1Result<T>>;
  run(): Promise<unknown>;
}
export interface D1 {
  prepare(sql: string): D1Statement;
  batch(statements: D1Statement[]): Promise<unknown[]>;
}
export interface AiBinding {
  run(model: string, input: Record<string, unknown>): Promise<unknown>;
}

export interface Env {
  DB: D1;
  AI: AiBinding;
  /** Secret: the Turnstile widget's secret key. */
  TURNSTILE_SECRET?: string;
  /** Secret: the key of every hash this site keeps (IP buckets, refused questions). */
  IP_HASH_KEY?: string;
  /** m7 ai model calls per UTC day, all visitors together (default 120). */
  ASK_DAILY_LIMIT?: string;
  /** Contact messages stored per UTC day, all visitors together (default 100). */
  CONTACT_DAILY_LIMIT?: string;
  /** "local" admits localhost for `wrangler pages dev`; never set on Cloudflare. */
  EXTRA_HOSTS?: string;
  /** Contact notification through Cloudflare Email Sending (off until all three are set). */
  EMAIL_SENDING_TOKEN?: string;
  EMAIL_ACCOUNT_ID?: string;
  CONTACT_NOTIFY_FROM?: string;
  /** Recipient of the notification (default contact@m7gtw.com). */
  CONTACT_NOTIFY_TO?: string;
}

export const hostsOf = (env: Env) => (env.EXTRA_HOSTS || "").split(",").map((s) => s.trim()).filter(Boolean);
export const limitOf = (value: string | undefined, fallback: number) => {
  const n = Number(value);
  return Number.isInteger(n) && n >= 0 && n <= 100000 ? n : fallback;
};
