#!/usr/bin/env python3
"""Start an Enterprise module under ee/.

    python3 scripts/new-ee-module.py <name> --flag <feature_flag> [--root DIR]

Creates ee/<name>/<name>.go (a module that registers one admin route in
init(), guarded by its flag) and ee/<name>/<name>_test.go, links the
package into cmd/gateway/main.go and both ee_wiring_test.go files, and
prints what else a new Enterprise flag needs. It never edits an existing
module and refuses a name that exists. The rule it implements is in
AGENTS.md ("Enterprise code lives in ee/") and https://m7gtw.com/docs/reference/enterprise-modules/.
"""
import argparse
import re
import sys
from pathlib import Path

MODULE = "github.com/m7gtw/gateway"
WIRING = ["cmd/gateway/main.go", "internal/gateway/ee_wiring_test.go", "api/ee_wiring_test.go"]

SOURCE = '''// Package {name} is the Enterprise {flag} feature, under the m7gtw
// Enterprise License. The core reaches it only through
// internal/eehooks; a build without this package leaves the feature off.
package {name}

import (
	"net/http"

	"{module}/internal/eehooks"
)

// flag is the feature flag that turns the module on; its edition is
// "enterprise" in internal/config/feature_editions.go.
const flag = "{flag}"

type module struct{{ h eehooks.Host }}

func init() {{
	eehooks.AdminRoutes = append(eehooks.AdminRoutes, eehooks.AdminRoute{{
		Pattern: "GET /api/admin/{route}",
		Handler: func(h eehooks.Host) http.HandlerFunc {{ return (&module{{h: h}}).status }},
	}})
}}

// status answers whether the feature is on. Replace it with the feature's
// own routes, jobs (eehooks.BackgroundJobs) and hooks.
func (m *module) status(w http.ResponseWriter, r *http.Request) {{
	if !m.h.RequireSession(w, r, false) {{
		return
	}}
	if !m.h.Config(r).Features[flag] {{
		m.h.Problem(w, http.StatusNotFound, "feature_disabled", "{title} is disabled")
		return
	}}
	m.h.JSON(w, http.StatusOK, map[string]any{{"enabled": true}})
}}
'''

TEST = '''package {name}

import (
	"testing"

	"{module}/internal/eehooks"
)

// The module registers its routes when it is linked in. Unit tests of its
// logic use gatewaytest.BareHost(gateway.New) or a small fake host (see
// ee/promptdelegations); end-to-end tests drive the linked routes.
func TestRoutesRegistered(t *testing.T) {{
	for _, r := range eehooks.AdminRoutes {{
		if r.Pattern == "GET /api/admin/{route}" {{
			return
		}}
	}}
	t.Fatal("the {name} module did not register its route")
}}
'''

CHECKLIST = """
Created ee/{name}. Linked into {wired}.

What a new Enterprise flag still needs (the tests name each one that is missing):
  - internal/config/config.go: the flag's line in the feature catalog
  - internal/config/feature_editions.go: "{flag}": "enterprise"
  - internal/config/feature_entitlements.go, edition.go (requires), feature_integrity_audit.json
  - config/gateway.yaml and deploy/helm/gateway/files/gateway.yaml: the default line
  - docs: the flag block with "| Edition | [Enterprise](editions.md) |", then
    python3 scripts/render-feature-flags.py
  - api/openapi.yaml for the routes, and the console if the feature has a screen
The core keeps only the call site: "if hook != nil {{ hook(...) }}" where the feature acts.
"""


def wire(path: Path, name: str) -> bool:
    """Adds the blank import of ee/<name> to the import block, sorted."""
    line = f'\t_ "{MODULE}/ee/{name}"\n'
    s = path.read_text(encoding="utf-8")
    if line in s:
        return False
    existing = list(re.finditer(r'^\t_ "' + re.escape(MODULE) + r'/ee/[a-z0-9]+"\n', s, re.M))
    if not existing:
        raise SystemExit(f"{path}: no ee/ blank import to place {name} beside")
    for m in existing:
        if m.group(0) > line:
            s = s[:m.start()] + line + s[m.start():]
            break
    else:
        last = existing[-1]
        s = s[:last.end()] + line + s[last.end():]
    path.write_text(s, encoding="utf-8")
    return True


def main(argv=None):
    p = argparse.ArgumentParser(description="Start an Enterprise module under ee/.")
    p.add_argument("name", help="package name: lowercase letters and digits, e.g. costforecast")
    p.add_argument("--flag", required=True, help="the Enterprise feature flag, e.g. cost_forecast")
    p.add_argument("--root", default=".", help="repository root")
    a = p.parse_args(argv)
    if not re.fullmatch(r"[a-z][a-z0-9]{1,30}", a.name):
        print("new-ee-module: the name is 2 to 31 lowercase letters and digits, starting with a letter", file=sys.stderr)
        return 2
    if not re.fullmatch(r"[a-z][a-z0-9_]{1,62}", a.flag):
        print("new-ee-module: the flag is lowercase snake_case", file=sys.stderr)
        return 2
    root = Path(a.root)
    pkg = root / "ee" / a.name
    if pkg.exists():
        print(f"new-ee-module: ee/{a.name} exists; change it in place", file=sys.stderr)
        return 1
    for w in WIRING:
        if not (root / w).is_file():
            print(f"new-ee-module: {w} not found under {root}", file=sys.stderr)
            return 1
    values = {"name": a.name, "flag": a.flag, "module": MODULE, "route": a.flag.replace("_", "-"),
              "title": a.flag.replace("_", " ").capitalize()}
    pkg.mkdir(parents=True)
    (pkg / f"{a.name}.go").write_text(SOURCE.format(**values), encoding="utf-8")
    (pkg / f"{a.name}_test.go").write_text(TEST.format(**values), encoding="utf-8")
    wired = [w for w in WIRING if wire(root / w, a.name)]
    print(CHECKLIST.format(name=a.name, flag=a.flag, wired=", ".join(wired) or "nothing new"))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
