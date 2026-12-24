import { Help } from "./Help";
import type { AutoRoute } from "./api";

type Session = NonNullable<AutoRoute["session"]>;

/**
 * Session hold of a semantic or complexity router (auto_route.session,
 * auto_route_session_hold): a session stays where its earlier requests were
 * served. Every field is optional, with the server's default as placeholder.
 */
export function ModelSessionHoldFields({
  auto,
  enabled,
  update,
}: {
  auto: AutoRoute;
  enabled: boolean;
  update: (next: Partial<AutoRoute>) => void;
}) {
  const session = auto.session;
  const tiered = auto.strategy === "complexity";
  const set = (next: Partial<Session>) => {
    const merged: Session = { ...session, ...next };
    for (const key of Object.keys(merged) as (keyof Session)[]) {
      if (merged[key] === undefined || merged[key] === "") delete merged[key];
    }
    update({ session: merged });
  };
  return (
    <fieldset aria-label="Session hold">
      <legend>Session hold</legend>
      <label>
        <input
          type="checkbox"
          checked={Boolean(session)}
          disabled={!enabled && !session}
          onChange={(e) =>
            update({ session: e.target.checked ? {} : undefined })
          }
        />
        Keep a session on the {tiered ? "tier" : "route"} that served it{" "}
        <small>
          {enabled
            ? "(it never routes down while the hold lives, so the provider's prompt cache stays warm; a request without the session header is judged alone)"
            : "(session hold disabled: auto_route_session_hold)"}
        </small>
      </label>
      {session && (
        <>
          <label>
            Mode
            <select
              value={session.mode || (tiered ? "hold_highest" : "pin_first")}
              onChange={(e) => set({ mode: e.target.value as Session["mode"] })}
            >
              {tiered && (
                <option value="hold_highest">
                  Highest tier the session reached
                </option>
              )}
              <option value="pin_first">
                First {tiered ? "tier" : "route"} decided for the session
              </option>
            </select>
          </label>
          <div className="field-with-help">
            <label>
              Session header{" "}
              <input
                value={session.header ?? ""}
                maxLength={64}
                placeholder="X-Gateway-Session-Id"
                onChange={(e) => set({ header: e.target.value })}
              />
            </label>
            <Help>(letters, digits and dashes; one value per session)</Help>
          </div>
          <label>
            Hold lifetime after the last request <small>(1m to 24h)</small>
            <input
              value={session.ttl ?? ""}
              placeholder="1h"
              onChange={(e) => set({ ttl: e.target.value })}
            />
          </label>
          <label>
            Sessions tracked per replica <small>(100 to 100000)</small>
            <input
              type="number"
              min={100}
              max={100000}
              value={session.max_entries ?? ""}
              placeholder="10000"
              onChange={(e) =>
                set({
                  max_entries: e.target.value
                    ? Number(e.target.value)
                    : undefined,
                })
              }
            />
          </label>
        </>
      )}
    </fieldset>
  );
}

export type SessionHoldAliasStatus = {
  alias: string;
  strategy: "semantic" | "complexity";
  mode: "hold_highest" | "pin_first";
  header: string;
  ttl_seconds: number;
  max_entries: number;
  sessions: number;
  stateless_requests: number;
  evictions: number;
  expired: number;
};

/** Sessions held by semantic and complexity routers on the answering replica. */
export function SessionHoldStatus({
  items,
}: {
  items: SessionHoldAliasStatus[];
}) {
  return (
    <section aria-label="Auto-route session holds">
      <h4>Auto-route session holds</h4>
      {!items.length && (
        <p className="list-empty">No auto-routed alias holds sessions.</p>
      )}
      {items.map((alias) => (
        <div className="setting-row" key={alias.alias}>
          <div>
            <strong>
              {alias.alias} · {alias.mode} · session header {alias.header} ·{" "}
              {alias.sessions}/{alias.max_entries} sessions held
            </strong>
            <small>
              {alias.strategy} · lifetime {alias.ttl_seconds}s after the last
              request · {alias.stateless_requests} requests without a session
              (not held) · {alias.evictions} evicted · {alias.expired} expired
            </small>
          </div>
        </div>
      ))}
    </section>
  );
}
