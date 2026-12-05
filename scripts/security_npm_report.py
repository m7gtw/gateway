"""npm 11 auditReportVersion 2 shape, lock references and inventory coverage."""

from security_bundle import BundleError

SEVERITIES = ("info", "low", "moderate", "high", "critical")
CLASSES = ("dev", "optional", "peer", "peerOptional")


def text(value):
    return isinstance(value, str) and bool(value)


def lock_inventory(lock):
    packages = lock.get("packages") if isinstance(lock, dict) else None
    if (not isinstance(packages, dict) or "" not in packages or len(packages) < 2
            or lock.get("lockfileVersion") != 3):
        raise BundleError("unsupported npm lock profile")
    counts = dict.fromkeys(("prod", *CLASSES), 0)
    names = {}
    for path, item in packages.items():
        if not isinstance(item, dict) or item.get("link") or (not path and item.get("workspaces")):
            raise BundleError("npm linked/workspace profiles require separate coverage")
        marked = False
        for kind in CLASSES:
            if kind in item and type(item[kind]) is not bool:
                raise BundleError("invalid npm lock dependency class")
            if item.get(kind):
                counts[kind] += 1
                marked = True
        if not marked:
            counts["prod"] += 1  # Exact npm report includes the root here.
        if path:
            if not path.startswith("node_modules/") or not text(item.get("version")):
                raise BundleError("npm lock dependency lacks a supported version/location")
            name = item.get("name") or path.rsplit("node_modules/", 1)[-1]
            if not text(name):
                raise BundleError("invalid npm lock package identity")
            names[path] = name
    counts["total"] = len(packages) - 1
    roots = set()
    for kind in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
        declared = packages[""].get(kind, {})
        if not isinstance(declared, dict):
            raise BundleError("invalid npm root dependency inventory")
        roots.update("node_modules/" + name for name in declared)
    return counts, names, roots


def advisory(value):
    required = {"source", "name", "dependency", "title", "url", "severity", "range"}
    if (not isinstance(value, dict) or not required.issubset(value)
            or type(value["source"]) is not int or value["source"] <= 0
            or value["severity"] not in SEVERITIES
            or any(not text(value[k]) for k in ("name", "dependency", "title", "url"))
            or not isinstance(value["range"], str)):
        raise BundleError("incomplete npm direct advisory")
    if "cwe" in value:
        cwe = value["cwe"]
        if not isinstance(cwe, str) and not (isinstance(cwe, list) and all(isinstance(v, str) for v in cwe)):
            raise BundleError("invalid npm advisory CWE metadata")
    if "cvss" in value:
        cvss = value["cvss"]
        if not isinstance(cvss, dict) or not {"score", "vectorString"}.issubset(cvss):
            raise BundleError("invalid npm advisory CVSS metadata")
        score, vector = cvss["score"], cvss["vectorString"]
        if (score is not None and (type(score) not in (int, float) or not 0 <= score <= 10)
                or vector is not None and not isinstance(vector, str)):
            raise BundleError("invalid npm advisory CVSS metadata")


def validate(report, code, lock):
    if (not isinstance(report, dict) or set(report) != {"auditReportVersion", "vulnerabilities", "metadata"}
            or type(report["auditReportVersion"]) is not int or report["auditReportVersion"] != 2
            or not isinstance(report["vulnerabilities"], dict) or not isinstance(report["metadata"], dict)):
        raise BundleError("invalid npm audit report")
    expected_deps, locations, roots = lock_inventory(lock)
    metadata = report["metadata"]
    deps = metadata.get("dependencies")
    if (not isinstance(deps, dict) or any(type(v) is not int for v in deps.values())
            or deps != expected_deps):
        raise BundleError("npm audit dependency coverage is incomplete")
    counts = metadata.get("vulnerabilities")
    if (not isinstance(counts, dict) or set(counts) != {*SEVERITIES, "total"}
            or any(type(v) is not int or v < 0 for v in counts.values())
            or counts["total"] != sum(counts[k] for k in SEVERITIES)
            or counts["total"] != len(report["vulnerabilities"])):
        raise BundleError("inconsistent npm vulnerability counts")
    observed = dict.fromkeys(SEVERITIES, 0)
    findings = report["vulnerabilities"]
    for name, entry in findings.items():
        required = {"name", "severity", "isDirect", "via", "effects", "range", "nodes", "fixAvailable"}
        if (not isinstance(entry, dict) or not required.issubset(entry) or entry["name"] != name
                or entry["severity"] not in observed or type(entry["isDirect"]) is not bool
                or not isinstance(entry["range"], str)
                or not isinstance(entry["nodes"], list) or not entry["nodes"]
                or not all(isinstance(node, str) for node in entry["nodes"])
                or len(set(entry["nodes"])) != len(entry["nodes"])):
            raise BundleError("incomplete npm vulnerability entry")
        if any(node not in locations or locations[node] != name for node in entry["nodes"]):
            raise BundleError("npm finding refers to a foreign lock dependency")
        if entry["isDirect"] != any(node in roots for node in entry["nodes"]):
            raise BundleError("npm direct-dependency classification disagrees with lock")
        for field in ("via", "effects"):
            if not isinstance(entry[field], list) or field == "via" and not entry[field]:
                raise BundleError("incomplete npm advisory references")
            for value in entry[field]:
                if isinstance(value, str):
                    if value not in findings:
                        raise BundleError("npm finding has an unknown dependency reference")
                elif field == "via":
                    advisory(value)
                else:
                    raise BundleError("invalid npm effect reference")
        fix = entry["fixAvailable"]
        if type(fix) is not bool and (not isinstance(fix, dict)
                or not {"name", "version", "isSemVerMajor"}.issubset(fix)
                or not text(fix["name"]) or not text(fix["version"])
                or type(fix["isSemVerMajor"]) is not bool):
            raise BundleError("invalid npm fix metadata")
        if "fixBlockedByReleaseAge" in entry:
            blocked = entry["fixBlockedByReleaseAge"]
            if not isinstance(blocked, dict) or not text(blocked.get("version")) or not text(blocked.get("before")):
                raise BundleError("invalid npm release-age metadata")
        observed[entry["severity"]] += 1
    if any(observed[k] != counts[k] for k in SEVERITIES):
        raise BundleError("npm severity counts disagree with findings")
    policy_count = sum(counts[name] for name in ("low", "moderate", "high", "critical"))
    if type(code) is not int or code != (1 if policy_count else 0):
        raise BundleError("npm audit exit disagrees with report")
    return {"exit_code": code, "dependencies": expected_deps["total"], "vulnerabilities": counts}
