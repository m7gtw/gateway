// Charts of the gateway benchmark reproduction page, drawn at build time from
// docs/benchmarks/reproduction.json, the same data
// scripts/render-performance.py turns into the page's tables. The Markdown
// page carries placeholders (<div data-bench-chart="latency"></div>); the
// MarkdownContent override swaps each for the chart, so the page also reads
// as plain Markdown on GitHub and in llms-full.txt, where the tables stand in
// for the charts. Every value a chart shows is in the table under it.
//
// The charts are HTML, not a scaled SVG, so labels keep their size on a
// phone. Series colors are validated for color-vision deficiency and contrast
// in both themes (see src/styles/bench-charts.css); shapes repeat the identity
// so color is never the only cue.
import reproduction from "../../docs/benchmarks/reproduction.json" with { type: "json" };

const DIALECTS = ["openai", "openai-responses", "anthropic", "gemini", "cohere", "bedrock"];
const SHORT = { openai: "OA", "openai-responses": "RS", anthropic: "AN", gemini: "GE", cohere: "CO", bedrock: "BE" };
const BOUNDS = [["1ms", "1 ms"], ["5ms", "5 ms"], ["10ms", "10 ms"], ["50ms", "50 ms"], ["100ms", "100 ms"], ["none", "Unbounded"]];
const DEFAULT_BOUND = "10ms"; // the benchmark board's own default bound
const ABSENT = { below_resolution: "below resolution", not_measured: "not measured", untestable: "untestable", harness_error: "harness error", search_exhausted: "search exhausted" };

const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const int = (v) => Math.round(v).toLocaleString("en-US");
const cpu = (v) => (v < 1000 ? v.toLocaleString("en-US", { minimumFractionDigits: 1, maximumFractionDigits: 1 }) : int(v));
const mib = (v) => v.toLocaleString("en-US", { minimumFractionDigits: 1, maximumFractionDigits: 1 });
const ratio = (v) => v.toFixed(2);
const cellLabel = (key) => key.replaceAll(">", " → ");
const absentText = (reason) => ABSENT[reason] || String(reason || "not measured").replaceAll("_", " ");

// The cell a summary chart reads for one entrant: the board's rule.
function headline(entrant, preferred) {
  const cells = entrant.cells || {};
  if (cells[preferred]) return preferred;
  const keys = Object.keys(cells);
  const diagonals = keys.filter((k) => k.split(">")[0] === k.split(">")[1]);
  const pool = diagonals.length ? diagonals : keys;
  if (!pool.length) return null;
  return pool.reduce((best, k) => ((cells[k].added_latency_p99_us ?? Infinity) < (cells[best].added_latency_p99_us ?? Infinity) ? k : best));
}

function label(entrant) {
  const ours = entrant.ours ? ' <span class="bench-ours">this product</span>' : "";
  return `<span class="bench-name">${esc(entrant.display)}</span>${ours}`;
}

// Log scale over whole decades, so the ticks are 10, 100, 1K...
function logScale(values) {
  const finite = values.filter((v) => Number.isFinite(v) && v > 0);
  if (!finite.length) return null;
  const lo = 10 ** Math.floor(Math.log10(Math.min(...finite)));
  const hi = 10 ** Math.ceil(Math.log10(Math.max(...finite) * 1.0001));
  const span = Math.log10(hi) - Math.log10(lo) || 1;
  const ticks = [];
  for (let t = lo; t <= hi * 1.0001; t *= 10) ticks.push(t);
  return { pos: (v) => ((Math.log10(v) - Math.log10(lo)) / span) * 100, ticks };
}

function linearScale(max) {
  const hi = max <= 1 ? 1 : 10 ** Math.ceil(Math.log10(max));
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((f) => f * hi);
  return { pos: (v) => (v / hi) * 100, ticks };
}

const compact = (v) => (v >= 1e6 ? `${v / 1e6}M` : v >= 1e3 ? `${v / 1e3}K` : `${+v.toPrecision(3)}`);

function grid(scale) {
  return scale.ticks.map((t) => `<span class="bench-gridline" style="left:${scale.pos(t).toFixed(3)}%"></span>`).join("");
}

function axis(scale, unit) {
  const ticks = scale.ticks.map((t) => `<span class="bench-tick" style="left:${scale.pos(t).toFixed(3)}%">${esc(compact(t))}</span>`).join("");
  return `<div class="bench-row bench-axis-row" aria-hidden="true"><span class="bench-label"></span><div class="bench-axis">${ticks}</div><span class="bench-value bench-unit">${esc(unit)}</span></div>`;
}

