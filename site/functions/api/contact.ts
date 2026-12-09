// Pages Function for /api/contact; the logic is in site/api/contact.ts.
import { handleContact } from "../../api/contact.ts";
import type { Env } from "../../api/env.ts";

export const onRequest = (ctx: { request: Request; env: Env; waitUntil(p: Promise<unknown>): void }) =>
  handleContact({ request: ctx.request, env: ctx.env, waitUntil: (p) => ctx.waitUntil(p) });
