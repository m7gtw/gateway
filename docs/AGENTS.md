# Documentation guide

Before editing `docs/` reader pages, benchmarks or performance results, read the [contributor guide](../AGENTS.md). See the [site build guide](../docs-site/AGENTS.md).

## What a change documents

- Complete each change with full-detail reader documentation and site copy covering enablement, every field with its default and bounds, what external systems must send, limits and upgrade notes. Operator-visible changes also update Quickstart, deployment modes and parameter reference before syncing (`node docs-site/scripts/sync-docs.mjs`).
- Every operator parameter and variable is explained on a published page; `scripts/check-docs-coverage.py` fails on one that is not.
- Every feature flag has exactly one block (a heading "`<id>` flag" and the Field/Value table) that matches the code: compiled and shipped defaults, run time or restart, prerequisites. `docs/variables.md` lists all of them and is generated: after a new or changed flag block, run `python3 scripts/render-feature-flags.py`; the gate runs it with `--check`.

## How a reader page reads

- The documentation is in English only, like the rest of the site: no translated page, no locale and no language switch.
- Write for someone who does not know the gateway and may be deploying it for the first time. Say what to do, in what order and why, with the recommended value and, where one exists, the measured number behind it; lead with the path that works, then the options. Omit change history, defect lists and internal jargon.
- Each flag and each parameter states what it does, its default and allowed values, what changes when it is on and off (behaviour, cost, performance, data kept, security), what it requires, where to set it (YAML, API, console) and a minimal working example, in one layout across pages. Steps are numbered, with the exact command, the expected result and the common failures. Take behaviour from the code; never invent it.
- Open with a short answer-first summary; paragraphs of about 60 words with one idea each; headings that name their subject; lists for options, tables with header rows for numbers and parameters, asides for notes and warnings, tagged code fences, nothing hidden in images or scripts. `scripts/check-paragraph-length.py` refuses a prose paragraph or list item over 90 words on a published page; its reviewed exceptions are in `scripts/paragraph-length-allowed.txt`, one reason per entry.
- Pages are text and examples by default. Add a screenshot only where text alone would leave a reader unsure, about one page in ten; screenshots taken as evidence stay out of the pages.
- Use words for links (“See …” or entire cards), never URL paths. Agent lookup filenames such as `llms.txt` can be link text.

## Where pages go

- A new reader page enters `docs-site/navigation.mjs`; contributor contracts and internal records stay off the site. No redirect pages: fix the links when a page moves. A versioned page never links to an ignored internal record; `scripts/verify-docs.py` refuses it, with a missing stamp, title or link target.
- Comparative benchmarks live only under `docs/benchmarks/`, local load results only under `docs/performance/`; neither goes under the operate section, and a performance file name never says "benchmark". Generate published tables from recorded JSON and never edit them by hand.
- Other gateways and reference tools are named only under `docs/benchmarks/` and the reviewed paths of `scripts/neutral-names-allowed-paths.txt`; run `scripts/check-neutral-names.py` before committing.
- `docs/offline-bundle.md` is the one page the public repository ships (the offline bundle carries it as its instructions): write it public-clean.
