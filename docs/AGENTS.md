# Documentation guide

Read this with the [contributor guide](../AGENTS.md) before changing `docs/`: the reader pages the documentation site publishes, the benchmarks and the performance results. The site that builds them has its own [guide](../docs-site/AGENTS.md). Every rule of the contributor guide applies here as well, neutral names included; this file adds the rules for documentation and never relaxes one.

## What a change documents

- A change is done with its reader documentation and the site copy at full detail: how to enable it, every field with its default and bounds, what external systems must send, limits and upgrade notes. An operator-visible change also updates the Quickstart, the deployment modes and the parameter reference, then the site copy (`node docs-site/scripts/sync-docs.mjs`).
- Every operator parameter and variable is explained on a published page; `scripts/check-docs-coverage` fails on one that is not.
- Every feature flag has exactly one block (a heading "`<id>` flag" and the Field/Value table) that matches the code: compiled and shipped defaults, run time or restart, prerequisites. `docs/variables.md` lists all of them and is generated: after a new or changed flag block, run `go run ./scripts/render-feature-flags`; the gate runs it with `--check`.

## How a reader page reads

- The documentation is in English only, like the rest of the site: no translated page, no locale and no language switch.
- Write for someone who does not know the gateway and may be deploying it for the first time. Say what to do, in what order and why, with the recommended value and, where one exists, the measured number behind it; lead with the path that works, then the options. No change history, defect lists or internal jargon on a reader page.
- Each flag and each parameter states what it does, its default and allowed values, what changes when it is on and off (behaviour, cost, performance, data kept, security), what it requires, where to set it (YAML, API, console) and a minimal working example, in one layout across pages. Steps are numbered, with the exact command, the expected result and the common failures. Take behaviour from the code; never invent it.
- Open with a short answer-first summary; paragraphs of about 60 words with one idea each; headings that name their subject; lists for options, tables with header rows for numbers and parameters, asides for notes and warnings, tagged code fences, nothing hidden in images or scripts. `scripts/check-paragraph-length` refuses a prose paragraph or list item over 90 words on a published page; its reviewed exceptions are in `scripts/paragraph-length-allowed.txt`, one reason per entry.
- Pages are text and examples by default. Add a screenshot only where text alone would leave a reader unsure, about one page in ten; screenshots taken as evidence stay out of the pages.
- Link text is words ("See …", or a whole card), never a URL path; a file name an agent looks for, such as `llms.txt`, may be the link text.

## Where pages go

- A new reader page enters `docs-site/navigation.mjs`; contributor contracts and internal records stay off the site. No redirect pages: fix the links when a page moves. A versioned page never links to an ignored internal record; `go run ./scripts/verify-docs` refuses it, with a missing stamp, title or link target.
- Comparative benchmarks live only under `docs/benchmarks/`, local load results only under `docs/performance/`; neither goes under the operate section, and a performance file name never says "benchmark". Published tables are generated from the recorded JSON, never edited by hand.
- Other gateways and reference tools are named only under `docs/benchmarks/` and the reviewed paths of `scripts/neutral-names-allowed-paths.txt`; run `go run ./scripts/check-neutral-names` before committing.
- `docs/offline-bundle.md` is the one page the public repository ships (the offline bundle carries it as its instructions): write it public-clean.
