import { useEffect, useMemo, useState } from "react";
import {
  api,
  can,
  getConfig,
  type Config,
  type PricingSnapshot,
  type Target,
} from "./api";
import { priceDisagreementLabel } from "./catalogPricing";
import { readCatalogSnapshot, type CatalogModel } from "./catalogSnapshot";
import { Help, More } from "./Help";
import { Modal } from "./Modal";
import "./modelPrice.css";

type Resolved = PricingSnapshot["items"][number];
type Entry = Config["price_book"][number];

// The price of one alias target as the Model catalog shows it. Everything
// comes from what the console already reads: GET /pricing (automatic prices,
// per alias target, with the manual price book folded in) and the price
// book in the configuration. Nothing is guessed: a target the gateway has no
// price for reads "No price", never zero.
type Origin = "manual" | "automatic" | "none";
export type TargetPrice = {
  origin: Origin;
  input?: string;
  output?: string;
  unit?: string;
  unitPrice?: string;
  detail: string;
  warning?: string;
  // False when the automatic catalog is off or unreadable: the absence of a
  // price is then only "no manual price".
  known: boolean;
};

const confidenceText: Record<string, string> = {
  provider_published: "published by the provider",
  corroborated: "confirmed by two catalogs",
  single_source: "one catalog only",
  approved: "approved catalog price",
  manual: "manual",
};
const unitText: Record<string, string> = {
  per_image: "image",
  per_character: "character",
  per_audio_second: "audio second",
  per_video_second: "video second",
};

// Loads GET /pricing once per configuration version when the automatic
// catalog is on and the reader may see it; `reload` asks again after a save.
export function useResolvedPrices(config: Config | null) {
  const [items, setItems] = useState<Resolved[] | null>(null);
  const [revision, setRevision] = useState(0);
  const allowed =
    config?.features.automatic_price_catalog === true &&
    can(config, "catalog:read");
  const version = config?.version;
  useEffect(() => {
    if (!allowed) {
      setItems(null);
      return;
    }
    const controller = new AbortController();
    void api<PricingSnapshot>("/pricing", { signal: controller.signal })
      .then((s) => setItems(s.items))
      .catch(() => {
        if (!controller.signal.aborted) setItems(null);
      });
    return () => controller.abort();
  }, [allowed, version, revision]);
  return { items, reload: () => setRevision((n) => n + 1) };
}

export function targetPrice(
  config: Config,
  items: Resolved[] | null,
  alias: string,
  target: Target,
): TargetPrice {
  const rp =
    items?.find(
      (p) =>
        p.alias === alias &&
        p.provider_id === target.provider &&
        p.model_id === target.model,
    ) ??
    items?.find(
      (p) => p.provider_id === target.provider && p.model_id === target.model,
    );
  if (rp) {
    const rates = {
      input: rp.input_per_million,
      output: rp.output_per_million,
      unit: rp.unit,
      unitPrice: rp.unit_price,
      known: true,
      warning: rp.sources_disagree
        ? priceDisagreementLabel(rp.confidence)
        : undefined,
    };
    if (rp.manual_fallback)
      return {
        ...rates,
        origin: "manual",
        detail: rp.override
          ? "Price book entry, replacing the automatic price"
          : "Price book entry",
      };
    if (rp.status === "available")
      return {
        ...rates,
        origin: "automatic",
        detail:
          rp.confidence && confidenceText[rp.confidence]
            ? `Automatic: ${confidenceText[rp.confidence]}`
            : "Automatic",
      };
    return {
      origin: "none",
      warning: rates.warning,
      detail: rp.reason || "No catalog publishes a price for this model",
      known: true,
    };
  }
  const now = Date.now();
  const manual = config.price_book.find(
    (p) =>
      p.provider_id === target.provider &&
      p.model_id === target.model &&
      !(Date.parse(p.effective_from) > now),
  );
  if (manual)
    return {
      origin: "manual",
      input: manual.input_per_million,
      output: manual.output_per_million,
      unit: manual.unit,
      unitPrice: manual.unit_price,
      detail: "Price book entry",
      known: false,
    };
  return {
    origin: "none",
    detail: items
      ? "No price"
      : "No manual price (automatic prices are not available to you)",
    known: items !== null,
  };
}

