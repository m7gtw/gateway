// Pages Function for /api/ask; the logic is in site/api/ask.ts.
import { handleAsk } from "../../api/ask.ts";
import type { Env } from "../../api/env.ts";

export const onRequest = (ctx: { request: Request; env: Env; waitUntil(p: Promise<unknown>): void }) =>
  handleAsk({ request: ctx.request, env: ctx.env, waitUntil: (p) => ctx.waitUntil(p) });
