import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { formatUSD } from "./format";
import "./QuotaFinancePage.css";
import "./QuotaManualRelease.css";

// Audited manual release of an unknown reservation
// (features.quota_manual_release, permission quota_reservations:release).
// Presentation only: the server checks the permission, the organization and
// every reservation again, and records each release.

type ReleasedWindow = {
  subject: string;
  subject_id: string;
  dimension: string;
  window_start: string;
  amount: number;
  amount_usd?: string;
  open: boolean;
};
type UnknownReservation = {
  id: string;
  request_id: string;
  organization_id: string;
  team_id: string;
  key_id: string;
  model: string;
  provider_id: string;
  upstream_model: string;
  reserved_tokens: number;
  reserved_usd: string;
  budget_applied: boolean;
  created_at: string;
  releasable: boolean;
  blocked?: string;
  windows: ReleasedWindow[];
};
type UnknownPage = {
  items: UnknownReservation[];
  total: number;
  limit: number;
  offset: number;
  version: number;
  confirmation: string;
  max_per_release: number;
  notice: string;
};
type ManualRelease = {
  reservation_id: string;
  operation_id: string;
  team_id: string;
  model: string;
  provider_id: string;
  reason: string;
  reserved_tokens: number;
  reserved_usd: string;
  budget_applied: boolean;
  windows: ReleasedWindow[];
  actor: string;
  released_at: string;
  /** A provider charge attested after the release, if one was. */
  charge?: {
    charged_usd: string;
    windows_applied: number;
    windows_skipped: number;
    applied_at: string;
  };
};

const blockedText: Record<string, string> = {
  measurement_available:
    "Has a validated measurement: settle it with the measurement reconciliation",
  charge_reconciled: "An attested provider charge already owns its budget",
  outside_organization:
    "Also holds a ceiling set above your organization: the global administrator releases it",
};
const allFilters = [
  ["organization_id", "Organization ID"],
  ["team_id", "Team ID"],
  ["key_id", "Key ID"],
  ["provider_id", "Provider ID"],
  ["model", "Model alias"],
] as const;
type FilterKey = (typeof allFilters)[number][0];
const noFilters: Record<FilterKey, string> = {
  organization_id: "",
  team_id: "",
  key_id: "",
  provider_id: "",
  model: "",
};
const pageSize = 50;

// The server refuses a reason outside one line of 10 to 500 characters.
function validReason(reason: string): boolean {
  const length = [...reason].length;
  return length >= 10 && length <= 500 && !/\p{Cc}/u.test(reason);
}
function validPage(value: unknown): value is UnknownPage {
  const page = value as UnknownPage;
  return (
    !!page &&
    Array.isArray(page.items) &&
    page.items.every((item) => item && Array.isArray(item.windows)) &&
    Number.isSafeInteger(page.version) &&
    typeof page.confirmation === "string"
  );
}

const when = (value: string) =>
  new Date(value).toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
const amount = (item: { reserved_usd: string; budget_applied: boolean }) =>
  item.budget_applied ? formatUSD(item.reserved_usd) : "Tokens only";

export function manualReleaseAllowed(config: Config): boolean {
  return (
    !!config.features.quota_finance &&
    !!config.features.quota_manual_release &&
    can(config, "quota_reservations:release")
  );
}

