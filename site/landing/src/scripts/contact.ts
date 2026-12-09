// The contact form: validates in the page, takes a fresh Turnstile
// token and posts JSON to /api/contact, which validates everything again.
// With the opt-in ticked, the server returns an opaque contact reference
// and this visit is linked to it in analytics; never the e-mail.
import type { Analytics } from "../../../analytics/src/index.ts";
import { COPY } from "../copy";
import { challenge, type Challenge } from "./turnstile";

const EMAIL = /^[^\s@]{1,64}@[^\s@]{1,190}\.[^\s@]{2,63}$/;
let controller: { submit(): Promise<void> } | null = null;

export function mount(form: HTMLFormElement, analytics: Analytics) {
  if (controller) return controller;
  const t = COPY.contact;
  const status = form.querySelector<HTMLElement>("[data-m7-contact-status]")!;
  const slot = form.querySelector<HTMLElement>("[data-m7-contact-challenge]")!;
  const button = form.querySelector<HTMLButtonElement>('button[type="submit"]')!;
  let check: Promise<Challenge> | null = challenge(slot, "contact").catch(() => {
    check = null;
    return null as never;
  });
  let busy = false;
  const show = (text: string, ok = false) => {
    status.hidden = false;
    status.textContent = text;
    status.classList.toggle("ok", ok);
  };
  controller = {
    async submit() {
      if (busy) return;
      const data = new FormData(form);
      const body = {
        name: String(data.get("name") || "").trim(),
        email: String(data.get("email") || "").trim(),
        message: String(data.get("message") || "").trim(),
        website: String(data.get("website") || ""),
        opt_in: data.get("opt_in") === "on",
        lang: "en",
      };
      if (!body.name || body.name.length > 100 || !EMAIL.test(body.email) || body.message.length < 10 || body.message.length > 4000) {
        show(t.errors.invalid);
        return;
      }
      busy = true;
      button.disabled = true;
      show(t.sending);
      let outcome: "sent" | "error" = "error";
      try {
        check ??= challenge(slot, "contact");
        const c = await check;
        const token = c ? await c.token() : null;
        if (!token) {
          show(t.errors.challenge);
          return;
        }
        const res = await fetch("/api/contact", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ ...body, token }),
        });
        const reply = (await res.json().catch(() => ({}))) as { ok?: boolean; ref?: string; error?: string };
        if (res.ok && reply.ok) {
          outcome = "sent";
          if (body.opt_in && reply.ref) analytics.identifyContact(reply.ref);
          form.reset();
          show(t.sent, true);
        } else if (reply.error === "invalid") show(t.errors.invalid);
        else if (reply.error === "challenge") show(t.errors.challenge);
        else if (reply.error === "rate_limited") show(t.errors.limited);
        else show(t.errors.error);
      } catch {
        show(t.errors.error);
      } finally {
        busy = false;
        button.disabled = false;
        analytics.track("contact_submit", { outcome, opt_in: body.opt_in });
      }
    },
  };
  return controller;
}
