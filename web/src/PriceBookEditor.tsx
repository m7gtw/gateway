import { Modal } from "./Modal";
import { useEffect, useState } from "react";
import { Plus, Save, X } from "lucide-react";
import {
  api,
  getConfig,
  can,
  type Config,
  type ManualMediaUnit,
  type ManualTierPrice,
} from "./api";
import { InsightPanel } from "./InsightPanel";

type Price = Config["price_book"][number];
type Book = { version: number; source: string; prices: Price[] };
type Revision = {
  version: number;
  at: string;
  source: string;
  entry_count: number;
};
const blank = (): Price => ({
  provider_id: "",
  model_id: "",
  input_per_million: "",
  output_per_million: "",
  effective_from: "",
  source_url: "",
});
type PriceText = Exclude<keyof Price, "service_tiers" | "unit">;
const fields: [PriceText, string][] = [
  ["provider_id", "Provider connection ID"],
  ["model_id", "Exact upstream model ID"],
  ["input_per_million", "Input USD / 1M text tokens"],
  ["output_per_million", "Output USD / 1M text tokens"],
  ["unit_price", "USD per unit"],
  ["effective_from", "Effective from (RFC3339)"],
  ["source_url", "Published HTTPS source"],
];
// A media entry prices one unit for a model no catalog prices;
// it carries no text rates or tiers, as the server requires.
const units: [ManualMediaUnit | "", string][] = [
  ["", "Text tokens"],
  ["per_image", "Per image"],
  ["per_character", "Per character spoken"],
  ["per_audio_second", "Per audio second transcribed"],
  ["per_video_second", "Per video second rendered"],
];
const textOnly = new Set<PriceText>([
  "input_per_million",
  "output_per_million",
]);
function shown(price: Price, field: PriceText) {
  if (field === "unit_price") return Boolean(price.unit);
  return !(price.unit && textOnly.has(field));
}
// withUnit switches an entry between text rates and one media unit,
// dropping the fields the other kind cannot carry.
function withUnit(price: Price, unit: ManualMediaUnit | ""): Price {
  const {
    unit: _unit,
    unit_price: unitPrice,
    input_per_million: input,
    output_per_million: output,
    service_tiers: tiers,
    ...rest
  } = price;
  if (!unit)
    return {
      ...rest,
      input_per_million: input ?? "",
      output_per_million: output ?? "",
      ...(tiers ? { service_tiers: tiers } : {}),
    };
  return { ...rest, unit, unit_price: unitPrice ?? "" };
}
// Service tiers an answer may report, and Gemini provisioned
// throughput. A tier left empty stays
// unknown for answers served in it; the server requires input and output.
const tiers = ["priority", "flex", "batch", "provisioned"] as const;
// Object keys, not strings, so the field names are the YAML's own
// (price_book[].service_tiers{}) wherever the editor reads or writes them.
const tierFieldLabels: Record<keyof ManualTierPrice, string> = {
  input_per_million: "input",
  output_per_million: "output",
  cache_read_per_million: "cache read",
  cache_write_per_million: "cache write",
};
const tierFields = Object.entries(tierFieldLabels) as [
  keyof ManualTierPrice,
  string,
][];
// withTier sets one tier field, dropping a tier whose fields are all
// empty and the map when no tier is left.
function withTier(
  price: Price,
  tier: string,
  field: keyof ManualTierPrice,
  value: string,
): Price {
  const current: Record<string, ManualTierPrice> = {
    ...(price.service_tiers ?? {}),
  };
  const entry: Record<string, string | undefined> = {
    ...current[tier],
    [field]: value,
  };
  const kept = Object.entries(entry).filter(([, v]) => v);
  if (kept.length === 0) delete current[tier];
  else
    current[tier] = {
      input_per_million: "",
      output_per_million: "",
      ...Object.fromEntries(kept),
    } as ManualTierPrice;
  const { service_tiers: _, ...rest } = price;
  return Object.keys(current).length === 0
    ? rest
    : { ...rest, service_tiers: current };
}