// One row: up to three series points on a shared scale, joined by a hairline
// connector when there are several (p50 to p99, idle to peak).
function row(entrant, points, valueText, note) {
  if (!points.length) {
    return `<div class="bench-row${entrant.ours ? " is-ours" : ""}"><span class="bench-label">${label(entrant)}</span><div class="bench-track bench-empty"><span>${esc(note)}</span></div><span class="bench-value">—</span></div>`;
  }
  const xs = points.map((p) => p.x);
  const connector = points.length > 1 ? `<span class="bench-connector" style="left:${Math.min(...xs).toFixed(3)}%;width:${(Math.max(...xs) - Math.min(...xs)).toFixed(3)}%"></span>` : "";
  const dots = points
    .map((p) => `<span class="bench-dot s${p.series}" style="left:${p.x.toFixed(3)}%" tabindex="0" role="img" aria-label="${esc(`${entrant.display}, ${p.name}: ${p.text}`)}" data-value="${esc(p.text)}" data-label="${esc(`${entrant.display} · ${p.name}`)}" data-series="${p.series}"></span>`)
    .join("");
  return `<div class="bench-row${entrant.ours ? " is-ours" : ""}"><span class="bench-label">${label(entrant)}</span><div class="bench-track">${connector}${dots}</div><span class="bench-value">${esc(valueText)}</span></div>`;
}

function legend(series) {
  if (series.length < 2) return "";
  return `<ul class="bench-legend">${series.map((s, i) => `<li><span class="bench-key s${i + 1}" aria-hidden="true"></span>${esc(s)}</li>`).join("")}</ul>`;
}

function figure(kind, title, subtitle, body) {
  return `<figure class="bench-chart not-content" data-kind="${kind}"><figcaption><strong>${esc(title)}</strong><span>${esc(subtitle)}</span></figcaption>${body}</figure>`;
}

// A dot chart over every entrant at its headline cell. `series` names the
// fields drawn; rows are sorted best first, unmeasured rows last.
function dotChart(block, { kind, title, subtitle, unit, series, better = "lower", scale = "log", value }) {
  const rows = block.entrants.map((entrant) => {
    const key = entrant.status === "measured" ? headline(entrant, block.headline_cell) : null;
    const cell = key ? entrant.cells[key] : null;
    const values = cell ? series.map((s) => cell[s.field]) : [];
    const ok = cell && values.every((v) => typeof v === "number");
    const reason = !entrant.status || entrant.status !== "measured" ? "measurement pending" : absentText((cell?.absent || {})[series.find((s) => cell?.[s.field] == null)?.field]);
    return { entrant, key, cell, values: ok ? values : null, reason };
  });
  const all = rows.flatMap((r) => r.values || []);
  const sc = scale === "log" ? logScale(all) : linearScale(Math.max(...all, 0));
  if (!sc) return "";
  const sign = better === "lower" ? 1 : -1;
  rows.sort((a, b) => (a.values ? 0 : 1) - (b.values ? 0 : 1) || (a.values && b.values ? sign * (a.values.at(-1) - b.values.at(-1)) : 0));
  const anyFallback = rows.some((r) => r.key && r.key !== block.headline_cell);
  const body = rows
    .map((r) => {
      if (!r.values) return row(r.entrant, [], "", r.reason);
      const points = r.values.map((v, i) => ({ x: sc.pos(v), series: i + 1, name: series[i].name, text: series[i].fmt(v) }));
      const cellNote = r.key !== block.headline_cell ? ` (${cellLabel(r.key)})` : "";
      return row(r.entrant, points, value(r.values, r.cell) + cellNote, "");
    })
    .join("");
  const sub = `${subtitle}${anyFallback ? "" : ` Cell ${cellLabel(block.headline_cell)}.`}`;
  return figure(kind, title, sub, `${legend(series.map((s) => s.name))}<div class="bench-plot">${body.replace(/<div class="bench-track">/g, `<div class="bench-track">${grid(sc)}`)}${axis(sc, unit)}</div>`);
}

