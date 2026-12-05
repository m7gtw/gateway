"""Validate the complete public Go vulnerability database bulk format."""

from collections import Counter
from datetime import datetime, timezone
from pathlib import Path
import re
import stat
import zipfile

from security_bundle import BundleError, strict_json

ID = re.compile(r"GO-[0-9]{4}-[0-9]{4,}")
INDEXES = {"index/db.json", "index/modules.json", "index/vulns.json"}
MAX_JSON_BYTES = 16 * 1024**2
MAX_EXPANDED_BYTES = 512 * 1024**2
MAX_ARCHIVE_BYTES = 128 * 1024**2


def timestamp(value):
    if not isinstance(value, str):
        raise BundleError("invalid advisory timestamp")
    match = re.fullmatch(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{1,9}))?(Z|[+-][0-9]{2}:[0-9]{2})", value)
    if match is None:
        raise BundleError("invalid advisory timestamp")
    try:
        parsed = datetime.fromisoformat(match[1] + match[3].replace("Z", "+00:00"))
        delta = parsed.astimezone(timezone.utc) - datetime(1970, 1, 1, tzinfo=timezone.utc)
    except (ValueError, OverflowError):
        raise BundleError("invalid advisory timestamp") from None
    seconds = delta.days * 86400 + delta.seconds
    return seconds * 10**9 + int((match[2] or "").ljust(9, "0"))


def unpack(archive, target, cancellation):
    if archive.stat().st_size > MAX_ARCHIVE_BYTES:
        raise BundleError("Go archive byte limit exceeded")
    with zipfile.ZipFile(archive) as source:
        infos = source.infolist()
        names = [entry.filename for entry in infos]
        if not 4 <= len(names) <= 100000 or len(set(names)) != len(names):
            raise BundleError("invalid Go archive member inventory")
        total = 0
        for entry in infos:
            mode = entry.external_attr >> 16
            if (entry.filename not in INDEXES and not re.fullmatch(r"ID/GO-[0-9]{4}-[0-9]{4,}\.json", entry.filename)
                    or stat.S_IFMT(mode) not in (0, stat.S_IFREG)
                    or entry.flag_bits & 1 or entry.file_size > MAX_JSON_BYTES
                    or entry.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED)):
                raise BundleError("unsupported Go archive member")
            total += entry.file_size
        if total > MAX_EXPANDED_BYTES or not INDEXES.issubset(names):
            raise BundleError("incomplete or oversized Go archive")
        target.mkdir(mode=0o700)
        for entry in infos:
            cancellation.check()
            content = source.read(entry)  # CRC and expanded size checked by ZipFile.
            if len(content) != entry.file_size:
                raise BundleError("incomplete Go archive member")
            # Exact allowed names above exclude traversal, aliases and nesting.
            path = target / entry.filename
            path.parent.mkdir(exist_ok=True)
            with path.open("xb") as output:
                output.write(content)
    return validate(target, cancellation)


def validate(root, cancellation):
    meta = strict_json((root / "index/db.json").read_bytes())
    modules = strict_json((root / "index/modules.json").read_bytes())
    vulns = strict_json((root / "index/vulns.json").read_bytes())
    if not isinstance(meta, dict) or not isinstance(modules, list) or not modules or not isinstance(vulns, list) or not vulns:
        raise BundleError("invalid Go database indexes")
    database_modified = timestamp(meta.get("modified"))
    ids, declared_modules, observed_modules, modified = set(), Counter(), Counter(), {}
    for entry in vulns:
        cancellation.check()
        if not isinstance(entry, dict) or not isinstance(entry.get("id"), str) or not ID.fullmatch(entry["id"]) or entry["id"] in ids:
            raise BundleError("invalid vulnerability index identity")
        identifier = entry["id"]
        ids.add(identifier)
        indexed_modified = timestamp(entry.get("modified"))
        data = strict_json((root / "ID" / (identifier + ".json")).read_bytes())
        if (not isinstance(data, dict) or data.get("id") != identifier
                or timestamp(data.get("modified")) != indexed_modified
                or not isinstance(data.get("affected"), list)):
            raise BundleError("Go advisory does not match its index")
        modified[identifier] = indexed_modified
        for affected in data["affected"]:
            package = affected.get("package", {})
            if package.get("ecosystem") != "Go" or not isinstance(package.get("name"), str) or not package["name"]:
                raise BundleError("invalid Go affected-module identity")
            observed_modules[(package["name"], identifier)] += 1
    actual_ids = {p.stem for p in (root / "ID").iterdir()}
    if ids != actual_ids or max(modified.values()) != database_modified:
        raise BundleError("Go advisory inventory is incomplete")
    paths = set()
    for module in modules:
        cancellation.check()
        if (not isinstance(module, dict) or not isinstance(module.get("path"), str)
                or not module["path"] or module["path"] in paths
                or not isinstance(module.get("vulns"), list) or not module["vulns"]):
            raise BundleError("invalid Go module index")
        paths.add(module["path"])
        for item in module["vulns"]:
            identifier = item.get("id")
            pair = (module["path"], identifier)
            if (identifier not in ids or timestamp(item.get("modified")) != modified[identifier]
                    or not isinstance(item.get("fixed", ""), str)):
                raise BundleError("invalid Go module vulnerability reference")
            declared_modules[pair] += 1
    if declared_modules != observed_modules:
        raise BundleError("Go affected-module coverage is incomplete")
    return {"advisories": len(ids), "modules": len(paths),
            "module_references": sum(declared_modules.values()), "publisher_modified": meta["modified"]}
