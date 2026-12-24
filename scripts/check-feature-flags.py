#!/usr/bin/env python3
"""Every feature flag is documented and has its console control.

AGENTS.md rule 6: every capability has a documented catalog flag with
YAML/API/console parity. The flags are FeatureCatalog in
internal/config/config.go (the YAML features: block, the admin API's
feature_catalog and PUT/DELETE /api/v1/admin/features/{id} all read it).
This check fails on a flag that lacks either of:

  docs     an entry in the guide: the id, or features.<id>, in inline code on
           an explaining line of a published page (the notion of
           scripts/check-docs-coverage.py: outside fenced code, with three
           words of prose beside it)
  console  a control in the console. The console has no per-flag code: the
           Settings & sources list renders every row of the admin API's
           feature_catalog, with an Enable/Disable toggle (PUT, and Revert by
           DELETE) when the row is runtime_mutable and a "Rollout" notice
           otherwise. So a flag has its control when
           - the API projection (featureCatalogView, internal/gateway/admin.go)
             still lists the whole FeatureCatalog with runtime_mutable from
             config.RuntimeMutableFeature,
           - the console list (web/src/pages.tsx) still maps feature_catalog
             to rows whose toggle is guarded by runtime_mutable, and
           - the flag is runtime mutable: a flag RuntimeMutableFeature
             excludes is read once at startup and the console shows it
             without a control.
           A broken projection or list takes the control from every flag.

A flag that must stay without an entry or a control sits in EXCEPTIONS
with the statement of why; an entry that no longer matches a gap fails, so
the list cannot rot. --report prints every gap and exits 0. Static and
offline, well under a second; the built-in self-test proves
each check fails on a reintroduced gap.
"""
import re
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import parameter_sources as ps  # noqa: E402

# What each source held when the gate was written, far above zero: less
# means a source changed format (require_floors).
FLOORS = {"docs": 300, "console": 300}
SURFACES = ("docs", "console")
PROJECTION = "internal/gateway/admin.go"
CONSOLE_LIST = "web/src/pages.tsx"

# (surface, [exact flag ids], statement of why).
EXCEPTIONS = [
    ("console", ["admin_viewer", "budget_limits", "console_users", "content_key_rotation", "enterprise_license",
                 "enterprise_trial", "external_authorization", "feature_management", "federated_jit", "gitops_source_of_truth",
                 "granular_rbac", "jwt_inference", "mcp_execution", "membership_roles", "oidc_backchannel_logout",
                 "oidc_epoch_guard", "oidc_group_policy", "oidc_login", "organizations", "otlp_logs", "otlp_metrics",
                 "otlp_traces", "provider_key_rotation", "secret_files", "secret_manager", "session_key_rotation",
                 "source_ip_controls", "stream_admission", "team_admin_console", "team_policy_enforcement",
                 "team_policy_management", "team_scoped_console", "tpd_limits", "tpm_limits", "ui"],
     "read once at startup (config.RuntimeMutableFeature excludes it): the resources it gates are built at boot, so "
     "the console's Settings & sources list shows its state and source with a Rollout notice and no toggle; the "
     "operator changes it in the YAML and rolls the gateway out (docs/configuration-parity.md: boot flags require a rollout)"),
]

# The API projection: one row per FeatureCatalog entry, runtime_mutable from
# the Go classification.
PROJECTION_LOOP = re.compile(r"func \(s \*Server\) featureCatalogView\(.*?\n\}", re.S)
PROJECTION_ROW = re.compile(r'for _, f := range config\.FeatureCatalog \{.*?"id": f\.ID,.*?"runtime_mutable": config\.RuntimeMutableFeature\(f\.ID\)', re.S)
# The console list: feature_catalog mapped to rows, a toggle that PUTs the
# flag guarded by runtime_mutable.
CONSOLE_SOURCE = re.compile(r"config\?\.feature_catalog \|\| \[\]")
CONSOLE_ROWS = re.compile(
    r"(?:features\.map|const inGroup = features\.filter\(\(f\) => flagMenuGroup\(f\) === name\);.*?inGroup\.map)"
    r"\(\(feature\) =>.*?feature\.runtime_mutable &&.*?changeFeature\(\s*feature\.id,\s*!(?:feature\.enabled|requested),?\s*\)",
    re.S,
)
CONSOLE_PUT = re.compile(r"`/features/\$\{encodeURIComponent\(id\)\}`")


