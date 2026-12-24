import { Modal } from "./Modal";
import { Help, More } from "./Help";
import { moneyScope } from "./QuotaScopes";
import { useState, type ReactNode } from "react";
import type {
  QuotaBudgetPeriod,
  QuotaChildSelector,
  QuotaDraft,
  QuotaPolicy,
  QuotaRate,
} from "./QuotaTypes";
import {
  parseQuotaClients,
  parseQuotaSubjectList,
  quotaChildSelectors,
  quotaClientSubjects,
  quotaSubjectText,
  validQuotaClient,
} from "./QuotaTypes";
import {
  formatBudgetFallbacks,
  parseBudgetFallbacks,
  parseQuotaRates,
  quotaPolicyError,
} from "./QuotaHelpers";
import {
  budgetPeriodLabel,
  extendedBudgetPeriod,
  lifetimeBudgetPeriod,
} from "./QuotaCalendar.ts";
import type {
  CalendarBudgetDefinition,
  LifetimeBudgetDefinition,
} from "./parameterCatalog";

type Props = {
  busy: boolean;
  onCancel: () => void;
  writeError?: string;
  refresh?: ReactNode;
};
export function QuotaPolicyEditor({
  writeError,
  refresh,
  draft,
  busy,
  onCancel,
  onSave,
  calendarDefinition,
  calendarWrite,
  lifetimeDefinition,
  lifetimeWrite,
  temporaryDefinition,
  temporaryWrite,
  moneyDefinition,
  moneyAccess,
  providers,
  childAllowed = false,
  subjects,
  listAllowed = false,
  membershipAllowed = false,
  fallbacksAllowed = false,
  clientsAllowed = false,
}: Props & {
  /** ai_tool_budgets is on: a policy may name clients. */
  clientsAllowed?: boolean;
  /** budget_fallbacks is on: budget tiers can be edited. */
  fallbacksAllowed?: boolean;
  /** quota_subject_lists is on: a policy may name a subject list. */
  listAllowed?: boolean;
  /** membership_budgets is on: a user within one team. */
  membershipAllowed?: boolean;
  /** Restricts the subject choice (an organization admin: team, key, user). */
  subjects?: readonly QuotaPolicy["subject"][];
  /** hierarchical_quotas is on: per-child templates can be edited. */
  childAllowed?: boolean;
  draft: QuotaDraft<QuotaPolicy>;
  calendarDefinition: CalendarBudgetDefinition | null;
  calendarWrite: boolean;
  lifetimeDefinition: LifetimeBudgetDefinition | null;
  lifetimeWrite: boolean;
  temporaryDefinition:
    import("./parameterCatalog").TemporaryBudgetDefinition | null;
  temporaryWrite: boolean;
  moneyDefinition:
    import("./parameterCatalog").MoneyBudgetSubjectDefinition | null;
  moneyAccess: { global_write: boolean; provider_write: boolean };
  providers: readonly string[];
  onSave: (value: QuotaPolicy) => void;
}) {
  const [value, setValue] = useState(draft.value);
  const [listText, setListText] = useState(
    (draft.value.subjects || []).map((r) => `${r.subject}:${r.id}`).join("\n"),
  );
  const [tpm, setTPM] = useState(value.tpm?.toString() || "");
  const [tpd, setTPD] = useState(value.tpd?.toString() || "");
  const [budget, setBudget] = useState(value.budget_usd || "");
  const [period, setPeriod] = useState<QuotaBudgetPeriod>(
    value.budget_period || calendarDefinition?.creation_preset || "day",
  );
  const calendarAllowed = !!calendarDefinition && calendarWrite;
  const lifetimeAllowed = !!lifetimeDefinition && lifetimeWrite;
  const [temporaryEnabled, setTemporaryEnabled] = useState(
    !!value.temporary_budget_increase,
  );
  const [temporaryTouched, setTemporaryTouched] = useState(false);
  const [temporaryAmount, setTemporaryAmount] = useState(
    value.temporary_budget_increase?.amount_usd || "",
  );
  const [temporaryExpiry, setTemporaryExpiry] = useState(
    value.temporary_budget_increase?.expires_at || "",
  );
  const temporaryAllowed = !!temporaryDefinition && temporaryWrite;
  const scopedMoney = moneyScope(value.subject);
  const scopeAllowed =
    !!moneyDefinition &&
    (value.subject === "global"
      ? moneyAccess.global_write
      : moneyAccess.provider_write);
  const readonly =
    (moneyScope(draft.value.subject) &&
      (!moneyDefinition ||
        !(draft.value.subject === "global"
          ? moneyAccess.global_write
          : moneyAccess.provider_write))) ||
    (!!draft.value.temporary_budget_increase && !temporaryAllowed) ||
    (extendedBudgetPeriod(draft.value.budget_period) && !calendarAllowed) ||
    (lifetimeBudgetPeriod(draft.value.budget_period) && !lifetimeAllowed) ||
    (!!draft.value.child && !childAllowed);
  const blocked = busy || readonly;
  const [childEnabled, setChildEnabled] = useState(!!value.child);
  const [childSelector, setChildSelector] = useState<QuotaChildSelector>(
    value.child?.selector || "key",
  );
  const [childTPM, setChildTPM] = useState(value.child?.tpm?.toString() || "");
  const [childTPD, setChildTPD] = useState(value.child?.tpd?.toString() || "");
  const [childBudget, setChildBudget] = useState(value.child?.budget_usd || "");
  const [childPeriod, setChildPeriod] = useState<QuotaBudgetPeriod | "">(
    value.child?.budget_period || "",
  );
  const childSelectors = quotaChildSelectors[value.subject] || [];
  const [thresholds, setThresholds] = useState(
    (value.alert_thresholds || []).join(", "),
  );
  const [fallbacks, setFallbacks] = useState(
    formatBudgetFallbacks(value.budget_fallbacks),
  );
  const showFallbacks = fallbacksAllowed || !!value.budget_fallbacks?.length;
  const [clients, setClients] = useState((value.clients || []).join(", "));
  // Shown with the flag on, and for a stored clients policy whatever the
  // flag says, so an edit never drops the list unseen.
  const showClients = clientsAllowed || !!draft.value.clients?.length;
  const clientSubject = quotaClientSubjects.includes(value.subject);
  const [error, setError] = useState("");
  return (
    <Modal
      title={draft.existing ? "Edit quota policy" : "New quota policy"}
      onClose={onCancel}
      busy={busy}
      wide
    >
      {refresh}
      {writeError && (
        <p role="alert" className="identity-message">
          {writeError}
        </p>
      )}
      <form
        className="quota-editor"
        onSubmit={(event) => {
          event.preventDefault();
          const policy: QuotaPolicy = {
            id: value.id,
            subject: value.subject,
            subject_id:
              value.subject === "subjects" ? "" : value.subject_id.trim(),
            ...(value.subject === "subjects"
              ? { subjects: parseQuotaSubjectList(listText) }
              : {}),
            ...(parseQuotaClients(clients).length
              ? { clients: parseQuotaClients(clients) }
              : {}),
            disabled: !!value.disabled,
            ...(budget && value.soft_budget ? { soft_budget: true } : {}),
            ...(thresholds.trim()
              ? {
                  alert_thresholds: thresholds
                    .split(",")
                    .map((n) =>
                      /^\d+$/.test(n.trim()) ? Number(n.trim()) : NaN,
                    ),
                }
              : {}),
            ...(!scopedMoney && tpm
              ? { tpm: /^\d+$/.test(tpm) ? Number(tpm) : NaN }
              : {}),
            ...(!scopedMoney && tpd
              ? { tpd: /^\d+$/.test(tpd) ? Number(tpd) : NaN }
              : {}),
            ...(budget ? { budget_usd: budget, budget_period: period } : {}),
            ...(temporaryEnabled
              ? {
                  temporary_budget_increase: {
                    amount_usd: temporaryAmount,
                    expires_at: temporaryExpiry,
                  },
                }
              : draft.value.temporary_budget_increase || temporaryTouched
                ? { temporary_budget_increase: null }
                : {}),
            ...(childEnabled
              ? {
                  child: {
                    selector: childSelector,
                    ...(childTPM
                      ? { tpm: /^\d+$/.test(childTPM) ? Number(childTPM) : NaN }
                      : {}),
                    ...(childTPD
                      ? { tpd: /^\d+$/.test(childTPD) ? Number(childTPD) : NaN }
                      : {}),
                    ...(childBudget ? { budget_usd: childBudget } : {}),
                    ...(childBudget && childPeriod
                      ? { budget_period: childPeriod }
                      : {}),
                  },
                }
              : {}),
          };
          if (policy.clients) {
            if (!clientSubject) {
              setError(
                "Clients apply to a key, team, user, membership, project, organization or subject list.",
              );
              return;
            }
            if (
              policy.clients.length > 16 ||
              new Set(policy.clients).size !== policy.clients.length ||
              !policy.clients.every(validQuotaClient)
            ) {
              setError(
                "Clients: up to 16 unique names such as claude-code or user-agent:<product> (lowercase letters, digits, dots, underscores and dashes).",
              );
              return;
            }
            if (policy.child || policy.temporary_budget_increase) {
              setError(
                "A policy with clients cannot carry a per-child template or a temporary increase.",
              );
              return;
            }
          }
          const tiers = parseBudgetFallbacks(fallbacks);
          if (tiers === null) {
            setError(
              'Write one budget fallback per line: "80 = cheaper-alias" or "80 = cheaper-alias from alias, alias".',
            );
            return;
          }
          if (tiers.length) policy.budget_fallbacks = tiers;
          if (tiers.length && !fallbacksAllowed && !policy.disabled) {
            setError(
              "Budget fallbacks need the budget_fallbacks flag; remove them or disable the policy.",
            );
            return;
          }
          const failure =
            readonly ||
            (extendedBudgetPeriod(policy.budget_period) && !calendarAllowed) ||
            (lifetimeBudgetPeriod(policy.budget_period) && !lifetimeAllowed)
              ? "This budget period cannot be edited with the current metadata, access or license."
              : quotaPolicyError(
                  policy,
                  temporaryDefinition,
                  moneyDefinition,
                  providers,
                );
          setError(failure);
          if (!failure) onSave(policy);
        }}
      >
        <div className="quota-section-head">
          <div>
            <div className="heading-with-help">
              <Help>
                <span className="help-paragraph">
                  Reviewed version {draft.version}. Background refreshes do not
                  change this draft.
                </span>
                <span className="help-paragraph">
                  Calendar weeks start Monday at 00:00 UTC; quarters begin
                  January, April, July and October; years begin January 1.
                  Changing the selected period preserves committed usage and
                  unknown reservations. When USD budgets are enabled, extended
                  periods with their own flag off fail closed. Lifetime budgets
                  never reset automatically; policy recreation or period changes
                  do not clear recorded consumption. This balance represents
                  protected gateway accounting, not all historical provider
                  charges.
                </span>
              </Help>
            </div>
          </div>
          <button
            type="button"
            className="identity-button"
            onClick={onCancel}
            disabled={busy}
          >
            Cancel
          </button>
        </div>
        {readonly && (
          <p role="status">
            This budget period is read only for this metadata, access or
            license.
          </p>
        )}
        <div className="quota-editor-grid">
          <label>
            Policy ID
            <input
              value={value.id}
              disabled={draft.existing || blocked}
              maxLength={64}
              onChange={(e) => setValue({ ...value, id: e.target.value })}
              required
            />
          </label>
          <label>
            Subject
            <select
              aria-label="Subject"
              value={value.subject}
              disabled={blocked}
              onChange={(e) => {
                const subject = e.target.value as QuotaPolicy["subject"];
                setValue({
                  ...value,
                  subject,
                  subject_id:
                    subject === "global"
                      ? moneyDefinition?.global_subject_id || ""
                      : "",
                });
                // Keep the child selector one the new subject admits; a
                // subject without children drops the template.
                const allowed = quotaChildSelectors[subject] || [];
                if (!allowed.length) setChildEnabled(false);
                else if (!allowed.includes(childSelector))
                  setChildSelector(allowed[0]);
              }}
            >
              {(
                [
                  [
                    "global",
                    "Gateway installation (USD)",
                    !moneyDefinition || !moneyAccess.global_write,
                  ],
                  [
                    "provider",
                    "Selected provider (USD)",
                    !moneyDefinition || !moneyAccess.provider_write,
                  ],
                  ["team", "Team", false],
                  ["key", "API key", false],
                  ["model", "Public model alias", false],
                  ["user", "Key owner (user)", false],
                  ["project", "Team project", false],
                  ["organization", "Organization", false],
                  ["end_user", "Each end user of a team", false],
                  ["tenant", "Tenant organization (all its teams)", false],
                  ["membership", "Team member (a user within one team)", false],
                  ["subjects", "A list of subjects (one counter each)", false],
                ] as const
              )
                .filter(
                  ([subject]) =>
                    (!subjects ||
                      (subjects as readonly string[]).includes(subject)) &&
                    (subject !== "subjects" ||
                      listAllowed ||
                      draft.value.subject === "subjects") &&
                    (subject !== "membership" ||
                      membershipAllowed ||
                      draft.value.subject === "membership"),
                )
                .map(([subject, label, off]) => (
                  <option key={subject} value={subject} disabled={off}>
                    {label}
                  </option>
                ))}
            </select>
          </label>
          {value.subject === "subjects" ? (
            <div className="field-with-help">
              <label className="quota-subject-list">
                Subjects, one per line
                <textarea
                  aria-label="Listed subjects"
                  value={listText}
                  disabled={blocked}
                  rows={5}
                  onChange={(e) => setListText(e.target.value)}
                  placeholder={
                    "key:<key ID>\nteam:<team ID>\nuser:<user ID>\nproject:<team ID>/<project ID>\nmembership:<user ID>/<team ID>"
                  }
                  required
                />
              </label>
              <Help>
                Each listed subject gets its own counter with these limits.
                {quotaSubjectText({
                  subject: "subjects",
                  subject_id: "",
                  subjects: parseQuotaSubjectList(listText),
                })
                  ? ` ${parseQuotaSubjectList(listText).length} listed.`
                  : ""}
              </Help>
            </div>
          ) : (
            <label>
              Subject ID
              {value.subject === "provider" ? (
                <select
                  value={value.subject_id}
                  disabled={blocked || !scopeAllowed}
                  required
                  onChange={(e) =>
                    setValue({ ...value, subject_id: e.target.value })
                  }
                >
                  <option value="">Select configured provider</option>
                  {providers.map((id) => (
                    <option key={id} value={id}>
                      {id}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  value={value.subject_id}
                  disabled={blocked || value.subject === "global"}
                  maxLength={256}
                  onChange={(e) =>
                    setValue({ ...value, subject_id: e.target.value })
                  }
                  placeholder={
                    value.subject === "membership"
                      ? "<user ID>/<team ID>"
                      : "Exact configured identity ID or model alias"
                  }
                  required
                />
              )}
            </label>
          )}
          {showClients && (
            <label className="quota-clients">
              Clients
              <input
                aria-label="Clients"
                value={clients}
                disabled={blocked || !clientsAllowed || !clientSubject}
                onChange={(e) => setClients(e.target.value)}
                placeholder="claude-code, codex"
                autoCapitalize="none"
                spellCheck={false}
              />
              <small>
                {!clientsAllowed
                  ? "Clients require the ai_tool_budgets flag."
                  : !clientSubject
                    ? "Clients apply to a key, team, user, membership, project, organization or subject list."
                    : "Optional. Counts only requests of these recognized clients, each on its own counter. Leave empty to count every request. The name comes from the caller's User-Agent, so this limit adds to the subject's other policies and never replaces them."}
              </small>
            </label>
          )}
          <label>
            TPM ceiling
            <input
              value={scopedMoney ? "" : tpm}
              disabled={blocked || scopedMoney}
              inputMode="numeric"
              onChange={(e) => setTPM(e.target.value)}
              placeholder="Leave empty for no TPM policy"
            />
          </label>
          <label>
            Tokens per UTC day (TPD)
            <input
              value={scopedMoney ? "" : tpd}
              disabled={blocked || scopedMoney}
              inputMode="numeric"
              onChange={(e) => setTPD(e.target.value)}
              placeholder="Leave empty for no daily token ceiling"
            />
          </label>
          <label>
            Budget USD
            <input
              value={budget}
              disabled={blocked}
              inputMode="decimal"
              onChange={(e) => setBudget(e.target.value)}
              placeholder="Up to 1000000; six fractional digits"
            />
          </label>
          <label>
            Budget period
            <select
              aria-label="Budget period"
              value={period}
              disabled={blocked || !budget}
              onChange={(e) => setPeriod(e.target.value as QuotaBudgetPeriod)}
            >
              {(
                [
                  ...(calendarDefinition?.values || ["day", "month"]),
                  ...(lifetimeDefinition ? [lifetimeDefinition.period] : []),
                  ...((extendedBudgetPeriod(period) && !calendarDefinition) ||
                  (lifetimeBudgetPeriod(period) && !lifetimeDefinition)
                    ? [period]
                    : []),
                ] as QuotaBudgetPeriod[]
              ).map((p) => (
                <option
                  key={p}
                  value={p}
                  disabled={
                    (extendedBudgetPeriod(p) && !calendarAllowed) ||
                    (lifetimeBudgetPeriod(p) && !lifetimeAllowed)
                  }
                >
                  {budgetPeriodLabel(p)}
                </option>
              ))}
            </select>
          </label>
        </div>

        <More summary="Budget overrides, child limits and alerts">
          <fieldset
            aria-label="Temporary budget increase"
            className="quota-temporary-editor"
            disabled={blocked}
          >
            <legend>
              Temporary budget increase{" "}
              <Help>
                Raises each selected budget window until expiry. Expiry or
                clearing restores the base ceiling while preserving consumption
                and unknown holds. Enter an absolute expiry. Timezone offsets
                normalize to UTC with the original precision.
              </Help>
            </legend>
            <label className="quota-checkbox">
              <input
                type="checkbox"
                checked={temporaryEnabled}
                disabled={blocked || !temporaryAllowed}
                onChange={(e) => {
                  setTemporaryEnabled(e.target.checked);
                  setTemporaryTouched(true);
                }}
              />
              Configure one time-limited increase
            </label>
            {!temporaryAllowed && (
              <p>
                This profile is read only or unavailable for the current
                metadata and access.
              </p>
            )}
            {temporaryEnabled && (
              <div className="quota-editor-grid">
                <label>
                  Additional USD
                  <input
                    value={temporaryAmount}
                    disabled={blocked || !temporaryAllowed}
                    inputMode="decimal"
                    onChange={(e) => setTemporaryAmount(e.target.value)}
                    placeholder="Positive decimal; base plus increase stays within the approved ceiling"
                  />
                </label>
                <label>
                  Expires at (UTC, RFC3339)
                  <input
                    type="text"
                    value={temporaryExpiry}
                    disabled={blocked || !temporaryAllowed}
                    onChange={(e) => setTemporaryExpiry(e.target.value)}
                    placeholder="YYYY-MM-DDTHH:mm:ss.sssssssssZ"
                    maxLength={35}
                  />
                </label>
              </div>
            )}
          </fieldset>
          <fieldset
            aria-label="Per-child template"
            className="quota-temporary-editor"
            disabled={blocked}
          >
            <legend>
              Per-child template{" "}
              <Help>
                Each child has separate counters reserved with its parent. The
                parent remains the cumulative ceiling. The gateway refuses
                requests when it cannot identify the child.
              </Help>
            </legend>
            <label className="quota-checkbox">
              <input
                type="checkbox"
                checked={childEnabled}
                disabled={blocked || !childAllowed || !childSelectors.length}
                onChange={(e) => {
                  setChildEnabled(e.target.checked);
                  if (
                    !childSelectors.includes(childSelector) &&
                    childSelectors[0]
                  )
                    setChildSelector(childSelectors[0]);
                }}
              />
              Apply a separate ceiling to each child of this subject
            </label>
            {!childAllowed && (
              <p>Per-child templates require the hierarchical_quotas flag.</p>
            )}
            {childAllowed && !childSelectors.length && (
              <p>Only team, project and organization subjects have children.</p>
            )}
            {childEnabled && (
              <div className="quota-editor-grid">
                <label>
                  Each child
                  <select
                    aria-label="Child selector"
                    value={childSelector}
                    disabled={blocked}
                    onChange={(e) =>
                      setChildSelector(e.target.value as QuotaChildSelector)
                    }
                  >
                    {childSelectors.map((s) => (
                      <option key={s} value={s}>
                        {s === "key"
                          ? "API key"
                          : s === "user"
                            ? "Key owner (user)"
                            : "Team"}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  Per-child TPM
                  <input
                    aria-label="Per-child TPM"
                    value={childTPM}
                    disabled={blocked}
                    inputMode="numeric"
                    onChange={(e) => setChildTPM(e.target.value)}
                    placeholder="Leave empty for no per-child TPM"
                  />
                </label>
                <label>
                  Per-child TPD
                  <input
                    aria-label="Per-child TPD"
                    value={childTPD}
                    disabled={blocked}
                    inputMode="numeric"
                    onChange={(e) => setChildTPD(e.target.value)}
                    placeholder="Leave empty for no per-child TPD"
                  />
                </label>
                <label>
                  Per-child budget USD
                  <input
                    aria-label="Per-child budget USD"
                    value={childBudget}
                    disabled={blocked}
                    inputMode="decimal"
                    onChange={(e) => setChildBudget(e.target.value)}
                    placeholder="Leave empty for no per-child budget"
                  />
                </label>
                <label>
                  Per-child budget period
                  <select
                    aria-label="Per-child budget period"
                    value={childPeriod}
                    disabled={blocked || !childBudget}
                    onChange={(e) =>
                      setChildPeriod(e.target.value as QuotaBudgetPeriod | "")
                    }
                  >
                    <option value="">Same as the parent</option>
                    {(
                      [
                        ...(calendarDefinition?.values || ["day", "month"]),
                        ...(lifetimeDefinition
                          ? [lifetimeDefinition.period]
                          : []),
                      ] as QuotaBudgetPeriod[]
                    ).map((p) => (
                      <option
                        key={p}
                        value={p}
                        disabled={
                          (extendedBudgetPeriod(p) && !calendarAllowed) ||
                          (lifetimeBudgetPeriod(p) && !lifetimeAllowed)
                        }
                      >
                        {budgetPeriodLabel(p)}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
            )}
          </fieldset>
          <label>
            Alert thresholds (%)
            <input
              aria-label="Alert thresholds"
              value={thresholds}
              disabled={blocked || !budget}
              placeholder="80, 100"
              onChange={(e) => setThresholds(e.target.value)}
            />
          </label>
          {showFallbacks && (
            <div className="field-with-help">
              <label className="quota-subject-list">
                Budget fallbacks, one per line
                <textarea
                  aria-label="Budget fallbacks"
                  value={fallbacks}
                  disabled={blocked || !budget}
                  rows={3}
                  placeholder={
                    "80 = cheaper-alias\n95 = cheapest-alias from alias-a, alias-b"
                  }
                  onChange={(e) => setFallbacks(e.target.value)}
                />
              </label>
              <Help>
                From each percentage of this budget (settled spend plus requests
                in flight), Chat Completions, Messages, Responses and
                GenerateContent requests of the listed aliases, or of every
                alias when none is listed, are served by the cheaper alias. The
                budget still refuses at 100%.
              </Help>
            </div>
          )}
          <label className="quota-checkbox">
            <input
              type="checkbox"
              checked={!!value.soft_budget}
              disabled={blocked || !budget}
              onChange={(e) =>
                setValue({ ...value, soft_budget: e.target.checked })
              }
            />
            Soft budget: alert and account without rejecting at the USD ceiling
            (TPM remains enforced)
          </label>
          <div className="heading-with-help">
            <label className="quota-checkbox">
              <input
                type="checkbox"
                checked={!!value.disabled}
                disabled={blocked}
                onChange={(e) =>
                  setValue({ ...value, disabled: e.target.checked })
                }
              />
              Disable this policy
            </label>
            <Help>
              Global and selected-provider USD ceilings compose with all
              applicable key, team, model and attributed
              user/project/organization policies compose. Enforcement flags are
              separate from editing a latent policy. Reservations estimate text
              input and the requested output ceiling; unknown outcomes retain
              their hold.
            </Help>
          </div>
        </More>
        {error && (
          <p role="alert" className="error-banner">
            {error}
          </p>
        )}
        <button className="identity-button primary" disabled={blocked}>
          {busy ? "Saving…" : "Save quota policy"}
        </button>
      </form>
    </Modal>
  );
}
export function QuotaRateEditor({
  writeError,
  refresh,
  draft,
  busy,
  onCancel,
  onSave,
}: Props & {
  draft: QuotaDraft<QuotaRate[]>;
  onSave: (rates: QuotaRate[]) => void;
}) {
  const [text, setText] = useState(JSON.stringify(draft.value, null, 2));
  const [error, setError] = useState("");
  return (
    <Modal
      title="Edit approved quota rates"
      onClose={onCancel}
      busy={busy}
      wide
      help={
        <Help>
          Reviewed version {draft.version}. Replaces the complete approved rate
          list.
        </Help>
      }
    >
      {refresh}
      {writeError && (
        <p role="alert" className="identity-message">
          {writeError}
        </p>
      )}
      <form
        className="quota-editor"
        onSubmit={(event) => {
          event.preventDefault();
          try {
            const rates = parseQuotaRates(text);
            setError("");
            onSave(rates);
          } catch (cause) {
            setError((cause as Error).message);
          }
        }}
      >
        <div className="quota-section-head">
          <button
            type="button"
            className="identity-button"
            onClick={onCancel}
            disabled={busy}
          >
            Cancel
          </button>
        </div>
        <div className="field-with-help">
          <label>
            Approved rates JSON
            <textarea
              rows={14}
              value={text}
              disabled={busy}
              spellCheck={false}
              onChange={(e) => setText(e.target.value)}
            />
          </label>
          <Help>
            Each entry requires provider_id, connection fingerprint, exact
            upstream model and revision. Text rates use input_usd_per_million
            and output_usd_per_million. Physical rates use unit, variant and
            unit_usd (USD per unit), with token prices omitted or zero. Per-call
            units (agent_call, tool_call, fine_tuning_job, container) price one
            call; a unit_usd of 0 declares it free. Use decimal strings. Text
            rates may add cache_read_usd_per_million and
            cache_write_usd_per_million: without them, a call whose answer
            reports prompt-cache tokens keeps its reservation instead of being
            charged as plain input. Realtime rates add
            audio_input_usd_per_million and audio_output_usd_per_million
            together. cache_write_1h_usd_per_million prices one-hour cache
            writes. long_context sets threshold_tokens and the higher input,
            output and cache prices billed for a whole request whose input
            crosses it. service_tiers maps priority, flex or batch to that
            tier's input, output and optional cache prices: a request asking for
            a tier reserves at the higher of its price and the standard one, and
            an answer the provider reports in a tier without approved prices
            keeps its reservation. image_input_tokens (with optional max_images)
            is your ceiling of input tokens per image, from the provider's
            pricing rules; without it, requests with images are refused. Where
            the provider documents a larger count for an image's size, the
            reservation uses it. image_urls: true accepts image URLs on a
            provider that does not document billing a URL as an image only.
            reasoning: true marks a model that reasons by default, so calls must
            use max_completion_tokens. max_output_tokens declares the most
            output tokens the model writes in one answer (1 to 10,000,000): a
            request asking for more is refused before it is sent, and one that
            names no limit reserves this one. GPT Image rates add
            image_input_usd_per_million and image_output_usd_per_million
            together, and image_output_tokens, your ceiling of output tokens per
            generated image: a request reserves n times it (needs
            quota_image_tokens). Optional response_models lists up to eight
            additional literal response model IDs approved at this rate; an
            empty list keeps exact matching. This does not change routing. These
            operator approved rates are separate from advisory price feeds; a
            rate never proves the provider invoice.
          </Help>
        </div>

        {error && (
          <p role="alert" className="error-banner">
            {error}
          </p>
        )}
        <button className="identity-button primary" disabled={busy}>
          {busy ? "Saving…" : "Save approved rates"}
        </button>
      </form>
    </Modal>
  );
}