function matrixChart(block) {
  const legendItems = [
    ["served", "served"],
    ["untestable", "untestable (the mock cannot stand in)"],
    ["not_declared", "not declared"],
  ];
  const panels = block.entrants
    .map((entrant) => {
      const pending = entrant.status !== "measured";
      const matrix = entrant.matrix || {};
      const served = Object.values(matrix).filter((s) => s.state === "served").length;
      let cells = `<span class="bench-mhead"></span>${DIALECTS.map((d) => `<span class="bench-mhead" title="${esc(d)}">${SHORT[d]}</span>`).join("")}`;
      for (const ingress of DIALECTS) {
        cells += `<span class="bench-mhead" title="${esc(ingress)}">${SHORT[ingress]}</span>`;
        for (const egress of DIALECTS) {
          const key = `${ingress}>${egress}`;
          const state = pending ? "pending" : (matrix[key] || { state: "not_declared" }).state;
          const text = pending ? "measurement pending" : state.replace("_", " ");
          cells += `<span class="bench-mcell m-${state}" tabindex="0" role="img" aria-label="${esc(`${entrant.display}, ${cellLabel(key)}: ${text}`)}" data-value="${esc(text)}" data-label="${esc(`${entrant.display} · ${cellLabel(key)}`)}"></span>`;
        }
      }
      const count = pending ? `${entrant.declared?.run_cells ?? "?"} cells, pending` : `${served} served`;
      return `<div class="bench-matrix${entrant.ours ? " is-ours" : ""}${pending ? " is-pending" : ""}"><div class="bench-matrix-title">${label(entrant)} <span class="bench-count">${esc(count)}</span></div><div class="bench-mgrid">${cells}</div></div>`;
    })
    .join("");
  const legendHtml = `<ul class="bench-legend">${legendItems.map(([state, text]) => `<li><span class="bench-mkey m-${state}" aria-hidden="true"></span>${esc(text)}</li>`).join("")}</ul>`;
  const key = DIALECTS.map((d) => `${SHORT[d]} ${d}`).join(", ");
  return figure("matrix", "Served cells per gateway", `Rows: the dialect the client speaks. Columns: the dialect of the upstream. ${key}.`, `${legendHtml}<div class="bench-matrices">${panels}</div>`);
}

function frontierChart(block) {
  const rows = block.entrants.map((entrant) => {
    const key = entrant.status === "measured" ? headline(entrant, block.headline_cell) : null;
    return { entrant, key, frontier: key ? entrant.cells[key].frontier : null };
  });
  const all = rows.flatMap((r) => (r.frontier ? Object.values(r.frontier).map((f) => f.rps).filter((v) => v != null) : []));
  const sc = logScale(all);
  if (!sc) return "";
  const seg = BOUNDS.map(
    ([id, text]) => `<label><input type="radio" name="bench-bound" value="${id}"${id === DEFAULT_BOUND ? " checked" : ""}><span>${esc(text)}</span></label>`,
  ).join("");
  const panels = BOUNDS.map(([id, text]) => {
    const sorted = [...rows].sort((a, b) => (b.frontier?.[id]?.rps ?? -1) - (a.frontier?.[id]?.rps ?? -1));
    const body = sorted
      .map((r) => {
        if (!r.frontier) return row(r.entrant, [], "", "measurement pending");
        const f = r.frontier[id];
        if (f.rps == null) return row(r.entrant, [], "", absentText(f.absent));
        const textValue = `${int(f.rps)} @ c=${f.concurrency}${f.lower_bound ? " (lower bound)" : ""}`;
        const cellNote = r.key !== block.headline_cell ? ` (${cellLabel(r.key)})` : "";
        return row(r.entrant, [{ x: sc.pos(f.rps), series: 1, name: `p99 under ${text}`, text: `${int(f.rps)} req/s at c=${f.concurrency}` }], textValue + cellNote, "");
      })
      .join("")
      .replace(/<div class="bench-track">/g, `<div class="bench-track">${grid(sc)}`);
    return `<div class="bench-panel" data-bound="${id}"><div class="bench-plot">${body}${axis(sc, "req/s")}</div></div>`;
  }).join("");
  return figure(
    "frontier",
    "Throughput at a tail-latency bound",
    `Requests per second with no failures and p99 under the bound, at the concurrency shown. Higher is better. Cell ${cellLabel(block.headline_cell)}.`,
    `<div class="bench-seg" role="radiogroup" aria-label="Tail-latency bound">${seg}</div>${panels}`,
  );
}

