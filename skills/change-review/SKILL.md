---
name: change-review
description: Review a change to m7gtw in two stages - finders who list every candidate problem, then one fresh verifier per candidate who tries to refute it - so that only confirmed correctness problems block, and every blocker comes with the input that triggers it and the wrong output it gives.
---

# Change review

The [contributor guide](../../AGENTS.md) asks for a second pair of eyes on every change: someone who did not write it checks the diff and the contract for counterexamples, edge cases and neighboring regressions. This skill is how that check runs. It separates finding from judging: a finder who has to defend every claim stops reporting the doubtful ones, and a doubtful one is often the real defect; a verifier who did not find the candidate has no reason to keep it alive.

## Stage 1: find

- **Who:** one or more reviewers who did not write the change, each given the diff, the contract it implements (its acceptance criteria, the OpenAPI, the docs page, the area guide) and the parts of the code the diff calls or is called by.
- **What they return:** every candidate, without filtering for confidence. Each names the file and line, the rule or contract it breaks, and why the reviewer suspects it. Uncertain candidates are listed, not dropped.
- **Where they look:** the cases the area's skill lists ([gateway change](../gateway-change/SKILL.md), [provider change](../provider-change/SKILL.md), [migration change](../migration-change/SKILL.md)); every list the change extended (a new member of an enumerated set reaches every list); every check, guard or assertion the diff removes or weakens; concurrency, retries and the second run of every write; tenancy (two organizations); unknown versus zero on every value that is measured or billed.

## Stage 2: verify, one fresh verifier per candidate

Each candidate goes to its own verifier, who did not find it and does not see any other verifier's conclusion. The verifier re-reads every cited line, looks for the strongest control on the path (a guard upstream, a constraint, a lock, a test that already covers the case) and returns exactly one verdict:

| Verdict | What it must carry | Effect |
| --- | --- | --- |
| **CONFIRMED** | the input that triggers it and the wrong output it gives, observed: a failing test, a request and its response, a query and its rows | a correctness problem blocks the change until it is fixed; the reproduction becomes the red test of the fix |
| **PLAUSIBLE** | the path that would trigger it and what would settle it (the test to write, the input to try) | does not block; the author settles it with that test, which turns it into CONFIRMED or REFUTED, or records it with its reason |
| **REFUTED** | the line that prevents it, quoted with its file and line number | closed |

- **Only a CONFIRMED correctness problem blocks.** Correctness means a wrong value recorded, computed or shown; a security, authorization or tenancy breach; lost or corrupted data; a crash or a hang; a broken contract (status, field, envelope, documented behavior). Style, naming and structure never block; a convention finding quotes the rule and the line that breaks it, and is fixed or answered.
- **A verifier never upgrades a verdict without evidence.** "It looks wrong" is PLAUSIBLE at most. A verdict that changes the cause, the trigger or the impact goes to another fresh verifier.
- **Every removed check is accounted for.** For each guard, assertion, constraint or check the diff deletes or relaxes, the change names the invariant it enforced and where that invariant is enforced now; "nowhere" is a CONFIRMED finding.

## After the verdicts

1. Fix each CONFIRMED problem with a test that fails for its reason before the fix and passes after, and fix the class when the same mistake sits elsewhere.
2. Settle or record each PLAUSIBLE one.
3. The fix gets a fresh review of its own diff: new finders, new verifiers. Repeat until no CONFIRMED correctness problem remains.
4. The change's description lists every candidate with its verdict and evidence: the reproduction, the settling test or the quoted line.
5. When the change touches a sensitive path (`scripts/sensitive-paths.txt`: money, authentication, migrations, workflows, release), the description also carries the record the pipeline and the CI require, under `## Review record`: `Reviewer` (who reviewed without having written the change; a second agent counts), `Read` (what was read, naming each area touched) and `Result` (the verdict, and what was found and settled).