def console_contract(root):
    """Problems with the generic control every flag relies on ([] when the
    projection and the console list are intact)."""
    problems = []
    projection = (root / PROJECTION).read_text(encoding="utf-8") if (root / PROJECTION).is_file() else ""
    body = PROJECTION_LOOP.search(projection)
    if not body or not PROJECTION_ROW.search(body.group()):
        problems.append(f"{PROJECTION}: featureCatalogView no longer lists every FeatureCatalog flag with runtime_mutable")
    console = (root / CONSOLE_LIST).read_text(encoding="utf-8") if (root / CONSOLE_LIST).is_file() else ""
    if not (CONSOLE_SOURCE.search(console) and CONSOLE_ROWS.search(console) and CONSOLE_PUT.search(console)):
        problems.append(f"{CONSOLE_LIST}: the Settings & sources list no longer renders feature_catalog rows with a runtime_mutable toggle")
    return problems


def gaps_of(root):
    flags, boot_only = ps.feature_catalog(root)
    if len(flags) < 100:
        raise SystemExit(f"feature flags: only {len(flags)} flags read from internal/config/config.go; the FeatureCatalog format changed")
    guide = ps.Guide(ps.guide_pages(root))
    broken = console_contract(root)
    gaps = {}
    for flag, group, description in flags:
        if not (guide.names(flag) or guide.names("features." + flag)):
            gaps[("docs", flag)] = {"group": group}
        if broken:
            gaps[("console", flag)] = {"group": group, "note": "; ".join(broken)}
        elif flag in boot_only:
            gaps[("console", flag)] = {"group": group, "note": "read once at startup (RuntimeMutableFeature): shown without a toggle"}
    return gaps, {"docs": len(flags), "console": len(flags)}


def check(root=ps.ROOT, exceptions=None):
    """Returns (open gaps, stale exceptions, checked counts)."""
    gaps, checked = gaps_of(root)
    if root == ps.ROOT:
        ps.require_floors("feature flags", checked, FLOORS)
    open_gaps, stale = ps.apply_exceptions(gaps, EXCEPTIONS if exceptions is None else exceptions)
    return open_gaps, stale, checked


def main(argv):
    return ps.gate_main(argv, "feature flags", check, SURFACES,
                        "feature flags: document each flag in a published guide page and keep its console control, "
                        "or add it to EXCEPTIONS in scripts/check-feature-flags.py with the statement of why")


def _self_test():
    import sys
    import unittest
    import parameter_gate_fixture as fx  # noqa: E402

    flags = sys.modules[__name__]

    CONFIG = "internal/config/config.go"

    NEW_FLAG = fx.replace('\t{"ui", "Console", "Boot: the console"},\n', '\t{"ui", "Console", "Boot: the console"},\n\t{"batch_api", "APIs", "Batches"},\n')

    class CheckFeatureFlags(unittest.TestCase):

        def gaps(self, changes=None, exceptions=()):
            gaps, stale, _ = flags.check(fx.tree(self, changes), list(exceptions))
            return sorted(gaps), stale

        def test_documented_runtime_flags_pass(self):
            self.assertEqual(self.gaps(), ([], []))

        def test_an_undocumented_flag_is_reported(self):
            self.assertEqual(self.gaps({CONFIG: NEW_FLAG}), ([("docs", "batch_api")], []))

    suite = unittest.TestSuite([
        CheckFeatureFlags('test_an_undocumented_flag_is_reported'),
        CheckFeatureFlags('test_documented_runtime_flags_pass'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main(sys.argv[1:]))
