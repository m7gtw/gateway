// Consent for the persistent first-party visitor ID.
//
// Every visit is measured anonymously and cookieless, without asking: Umami
// keeps no IP and derives a session from a salted hash that rotates monthly.
// The banner asks only about one extra: a random visitor ID kept in this
// browser's own storage and sent to our Umami only, so a returning visitor
// and a campaign that converts days later can be measured. Declining keeps
// the visit anonymous and changes nothing else on the page.

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export type ConsentChoice = "granted" | "denied";
export type ConsentState = ConsentChoice | "unset";

export const CONSENT_KEY = "m7.analytics.consent";
export const VISITOR_KEY = "m7.analytics.visitor";
/** Bump to ask everyone again after a material change of what is collected. */
export const CONSENT_VERSION = 1;

const VISITOR_ID = /^v_[A-Za-z0-9]{22}$/;
const ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";

/** Random visitor ID: "v_" and 22 base-62 characters (about 131 bits). */
export function newVisitorId(random: (bytes: Uint8Array<ArrayBuffer>) => Uint8Array<ArrayBuffer>): string {
  let out = "v_";
  while (out.length < 24) {
    const bytes = random(new Uint8Array(32));
    for (const b of bytes) {
      // 248 = 4 * 62: rejecting the rest keeps every character equally likely.
      if (b < 248 && out.length < 24) out += ALPHABET[b % 62];
    }
  }
  return out;
}

function safe<T>(fn: () => T, fallback: T): T {
  try {
    return fn();
  } catch {
    return fallback;
  }
}

export interface ConsentStore {
  state(): ConsentState;
  /** The visitor ID, only while consent is granted. */
  visitorId(): string | undefined;
  /** Records the choice; granting creates the ID, declining deletes it. */
  set(choice: ConsentChoice): string | undefined;
  subscribe(listener: (state: ConsentState) => void): () => void;
}

/**
 * Consent kept in the visitor's own storage. Storage that throws (private
 * modes, blocked site data) behaves as "unset" and never breaks the page;
 * the banner then shows again on the next page.
 */
export function createConsentStore(
  storage: StorageLike | null,
  random: (bytes: Uint8Array<ArrayBuffer>) => Uint8Array<ArrayBuffer>,
  today: () => string = () => new Date().toISOString().slice(0, 10),
): ConsentStore {
  const listeners = new Set<(state: ConsentState) => void>();
  let memory: ConsentState = "unset";

  const read = (): ConsentState => {
    if (!storage) return memory;
    const raw = safe(() => storage.getItem(CONSENT_KEY), null);
    if (!raw) return memory;
    const parsed = safe(() => JSON.parse(raw) as { v?: unknown; choice?: unknown }, null);
    if (!parsed || parsed.v !== CONSENT_VERSION) return "unset";
    return parsed.choice === "granted" || parsed.choice === "denied" ? parsed.choice : "unset";
  };

  return {
    state: read,
    visitorId() {
      if (read() !== "granted" || !storage) return undefined;
      const id = safe(() => storage.getItem(VISITOR_KEY), null);
      return id && VISITOR_ID.test(id) ? id : undefined;
    },
    set(choice) {
      memory = choice;
      let id: string | undefined;
      if (storage) {
        safe(() => storage.setItem(CONSENT_KEY, JSON.stringify({ v: CONSENT_VERSION, choice, at: today() })), undefined);
        if (choice === "granted") {
          const existing = safe(() => storage.getItem(VISITOR_KEY), null);
          id = existing && VISITOR_ID.test(existing) ? existing : newVisitorId(random);
          safe(() => storage.setItem(VISITOR_KEY, id as string), undefined);
        } else {
          safe(() => storage.removeItem(VISITOR_KEY), undefined);
        }
      }
      for (const l of listeners) safe(() => l(choice), undefined);
      return id;
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}