// US$ per 1M tokens with up to four decimals: "US$0.15".
export function usd(value: string | undefined): string {
  const n = Number(value);
  if (value === undefined || value === "" || !Number.isFinite(n)) return "—";
  if (n > 0 && n < 0.00005) return "< US$0.0001";
  return (
    "US$" +
    new Intl.NumberFormat("en-US", {
      minimumFractionDigits: 2,
      maximumFractionDigits: 4,
    }).format(n)
  );
}

const originLabel: Record<Origin, string> = {
  manual: "Manual",
  automatic: "Automatic",
  none: "No price",
};

// One alias target's price line: amounts, origin and the "Set price" action.
export function TargetPriceLine({
  config,
  csrf,
  alias,
  target,
  items,
  onSaved,
  openSettings,
}: {
  config: Config;
  csrf: string;
  alias: string;
  target: Target;
  items: Resolved[] | null;
  onSaved: (c: Config) => void;
  openSettings?: () => void;
}) {
  const [open, setOpen] = useState(false);
  // A wildcard target ("*") has no price of its own: each model it resolves
  // to is valued at that model's price, so there is nothing to set here.
  if (target.model === "*")
    return (
      <div className="target-price" data-origin="per-model">
        <span className="target-price-origin">Per model</span>
        <span className="target-price-rates muted">
          priced per resolved model
          <Help>
            A wildcard alias has no price of its own. Each request is valued at
            the price of the model it resolves to (for example {target.provider}
            /claude-haiku-5-5), from the price book or the public catalogs. Set
            a missing price on that model.
          </Help>
        </span>
      </div>
    );
  const price = targetPrice(config, items, alias, target);
  const hasRates = Boolean(price.input || price.unitPrice);
  const flagOn = config.features.price_book_management === true;
  const allowed = can(config, "prices:manage");
  const offer = price.origin === "none";
  return (
    <div className="target-price" data-origin={price.origin}>
      <span className="target-price-origin" title={price.detail}>
        {originLabel[price.origin]}
      </span>
      {hasRates ? (
        price.unitPrice ? (
          <span className="target-price-rates">
            {usd(price.unitPrice)} / {unitText[price.unit || ""] ?? "unit"}
          </span>
        ) : (
          <span className="target-price-rates" title="US$ per 1M tokens">
            {usd(price.input)} in / {usd(price.output)} out
          </span>
        )
      ) : null}
      {price.origin === "automatic" && price.detail.includes(":") && (
        <small>{price.detail.split(": ")[1]}</small>
      )}
      {price.warning && <small>{price.warning}</small>}
      {offer &&
        (flagOn && allowed ? (
          <button
            type="button"
            className="text-button"
            aria-label={`Set price for ${target.provider} ${target.model}`}
            onClick={() => setOpen(true)}
          >
            Set price
          </button>
        ) : (
          <span className="target-price-blocked">
            <Help label="Why the price cannot be set here">
              {!flagOn
                ? "Price book management is off, so prices cannot be set from the console. Turn on price_book_management in Settings & sources, or add a price_book entry in the YAML."
                : "Setting a price needs the prices:manage permission."}
            </Help>
            {openSettings && (
              <button
                type="button"
                className="text-button"
                onClick={openSettings}
              >
                Settings & sources
              </button>
            )}
          </span>
        ))}
      {open && (
        <SetPriceDialog
          config={config}
          csrf={csrf}
          target={target}
          onClose={() => setOpen(false)}
          onSaved={(c) => {
            setOpen(false);
            onSaved(c);
          }}
        />
      )}
    </div>
  );
}

type Candidate = {
  source: string;
  label: string;
  input: string;
  output: string;
  url: string;
};

// Exact decimal USD per 1M tokens, trimmed: 1.5e-7 per token -> "0.15".
function perMillion(value: unknown, scale: number): string {
  if (value === undefined || value === null || value === "") return "";
  const n = Number(value) * scale;
  if (!Number.isFinite(n) || n < 0) return "";
  return n.toFixed(9).replace(/\.?0+$/, "");
}

function candidateRates(m: CatalogModel): { input: string; output: string } {
  const p = m.pricing;
  if (!p) return { input: "", output: "" };
  if (m.source === "cost_map")
    return {
      input: perMillion(p.input_cost_per_token, 1e6),
      output: perMillion(p.output_cost_per_token, 1e6),
    };
  return {
    input: perMillion(p.input, 1),
    output: perMillion(p.output, 1),
  };
}

