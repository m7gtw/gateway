// The performance section's numbers: m7gtw's own row, read at build
// time from the recorded benchmark data, docs/benchmarks/reproduction.json,
// so no number on the page is typed by hand (AGENTS.md: published tables
// come from recorded JSON). The headline cell is the one the reproduction
// names.
import { readFileSync } from "node:fs";
import { repoPath } from "./paths";

interface Cell {
  added_latency_p50_us?: number;
  added_latency_p99_us?: number;
  steady_state_rss_mib?: number;
  frontier?: Record<string, { rps: number | null }>;
}
interface Entrant {
  id: string;
  ours: boolean;
  measured_at: string;
  cells: Record<string, Cell>;
}
interface Reproduction {
  headline_cell: string;
  entrants: Entrant[];
}

const data: Reproduction = JSON.parse(readFileSync(repoPath("docs", "benchmarks", "reproduction.json"), "utf8"));

const cell = data.headline_cell;
const measuredCells = (e: Entrant) => Object.values(e.cells).filter((c) => typeof c.added_latency_p50_us === "number").length;
const current = data.entrants.find((e) => e.ours && e.id === "m7gtw-current" && e.cells[cell]?.added_latency_p99_us != null);
if (!current) throw new Error("benchmark.ts: reproduction.json has no current row of this product");
const c = current.cells[cell];

/** m7gtw's current build on the headline cell; the landing names no other gateway. */
export const ours = {
  p50: c.added_latency_p50_us!,
  p99: c.added_latency_p99_us!,
  rps: Math.round(c.frontier?.none?.rps ?? 0),
  mib: c.steady_state_rss_mib ?? 0,
  cells: measuredCells(current),
  date: current.measured_at.slice(0, 10),
};

export const fmt = (n: number) => new Intl.NumberFormat("en-US", { maximumFractionDigits: 1 }).format(n);
