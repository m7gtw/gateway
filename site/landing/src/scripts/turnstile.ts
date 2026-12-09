// Cloudflare Turnstile for m7 ai and the contact form, loaded only
// when a visitor starts using one of them, so the first view requests
// nothing from another origin. Each question or message takes a fresh
// single-use token (execute on submit); the server verifies it, with its
// action and hostname, before anything else runs.
import { TURNSTILE_SITE_KEY, TURNSTILE_TEST_SITE_KEY } from "../config";

interface TurnstileApi {
  render(el: HTMLElement, options: Record<string, unknown>): string;
  execute(idOrEl: string | HTMLElement): void;
  reset(id: string): void;
}
declare global {
  interface Window {
    turnstile?: TurnstileApi;
  }
}

const local = ["localhost", "127.0.0.1"].includes(location.hostname);
const siteKey = local ? TURNSTILE_TEST_SITE_KEY : TURNSTILE_SITE_KEY;
let api: Promise<TurnstileApi> | null = null;

export function load(): Promise<TurnstileApi> {
  api ??= new Promise<TurnstileApi>((resolve, reject) => {
    if (window.turnstile) return resolve(window.turnstile);
    const s = document.createElement("script");
    s.src = "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit";
    s.async = true;
    s.addEventListener("load", () => (window.turnstile ? resolve(window.turnstile) : reject(new Error("turnstile"))));
    s.addEventListener("error", () => {
      api = null;
      reject(new Error("turnstile"));
    });
    document.head.appendChild(s);
  });
  return api;
}

export interface Challenge {
  /** A fresh token, or null when the check failed or timed out. */
  token(): Promise<string | null>;
}

export async function challenge(el: HTMLElement, action: "ask" | "contact"): Promise<Challenge> {
  const ts = await load();
  let pending: ((token: string | null) => void) | null = null;
  const settle = (token: string | null) => {
    pending?.(token);
    pending = null;
  };
  el.querySelector(".c-ts-ph")?.remove();
  const id = ts.render(el, {
    sitekey: siteKey,
    action,
    theme: document.documentElement.dataset.theme === "light" ? "light" : "dark",
    language: "en",
    appearance: "interaction-only",
    execution: "execute",
    size: "flexible",
    "refresh-expired": "manual",
    callback: (token: string) => settle(token),
    "error-callback": () => {
      settle(null);
      return true;
    },
    "expired-callback": () => settle(null),
    "timeout-callback": () => settle(null),
  });
  return {
    token() {
      settle(null);
      return new Promise((resolve) => {
        const timer = setTimeout(() => settle(null), 45000);
        pending = (token) => {
          clearTimeout(timer);
          resolve(token);
        };
        ts.reset(id);
        ts.execute(id);
      });
    },
  };
}
