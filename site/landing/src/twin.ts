// The Markdown twin of every m7gtw.com page outside /docs: the same words
// as the HTML, for agents and answer engines. Served at
// /index.md, /terms.md and /privacy.md.
import { readFileSync } from "node:fs";
import { COPY, QUICKSTART, BENCHMARKS, LEADERBOARD, CONTACT_EMAIL, LEGAL_UPDATED } from "./copy";
import { ours, fmt } from "./benchmark";
import { analyticsMarkdown } from "./markdown";
import { repoPath } from "./paths";

const ORIGIN = "https://m7gtw.com";
// Links and bold become Markdown; every other tag goes, repeated until none
// is left, so the text around a removed tag never joins into a new one.
const strip = (html: string) => {
  let out = html.replace(/<a [^>]*href="([^"]+)"[^>]*>([^<]*)<\/a>/g, "[$2]($1)").replace(/<\/?b>/g, "**");
  let previous: string;
  do {
    previous = out;
    out = out.replace(/<[^>]+>/g, "");
  } while (out !== previous);
  return out;
};

export function homeMarkdown(): string {
  const t = COPY;
  const n = fmt;
  const out: string[] = [];
  out.push(`# m7gtw: ${t.hero.title}`, "", t.hero.lead, "");
  out.push(`- ${t.hero.primary}: ${ORIGIN}${QUICKSTART}`, `- ${t.nav.docs}: ${ORIGIN}/docs/`, "");
  out.push(`- ${n(ours.p99)} µs: ${t.stats.p99}`, `- ${n(ours.rps)}: ${t.stats.rps}`, `- ${fmt(Math.round(ours.mib * 10) / 10)} MiB: ${t.stats.mem}`, `- ${ours.cells}: ${t.stats.cells}`, "", `${t.perf.method}: ${LEADERBOARD}`, `${t.perf.see}: ${ORIGIN}${BENCHMARKS}`, "");
  out.push(`## ${t.dropin.title}`, "", t.dropin.lead, "", "```python", "from openai import OpenAI", "", "client = OpenAI(", '    base_url="http://localhost:8080/v1",', "    api_key=GATEWAY_KEY,", ")", 'client.chat.completions.create(model="claude-sonnet", messages=[{"role": "user", "content": "Hello"}])', "```", "");
  out.push(`## ${t.journey.title}`, "", t.journey.lead, "");
  t.journey.steps.forEach(([title, text, path, cmp], i) => {
    out.push(`${i + 1}. **${title}.** ${text}${cmp ? ` ${t.journey.compared} ${cmp}` : ""} ${ORIGIN}${path}`);
  });
  out.push("", `${t.journey.all}: ${ORIGIN}/docs/features/`, "");
  out.push(`## ${t.quick.title}`, "", t.quick.lead, "", "```sh", "git clone https://github.com/m7gtw/gateway.git m7gtw && cd m7gtw", "export GATEWAY_IMAGE=gateway:local", 'scripts/build-image.sh "$GATEWAY_IMAGE"', "python3 scripts/bootstrap-local-secrets.py --target docker", "docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml up --no-build -d --wait", "```", "", `${ORIGIN}${QUICKSTART}`, "");
  out.push(`## m7 ai`, "", t.ask.title, "", t.ask.lead, "", strip(t.ask.more), "");
  out.push(`## ${t.editions.title}`, "", t.editions.lead, "", `- **${t.editions.coreMeta}:** ${t.editions.core}`, `- **Enterprise:** ${t.editions.ent}`, "", t.editions.terms, "");
  out.push(`## ${t.faq.title}`, "");
  for (const [q, a] of t.faq.items) out.push(`### ${q}`, "", a, "");
  out.push(`## ${t.contact.title}`, "", `${t.contact.lead} ${CONTACT_EMAIL}`, "");
  return out.join("\n");
}

export function legalMarkdown(page: "terms" | "privacy"): string {
  const md = readFileSync(repoPath("site", "landing", "src", "legal", `${page}.en.md`), "utf8");
  const analytics = page === "privacy" ? analyticsMarkdown(readFileSync(repoPath("site", "analytics", "content", "privacy-analytics.en.md"), "utf8")) : "";
  const [first, ...rest] = md.split("\n").filter((l) => !/^\*\*Last updated:\*\*/.test(l));
  return [first, "", `${COPY.legal.updated}: ${LEGAL_UPDATED.text}`, ...rest].join("\n").replace("{{analytics}}", analytics);
}