const sourceName: Record<string, string> = {
  cost_map: "Community cost map",
  modelsdev: "models.dev",
};

// The catalog row for the exact upstream model: the same ID, or the ID
// qualified by a provider prefix ("openai/gpt-4o-mini").
function findModel(models: CatalogModel[], id: string) {
  const want = id.toLowerCase();
  return (
    models.find((m) => m.id.toLowerCase() === want) ??
    models.find((m) => m.id.toLowerCase().endsWith("/" + want))
  );
}

const withinOnePercent = (a: number, b: number) =>
  Math.abs(a - b) <= Math.max(Math.abs(a), Math.abs(b)) * 0.01;

const decimalPattern = "\\d{1,9}(\\.\\d{1,9})?";
const rfc3339 = (d: Date) => d.toISOString().replace(/\.\d+Z$/, "Z");

function SetPriceDialog({
  config,
  csrf,
  target,
  onClose,
  onSaved,
}: {
  config: Config;
  csrf: string;
  target: Target;
  onClose: () => void;
  onSaved: (c: Config) => void;
}) {
  const [candidates, setCandidates] = useState<Candidate[]>([]);
  const [snapshots, setSnapshots] = useState<string[]>([]);
  const [loading, setLoading] = useState(true);
  const [choice, setChoice] = useState("");
  const [input, setInput] = useState("");
  const [output, setOutput] = useState("");
  const [sourceURL, setSourceURL] = useState("");
  const [urlPrefilled, setUrlPrefilled] = useState(false);
  const [from, setFrom] = useState(() => rfc3339(new Date()));
  const [snapshot, setSnapshot] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const catalogOn =
    config.features.external_model_catalog === true &&
    can(config, "catalog:read");

  // What the public sources publish for this exact upstream model, read from
  // the catalogs the console already loads.
  useEffect(() => {
    if (!catalogOn) {
      setLoading(false);
      return;
    }
    const controller = new AbortController();
    void Promise.allSettled(
      Object.keys(sourceName).map((source) =>
        api<unknown>(`/catalog/models?source=${source}`, {
          signal: controller.signal,
        }).then((v) => readCatalogSnapshot(v, source)),
      ),
    ).then((results) => {
      if (controller.signal.aborted) return;
      const found: Candidate[] = [];
      const dated = new Set<string>();
      const datedForm = new RegExp(
        `^${target.model.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}-(\\d{4}-\\d{2}-\\d{2}|\\d{8})$`,
        "i",
      );
      for (const r of results) {
        if (r.status !== "fulfilled") continue;
        const snap = r.value;
        const m = findModel(snap.models, target.model);
        const rates = m ? candidateRates(m) : null;
        if (m && rates?.input && rates.output)
          found.push({
            source: snap.source,
            label: sourceName[snap.source] ?? snap.source,
            ...rates,
            url: snap.source_url,
          });
        for (const x of snap.models) {
          const id = x.id.includes("/")
            ? x.id.slice(x.id.indexOf("/") + 1)
            : x.id;
          if (datedForm.test(id)) dated.add(id);
        }
      }
      setCandidates(found);
      setSnapshots([...dated].sort());
      const first = found[0];
      const agree =
        first &&
        found.every(
          (c) =>
            withinOnePercent(Number(c.input), Number(first.input)) &&
            withinOnePercent(Number(c.output), Number(first.output)),
        );
      // Leave a disagreeing manual draft for the admin to choose explicitly.
      if (first && agree) pick(first);
      setLoading(false);
    });
    return () => controller.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [catalogOn, target.model]);

  function pick(c: Candidate | undefined) {
    setChoice(c?.source ?? "");
    if (!c) return;
    setInput(c.input);
    setOutput(c.output);
    const ok = /^https:\/\/[^?#@]+$/.test(c.url);
    setSourceURL(ok ? c.url : "");
    setUrlPrefilled(ok);
  }

  const ids = useMemo(
    () => [target.model, snapshot.trim()].filter(Boolean),
    [target.model, snapshot],
  );

  async function save() {
    setBusy(true);
    setError("");
    try {
      // Same write as the price book editor: read the book and its version,
      // then replace it whole with the new entries (compare-and-set).
      const book = await api<{ version: number; prices: Entry[] }>(
        "/price-book",
      );
      const kept = book.prices.filter(
        (p) => !(p.provider_id === target.provider && ids.includes(p.model_id)),
      );
      const previous = book.prices.find(
        (p) =>
          p.provider_id === target.provider &&
          p.model_id === target.model &&
          !p.unit,
      );
      const added: Entry[] = ids.map((id) => ({
        provider_id: target.provider,
        model_id: id,
        input_per_million: input.trim(),
        output_per_million: output.trim(),
        effective_from: from.trim(),
        source_url: sourceURL.trim(),
        ...(id === target.model && previous?.service_tiers
          ? { service_tiers: previous.service_tiers }
          : {}),
      }));
      await api(
        "/price-book",
        {
          method: "PUT",
          body: JSON.stringify({
            version: book.version,
            prices: [...kept, ...added],
          }),
        },
        csrf,
      );
      onSaved(await getConfig());
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      title="Set price"
      className="set-price-dialog"
      onClose={onClose}
      busy={busy}
      help={
        <Help>
          Saves a price book entry for this connection and exact model ID, the
          same entry as the price_book YAML and PUT /api/v1/admin/price-book. It
          wins over automatic prices from its effective date. Remove it in
          Settings &amp; sources to return to the catalog price. Existing usage
          keeps its recorded price.
        </Help>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        <small>
          {target.provider} · {target.model}
        </small>
        {loading && <small>Reading public sources…</small>}
        {!loading && candidates.length > 0 && (
          <label>
            Published by
            <select
              value={choice}
              onChange={(e) =>
                pick(candidates.find((c) => c.source === e.target.value))
              }
            >
              {!choice && <option value="">Choose a source</option>}
              {candidates.map((c) => (
                <option key={c.source} value={c.source}>
                  {c.label}: {usd(c.input)} in / {usd(c.output)} out
                </option>
              ))}
            </select>
          </label>
        )}
        {!loading && candidates.length === 0 && (
          <small>
            {catalogOn
              ? "No public source lists this exact model: enter the price from the provider's page."
              : "Enter the price from the provider's page."}
          </small>
        )}
        <div className="set-price-rates">
          <label>
            Input, US$ per 1M tokens
            <input
              required
              inputMode="decimal"
              pattern={decimalPattern}
              maxLength={19}
              placeholder="0.15"
              value={input}
              onChange={(e) => setInput(e.target.value)}
            />
          </label>
          <label>
            Output, US$ per 1M tokens
            <input
              required
              inputMode="decimal"
              pattern={decimalPattern}
              maxLength={19}
              placeholder="0.60"
              value={output}
              onChange={(e) => setOutput(e.target.value)}
            />
          </label>
        </div>
        <label>
          <span>
            Dated snapshot the provider answers (optional)
            <Help>
              Providers often answer with a dated snapshot of the model, such as
              gpt-4o-mini-2024-07-18. Name it to save the same rates for that
              exact ID too: a second price book entry for this connection, keyed
              by the snapshot ID.
            </Help>
          </span>
          <input
            list="set-price-snapshots"
            maxLength={200}
            pattern="\S+"
            placeholder={`${target.model}-2024-07-18`}
            value={snapshot}
            onChange={(e) => setSnapshot(e.target.value)}
          />
          <datalist id="set-price-snapshots">
            {snapshots.map((s) => (
              <option key={s} value={s} />
            ))}
          </datalist>
        </label>
        {!urlPrefilled && (
          <label>
            Published HTTPS source
            <input
              required
              type="url"
              maxLength={2048}
              placeholder="https://provider.example/pricing"
              value={sourceURL}
              onChange={(e) => setSourceURL(e.target.value)}
            />
          </label>
        )}
        <More summary="Source and date">
          {urlPrefilled && (
            <label>
              Published HTTPS source
              <input
                required
                type="url"
                maxLength={2048}
                value={sourceURL}
                onChange={(e) => setSourceURL(e.target.value)}
              />
            </label>
          )}
          <label>
            Effective from (RFC3339)
            <input
              required
              maxLength={128}
              value={from}
              onChange={(e) => setFrom(e.target.value)}
            />
          </label>
        </More>
        {error && (
          <p role="alert" className="insight-error">
            {error}
          </p>
        )}
        <div className="set-price-actions">
          <button
            type="submit"
            className="identity-button primary"
            disabled={busy}
          >
            Save price
          </button>
          <button
            type="button"
            className="identity-button"
            disabled={busy}
            onClick={onClose}
          >
            Cancel
          </button>
        </div>
      </form>
    </Modal>
  );
}
