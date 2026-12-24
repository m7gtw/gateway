#!/usr/bin/env python3
"""Known-vulnerability gate over osv-scanner JSON reports.

Fails when the change introduces any known vulnerability (present at HEAD,
absent at the base), and always on a HIGH or CRITICAL one (CVSS >= 7.0 or a
HIGH/CRITICAL database severity), old or new. Older lower-severity findings
are listed, not blocking: they are fixed by the dependency updates, not by
whichever pull request happens to run next.

Usage: osv-gate.py HEAD.json BASE.json
"""
import json
import sys


def findings(path):
    try:
        data = json.load(open(path))
    except (OSError, ValueError) as error:
        sys.exit(f"osv gate: cannot read {path}: {error}")
    out = {}
    for result in data.get("results") or []:
        source = (result.get("source") or {}).get("path", "?")
        for package in result.get("packages") or []:
            info = package.get("package") or {}
            groups = {v: g for g in package.get("groups") or [] for v in g.get("ids", [])}
            for vuln in package.get("vulnerabilities") or []:
                score = groups.get(vuln.get("id"), {}).get("max_severity") or ""
                try:
                    score = float(score)
                except ValueError:
                    score = 0.0
                label = ((vuln.get("database_specific") or {}).get("severity") or "").upper()
                # Identity without the checkout path: the base is scanned
                # in another directory.
                key = (info.get("ecosystem"), info.get("name"), info.get("version"), vuln.get("id"))
                high = score >= 7.0 or label in ("HIGH", "CRITICAL")
                out[key] = (out.get(key, (False, ""))[0] or high, source)
    return out


def main(head_path, base_path):
    head, base = findings(head_path), findings(base_path)
    introduced = sorted(k for k in head if k not in base)
    severe = sorted(k for k, (high, _) in head.items() if high)
    old_low = sorted(k for k, (high, _) in head.items() if not high and k in base)
    fmt = lambda k: f"{k[0]} {k[1]}@{k[2]} {k[3]} ({head[k][1]})"
    for k in introduced:
        print("introduced:", fmt(k))
    for k in severe:
        if k not in introduced:
            print("high/critical:", fmt(k))
    print(f"osv gate: {len(head)} known vulnerabilities; {len(introduced)} introduced, "
          f"{len(severe)} high/critical, {len(old_low)} older lower-severity (not blocking)")
    return 1 if introduced or severe else 0


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:3]))