export function PriceBookEditor({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: (c: Config) => void;
}) {
  const [book, setBook] = useState<Book | null>(null);
  const [draft, setDraft] = useState<Price[] | null>(null);
  const [draftVersion, setDraftVersion] = useState<number | null>(null);
  const [history, setHistory] = useState<Revision[]>([]);
  const [cursor, setCursor] = useState(0);
  const [hasHistory, setHasHistory] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const [page, setPage] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    setBusy(true);
    setError("");
    void api<Book>("/price-book", { signal: controller.signal })
      .then(setBook)
      .catch((e: Error) => {
        if (!controller.signal.aborted) {
          setBook(null);
          setError(e.message);
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) setBusy(false);
      });
    return () => controller.abort();
  }, [config.version, refresh]);
  async function save(revert = false) {
    if (!book || (!revert && draftVersion === null)) return;
    setBusy(true);
    setError("");
    try {
      await api(
        "/price-book",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify(
            revert
              ? { version: book.version }
              : { version: draftVersion, prices: draft },
          ),
        },
        csrf,
      );
      setDraft(null);
      setDraftVersion(null);
      setHistory([]);
      setHasHistory(false);
      setRefresh((n) => n + 1);
      onChanged(await getConfig());
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function loadHistory(before = 0) {
    setBusy(true);
    setError("");
    try {
      const r = await api<{
        items: Revision[];
        has_more: boolean;
        next_before_version: number;
      }>(
        `/price-book/history?limit=20${before ? `&before_version=${before}` : ""}`,
      );
      setHistory(r.items);
      setCursor(r.next_before_version);
      setHasHistory(r.has_more);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function prepareRevision(version: number) {
    if (!book) return;
    const basedOn = book.version;
    setBusy(true);
    setError("");
    try {
      const r = await api<{ prices: Price[] }>(
        `/price-book/history/${version}`,
      );
      setDraft(r.prices);
      setDraftVersion(basedOn);
      setPage(0);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const writable = can(config, "prices:manage");
  const pages = Math.max(1, Math.ceil((draft?.length || 0) / 20));
  return (
    <InsightPanel
      title="Manual price book revisions"
      description="Edit manual prices for exact provider/model pairs: text-token rates, or one media unit price. An effective manual price wins over the automatic catalog price for what it prices; remove an entry to return to the catalog. YAML remains the base; saving creates a versioned override. This is not a billing ledger."
      action={draft !== null && writable ? undefined : "Reload"}
      loading={busy}
      onRefresh={() => {
        setDraft(null);
        setDraftVersion(null);
        setRefresh((n) => n + 1);
      }}
    >
      {!(draft !== null && writable) && error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      {book && (
        <>
          <p className="insight-meta">
            Source: {book.source} · Configuration revision {book.version} ·{" "}
            {book.prices.length} rates
          </p>
          <div className="price-book-actions">
            {writable && (
              <button
                className="identity-button"
                disabled={busy || draft !== null}
                onClick={() => {
                  setDraft(book.prices.map((p) => ({ ...p })));
                  setDraftVersion(book.version);
                  setPage(0);
                }}
              >
                Edit rates
              </button>
            )}
            {writable && book.source === "console" && (
              <button
                className="identity-button"
                disabled={busy || draft !== null}
                onClick={() => void save(true)}
              >
                Revert to YAML
              </button>
            )}
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => void loadHistory()}
            >
              Revision history
            </button>
          </div>
        </>
      )}
      {draft !== null && writable && (
        <Modal
          title="Edit manual price book"
          onClose={() => {
            setDraft(null);
            setDraftVersion(null);
          }}
          busy={busy}
          wide
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <button
            className="identity-button"
            type="button"
            disabled={busy}
            onClick={() => {
              setDraft(null);
              setDraftVersion(null);
              setRefresh((n) => n + 1);
            }}
          >
            Reload
          </button>
          <button
            className="identity-button"
            type="button"
            disabled={busy}
            onClick={() => setRefresh((n) => n + 1)}
          >
            Refresh current prices
          </button>
          <form
            className="price-book-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            {draftVersion !== book?.version && (
              <p className="insight-error" role="status">
                Configuration changed while editing. This draft still targets
                revision {draftVersion}; reload before saving it against a newer
                revision.
              </p>
            )}
            <p className="insight-description">
              Saving replaces the entire manual book atomically. Use decimal
              strings, including explicit zero only when the rate is published
              as free.
            </p>
            {!draft.length && (
              <p className="insight-meta">
                No manual rates. Add one or save an empty book to override the
                YAML entries.
              </p>
            )}
            {draft.slice(page * 20, (page + 1) * 20).map((price, local) => {
              const index = page * 20 + local;
              return (
                <fieldset key={index}>
                  <legend>Rate {index + 1}</legend>
                  <div className="price-book-fields">
                    <label>
                      Price unit
                      <select
                        value={price.unit ?? ""}
                        onChange={(e) =>
                          setDraft(
                            draft.map((item, n) =>
                              n === index
                                ? withUnit(
                                    item,
                                    e.target.value as ManualMediaUnit | "",
                                  )
                                : item,
                            ),
                          )
                        }
                      >
                        {units.map(([value, label]) => (
                          <option key={value} value={value}>
                            {label}
                          </option>
                        ))}
                      </select>
                    </label>
                    {fields
                      .filter(([field]) => shown(price, field))
                      .map(([field, label]) => (
                        <label key={field}>
                          {label}
                          <input
                            required
                            value={price[field] ?? ""}
                            maxLength={
                              field === "source_url"
                                ? 2048
                                : field === "model_id"
                                  ? 200
                                  : 128
                            }
                            type={field === "source_url" ? "url" : "text"}
                            onChange={(e) =>
                              setDraft(
                                draft.map((item, n) =>
                                  n === index
                                    ? { ...item, [field]: e.target.value }
                                    : item,
                                ),
                              )
                            }
                          />
                        </label>
                      ))}
                  </div>
                  {!price.unit && (
                    <fieldset className="price-book-tiers">
                      <legend>Service tier prices (optional)</legend>
                      <div className="price-book-fields">
                        {tiers.map((tier) =>
                          tierFields.map(([field, label]) => (
                            <label key={`${tier}-${field}`}>
                              {`${tier[0].toUpperCase()}${tier.slice(1)} ${label} USD / 1M`}
                              <input
                                value={
                                  price.service_tiers?.[tier]?.[field] ?? ""
                                }
                                maxLength={128}
                                inputMode="decimal"
                                onChange={(e) =>
                                  setDraft(
                                    draft.map((item, n) =>
                                      n === index
                                        ? withTier(
                                            item,
                                            tier,
                                            field,
                                            e.target.value,
                                          )
                                        : item,
                                    ),
                                  )
                                }
                              />
                            </label>
                          )),
                        )}
                      </div>
                    </fieldset>
                  )}
                  <button
                    type="button"
                    className="identity-button"
                    onClick={() => {
                      const next = draft.filter((_, n) => n !== index);
                      setDraft(next);
                      setPage(
                        Math.min(
                          page,
                          Math.max(0, Math.ceil(next.length / 20) - 1),
                        ),
                      );
                    }}
                  >
                    Remove rate {index + 1}
                  </button>
                </fieldset>
              );
            })}
            <div className="price-book-actions">
              <button
                type="button"
                className="identity-button"
                disabled={busy || draft.length >= 10000}
                onClick={() => {
                  setDraft([...draft, blank()]);
                  setPage(Math.floor(draft.length / 20));
                }}
              >
                <Plus size={14} />
                Add rate
              </button>
              <button
                type="submit"
                className="identity-button primary"
                disabled={busy}
              >
                <Save size={14} />
                Save override
              </button>
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => {
                  setDraft(null);
                  setDraftVersion(null);
                }}
              >
                <X size={14} />
                Cancel
              </button>
            </div>
            {pages > 1 && (
              <div className="price-book-actions">
                <button
                  type="button"
                  className="identity-button"
                  disabled={page === 0}
                  onClick={() => setPage(page - 1)}
                >
                  Previous rates
                </button>
                <span>
                  Page {page + 1} of {pages}
                </span>
                <button
                  type="button"
                  className="identity-button"
                  disabled={page + 1 >= pages}
                  onClick={() => setPage(page + 1)}
                >
                  Next rates
                </button>
              </div>
            )}
          </form>
        </Modal>
      )}
      {history.map((revision) => (
        <div className="insight-row" key={revision.version}>
          <h3>Revision {revision.version}</h3>
          <small>
            {new Date(revision.at).toLocaleString()} · {revision.source} ·{" "}
            {revision.entry_count} rates
          </small>
          {writable && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => void prepareRevision(revision.version)}
            >
              Prepare revision {revision.version}
            </button>
          )}
        </div>
      ))}
      {hasHistory && (
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void loadHistory(cursor)}
        >
          Older revisions
        </button>
      )}
    </InsightPanel>
  );
}