// The screen belongs to one session: a change of role, user, organization,
// permissions or flags starts it again, so nothing of the previous session
// (rows, selection, a typed reason) is carried over. Without the flags or
// the permission it is not rendered at all.
export function QuotaManualRelease({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  if (!manualReleaseAllowed(config)) return null;
  const session = JSON.stringify([
    config.admin_role,
    config.admin_user_id,
    config.admin_organization_id,
    config.permissions,
    config.viewer_team_ids,
  ]);
  return <ManualReleaseSession key={session} config={config} csrf={csrf} />;
}

function ManualReleaseSession({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  // An organization admin is confined to its organization by the server.
  const filters = allFilters.filter(
    ([key]) => key !== "organization_id" || !config.admin_organization_id,
  );
  const [page, setPage] = useState<UnknownPage | null>(null);
  const [trail, setTrail] = useState<ManualRelease[]>([]);
  const [draft, setDraft] = useState(noFilters);
  const [applied, setApplied] = useState(noFilters);
  const [offset, setOffset] = useState(0);
  const [epoch, setEpoch] = useState(0);
  const [selected, setSelected] = useState<string[]>([]);
  const [reason, setReason] = useState("");
  const [understood, setUnderstood] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [trailError, setTrailError] = useState("");
  const [releaseError, setReleaseError] = useState("");
  const [message, setMessage] = useState("");
  const sequence = useRef(0);

  useEffect(() => {
    const token = ++sequence.current;
    const query = new URLSearchParams({
      limit: String(pageSize),
      offset: String(offset),
    });
    for (const [key] of filters)
      if (applied[key].trim()) query.set(key, applied[key].trim());
    void Promise.allSettled([
      api<UnknownPage>(`/quota-finance/unknown-reservations?${query}`),
      api<{ items: ManualRelease[] }>(
        `/quota-finance/manual-releases?limit=20`,
      ),
    ]).then(([list, history]) => {
      if (sequence.current !== token) return;
      if (history.status === "fulfilled") {
        setTrail(
          Array.isArray(history.value?.items) ? history.value.items : [],
        );
        setTrailError("");
      } else setTrailError((history.reason as Error).message);
      if (list.status === "rejected" || !validPage(list.value)) {
        setPage(null);
        setError(
          list.status === "rejected"
            ? (list.reason as Error).message
            : "Invalid unknown reservation list",
        );
        return;
      }
      const next = list.value;
      if (next.items.length === 0 && next.total > 0 && offset > 0) {
        // The page emptied (its reservations were released): step back
        // to the last page that still has rows.
        setOffset(Math.floor((next.total - 1) / pageSize) * pageSize);
        return;
      }
      setPage(next);
      setSelected((ids) =>
        ids.filter((id) =>
          next.items.some((item) => item.id === id && item.releasable),
        ),
      );
      setError("");
    });
    // A later request, or leaving the screen, makes this answer stale.
    return () => {
      sequence.current++;
    };
    // The filter list is fixed for a session.
  }, [applied, offset, epoch, config.version]);

  const trimmed = reason.trim();
  const max = page?.max_per_release || 100;
  const ready =
    !!page &&
    selected.length > 0 &&
    selected.length <= max &&
    validReason(trimmed) &&
    understood &&
    !busy;

  async function release() {
    if (!ready || !page) return;
    setBusy(true);
    setReleaseError("");
    setMessage("");
    try {
      const out = await api<{ released: ManualRelease[]; notice: string }>(
        "/quota-finance/release-unknown",
        {
          method: "POST",
          body: JSON.stringify({
            id: `release-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`,
            version: page.version,
            reason: trimmed,
            confirmation: page.confirmation,
            reservation_ids: selected,
          }),
        },
        csrf,
      );
      setMessage(
        `Released ${out.released.length} reservation${out.released.length === 1 ? "" : "s"}. ${out.notice}`,
      );
      setSelected([]);
      setReason("");
      setUnderstood(false);
    } catch (e) {
      // Kept until the next attempt: the reload below does not clear it.
      setReleaseError(
        `Nothing was released: ${(e as Error).message}. The list was reloaded; review it and try again.`,
      );
    } finally {
      setBusy(false);
      setEpoch((value) => value + 1);
    }
  }
  const toggle = (id: string) =>
    setSelected((ids) =>
      ids.includes(id) ? ids.filter((x) => x !== id) : [...ids, id],
    );

  return (
    <div className="quota-finance-page quota-release">
      <section
        className="panel quota-finance-section"
        aria-label="Unknown reservations"
      >
        <h2 aria-label="Unknown reservations">
          Unknown reservations
          <Help>
            A reservation whose call was sent and never measured stays held,
            because the provider may have charged for it. Reconcile it with a
            measurement or a provider charge when you can. When you cannot, an
            administrator may give its holds back here, with a written reason.
            Nothing is released automatically.
          </Help>
        </h2>

        <form
          className="quota-finance-filter"
          aria-label="Unknown reservation filters"
          onSubmit={(event) => {
            event.preventDefault();
            setOffset(0);
            setApplied(draft);
          }}
        >
          {filters.map(([key, label]) => (
            <label key={key}>
              {label}
              <input
                value={draft[key]}
                maxLength={256}
                onChange={(event) =>
                  setDraft({ ...draft, [key]: event.target.value })
                }
              />
            </label>
          ))}
          <button type="submit" className="identity-button" disabled={busy}>
            Apply filters
          </button>
        </form>
        {error && (
          <p role="alert" className="quota-release-error">
            {error}
          </p>
        )}
        {message && (
          <p role="status" className="quota-finance-message">
            {message}
          </p>
        )}
        {page && page.items.length === 0 && (
          <p>No unknown reservation matches.</p>
        )}
        {page && page.total > pageSize && (
          <div className="quota-release-pages">
            <button
              type="button"
              className="identity-button"
              disabled={busy || offset === 0}
              onClick={() => setOffset(Math.max(0, offset - pageSize))}
            >
              Previous
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={busy || page.offset + page.items.length >= page.total}
              onClick={() => setOffset(offset + pageSize)}
            >
              Next
            </button>
          </div>
        )}
        {page && page.items.length > 0 && (
          <>
            <p>
              {page.total} unknown reservation{page.total === 1 ? "" : "s"};
              showing {page.offset + 1} to {page.offset + page.items.length}.
            </p>
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Release</th>
                    <th>Admitted / request</th>
                    <th>Team / key</th>
                    <th>Model / provider</th>
                    <th>Held</th>
                    <th>Windows</th>
                  </tr>
                </thead>
                <tbody>
                  {page.items.map((item) => (
                    <tr key={item.id}>
                      <td>
                        {item.releasable ? (
                          <input
                            type="checkbox"
                            aria-label={`Select reservation ${item.id}`}
                            checked={selected.includes(item.id)}
                            disabled={busy}
                            onChange={() => toggle(item.id)}
                          />
                        ) : (
                          <small>
                            {blockedText[item.blocked || ""] ||
                              "Not releasable"}
                          </small>
                        )}
                      </td>
                      <td>
                        {when(item.created_at)}
                        <code>{item.request_id || item.id}</code>
                      </td>
                      <td>
                        {item.team_id}
                        <code>{item.key_id}</code>
                        {!config.admin_organization_id &&
                          item.organization_id && (
                            <small>Organization {item.organization_id}</small>
                          )}
                      </td>
                      <td>
                        {item.model}
                        <code>
                          {item.provider_id} · {item.upstream_model}
                        </code>
                      </td>
                      <td>
                        {amount(item)}
                        <small>{item.reserved_tokens} tokens</small>
                      </td>
                      <td>
                        {item.windows.length}
                        <small>
                          {item.windows.filter((w) => w.open).length} still open
                        </small>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <form
              aria-label="Release unknown reservations"
              onSubmit={(event) => {
                event.preventDefault();
                void release();
              }}
            >
              <label>
                Reason (one line of 10 to 500 characters, kept in the finance
                trail)
                <input
                  maxLength={500}
                  value={reason}
                  disabled={busy}
                  onChange={(event) => setReason(event.target.value)}
                />
              </label>
              {releaseError && (
                <p role="alert" className="quota-release-error">
                  {releaseError}
                </p>
              )}
              <label className="quota-finance-check">
                <input
                  type="checkbox"
                  checked={understood}
                  disabled={busy}
                  onChange={(event) => setUnderstood(event.target.checked)}
                />
                <span>
                  I understand that a release proves nothing about the provider:
                  the provider may still have charged for these calls, and the
                  release is final.
                </span>
              </label>
              <button
                type="submit"
                className="identity-button primary"
                disabled={!ready}
              >
                Release {selected.length} selected
              </button>
            </form>
          </>
        )}
      </section>
      <section
        className="panel quota-finance-section"
        aria-label="Manual releases"
      >
        <h2>Manual releases</h2>
        {trailError ? (
          <p role="alert" className="quota-release-error">
            {trailError}
          </p>
        ) : trail.length === 0 ? (
          <p>No reservation was released by hand.</p>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>Released / by</th>
                  <th>Reservation</th>
                  <th>Given back</th>
                  <th>Provider charge</th>
                  <th>Reason</th>
                </tr>
              </thead>
              <tbody>
                {trail.map((row) => (
                  <tr key={row.reservation_id}>
                    <td>
                      {when(row.released_at)}
                      <code>{row.actor}</code>
                    </td>
                    <td>
                      {row.team_id} · {row.model}
                      <code>{row.reservation_id}</code>
                    </td>
                    <td>
                      {amount(row)}
                      <small>
                        {row.reserved_tokens} tokens, {row.windows.length}{" "}
                        windows
                      </small>
                    </td>
                    <td>
                      {row.charge ? (
                        <>
                          {formatUSD(row.charge.charged_usd)} charged
                          <small>
                            Attested {when(row.charge.applied_at)}; back in{" "}
                            {row.charge.windows_applied} open windows
                            {row.charge.windows_skipped > 0 &&
                              `, ${row.charge.windows_skipped} skipped`}
                          </small>
                        </>
                      ) : (
                        <small>No charge attested</small>
                      )}
                    </td>
                    <td>
                      <small>{row.reason}</small>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}