const CHARTS = {
  matrix: matrixChart,
  latency: (b) =>
    dotChart(b, {
      kind: "latency",
      title: "Added latency at concurrency 1",
      subtitle: "Gateway minus direct to the mock, log scale. Lower is better.",
      unit: "µs",
      series: [
        { field: "added_latency_p50_us", name: "p50", fmt: (v) => `${int(v)} µs` },
        { field: "added_latency_p99_us", name: "p99", fmt: (v) => `${int(v)} µs` },
      ],
      value: ([p50, p99]) => `${int(p50)} / ${int(p99)} µs`,
    }),
  cpu: (b) =>
    dotChart(b, {
      kind: "cpu",
      title: "CPU per request",
      subtitle: "Microseconds of gateway CPU per request at concurrency 8, log scale. Lower is better.",
      unit: "µs",
      series: [{ field: "cpu_us_per_request", name: "CPU per request", fmt: (v) => `${cpu(v)} µs` }],
      value: ([v]) => `${cpu(v)} µs`,
    }),
  frontier: frontierChart,
  ttft: (b) =>
    dotChart(b, {
      kind: "ttft",
      title: "Added time to first token",
      subtitle: "Streaming at concurrency 1, gateway minus direct, log scale. Lower is better.",
      unit: "µs",
      series: [
        { field: "added_ttft_p50_us", name: "p50", fmt: (v) => `${int(v)} µs` },
        { field: "added_ttft_p99_us", name: "p99", fmt: (v) => `${int(v)} µs` },
      ],
      value: ([p50, p99]) => `${int(p50)} / ${int(p99)} µs`,
    }),
  streams: (b) =>
    dotChart(b, {
      kind: "streams",
      title: "Concurrent streams sustained",
      subtitle: "Streams carried with every frame delivered, log scale; frames per second and headroom beside. Higher is better.",
      unit: "streams",
      better: "higher",
      series: [{ field: "streams_sustained", name: "streams sustained", fmt: (v) => int(v) }],
      value: ([v], cell) => `${int(v)} · ${int(cell.streams_sustained_fps)} fps · ${ratio(cell.streams_sustained_headroom)}`,
    }),
  memory: (b) =>
    dotChart(b, {
      kind: "memory",
      title: "Resident memory",
      subtitle: "Idle, peak under load and after the load, log scale. Steady state and growth are in the table. Lower is better.",
      unit: "MiB",
      series: [
        { field: "idle_rss_mib", name: "idle", fmt: (v) => `${mib(v)} MiB` },
        { field: "recovered_rss_mib", name: "post-load", fmt: (v) => `${mib(v)} MiB` },
        { field: "peak_rss_mib", name: "peak", fmt: (v) => `${mib(v)} MiB` },
      ],
      value: ([idle, post, peak]) => `${mib(idle)} · ${mib(post)} · ${mib(peak)}`,
    }),
};

// One tooltip for every mark, on hover and on keyboard focus. It enhances,
// never gates: each value is also in the chart's value column and the table.
const TOOLTIP = `(()=>{const t=document.createElement("div");t.className="bench-tip";t.hidden=true;t.setAttribute("role","status");document.body.append(t);const on=(e)=>{const m=e.target.closest&&e.target.closest(".bench-chart [data-value]");if(!m)return;const v=document.createElement("strong");v.textContent=m.dataset.value;const k=document.createElement("span");k.className="bench-tip-key s"+(m.dataset.series||"0");const l=document.createElement("span");l.textContent=m.dataset.label;t.replaceChildren(v,k,l);t.hidden=false;const r=m.getBoundingClientRect(),w=t.offsetWidth,h=t.offsetHeight;let x=r.left+r.width/2-w/2;x=Math.max(8,Math.min(x,innerWidth-w-8));let y=r.top-h-8;if(y<8)y=r.bottom+8;t.style.left=x+scrollX+"px";t.style.top=y+scrollY+"px"};const off=(e)=>{if(e.target.closest&&e.target.closest(".bench-chart [data-value]"))t.hidden=true};addEventListener("pointerover",on);addEventListener("pointerout",off);addEventListener("focusin",on);addEventListener("focusout",off);})();`;

const PLACEHOLDER = /<div data-bench-chart="([a-z]+)"><\/div>/g;

// Replaces the chart placeholders of a rendered page; null when it has none.
export function fillBenchCharts(html, block = reproduction) {
  if (!html.includes("data-bench-chart=")) return null;
  let first = true;
  return html.replace(PLACEHOLDER, (all, kind) => {
    // Own keys only: a placeholder named after an Object.prototype member
    // ("constructor") must stay a placeholder, not call that function.
    const draw = Object.hasOwn(CHARTS, kind) ? CHARTS[kind] : undefined;
    if (!draw || !block) return all;
    const chart = draw(block);
    if (!chart) return "";
    const script = first ? `<script>${TOOLTIP}</script>` : "";
    first = false;
    return chart + script;
  });
}
