"""Private security snapshots: verify fully, commit once, never replace a bundle."""

import ctypes
from dataclasses import dataclass
import hashlib
import json
import math
import os
from pathlib import Path, PurePosixPath
import re
import stat
import sys
import unicodedata

MAX_BUNDLE_BYTES = 8 * 1024**3
MAX_FILES = 100000


class BundleError(Exception):
    """Constant source-free diagnostics only."""


class CommitUncertain(BundleError):
    """A complete immutable commit exists; final durability/cleanup is unproven."""


@dataclass(frozen=True)
class BundleCommit:
    path: Path
    manifest_sha256: str


def check(cancellation):
    if cancellation is not None:
        cancellation.check()


def strict_json(data):
    def pairs(items):
        result = {}
        for key, value in items:
            if key in result:
                raise BundleError("duplicate JSON field")
            result[key] = value
        return result
    def constant(_value):
        raise BundleError("nonfinite JSON number")
    def number(value):
        result = float(value)
        if not math.isfinite(result):
            raise BundleError("nonfinite JSON number")
        return result
    try:
        return json.loads(data, object_pairs_hook=pairs, parse_constant=constant, parse_float=number)
    except (ValueError, UnicodeError):
        raise BundleError("invalid JSON input") from None


def relative(name):
    if not isinstance(name, str):
        raise BundleError("unsafe bundle path")
    p = PurePosixPath(name)
    if (not name or not p.parts or p.is_absolute() or str(p) != name
            or any(part in ("..", ".git") for part in p.parts) or "\\" in name or "\x00" in name):
        raise BundleError("unsafe bundle path")
    return Path(*p.parts)


def open_directory(path, *, create=False, private=False):
    """Anchor every component, including components swapped during acquisition."""
    path = Path(path).absolute()
    if ".." in path.parts:
        raise BundleError("unsafe directory path")
    fd = os.open(path.anchor, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for part in path.parts[1:]:
            try:
                child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            except FileNotFoundError:
                if not create:
                    raise
                try:
                    os.mkdir(part, mode=0o700, dir_fd=fd)
                except FileExistsError:
                    pass  # A concurrent creator must still pass no-follow open.
                child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        info = os.fstat(fd)
        if private and (info.st_uid != os.geteuid() or info.st_mode & 0o077):
            raise BundleError("bundle output must be owner-only")
        result, fd = fd, None
        return result
    finally:
        if fd is not None:
            os.close(fd)


def open_beneath(root, path):
    fd = os.dup(root) if isinstance(root, int) else open_directory(root)
    try:
        parts = relative(path).parts
        for part in parts[:-1]:
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        return os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
    finally:
        os.close(fd)


def digest_fd(fd, cancellation=None):
    with os.fdopen(fd, "rb") as stream:
        before = os.fstat(stream.fileno())
        if not stat.S_ISREG(before.st_mode):
            raise BundleError("bundle input is not a regular file")
        digest, size = hashlib.sha256(), 0
        while True:
            check(cancellation)
            chunk = stream.read(1024 * 1024)
            if not chunk:
                break
            size += len(chunk)
            if size > MAX_BUNDLE_BYTES:
                raise BundleError("bundle input byte limit exceeded")
            digest.update(chunk)
        after = os.fstat(stream.fileno())
        identity = lambda s: (s.st_dev, s.st_ino, s.st_size, s.st_mtime_ns, s.st_ctime_ns)
        if identity(before) != identity(after) or size != before.st_size:
            raise BundleError("bundle input changed while hashing")
    return {"sha256": digest.hexdigest(), "bytes": size}


def digest_file(path, *, root=None, cancellation=None):
    fd = (open_beneath(root, path.relative_to(root).as_posix()) if root is not None else
          os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK))
    return digest_fd(fd, cancellation)


def walk_error(_error):
    raise BundleError("bundle directory could not be read completely")


def inventory_fd(root_fd, cancellation=None, *, durable=False):
    files, aliases, total = {}, set(), 0
    for parent, directories, names, fd in os.fwalk(".", topdown=not durable, onerror=walk_error,
                                                   follow_symlinks=False, dir_fd=root_fd):
        check(cancellation)
        for name in directories + names:
            check(cancellation)
            info = os.stat(name, dir_fd=fd, follow_symlinks=False)
            rel = (PurePosixPath(parent) / name).as_posix()
            relative(rel)
            canonical = unicodedata.normalize("NFC", rel).casefold()
            if canonical in aliases:
                raise BundleError("colliding bundle paths")
            aliases.add(canonical)
            if len(aliases) > MAX_FILES:
                raise BundleError("bundle entry-count limit exceeded")
            if stat.S_ISDIR(info.st_mode):
                continue
            if not stat.S_ISREG(info.st_mode):
                raise BundleError("bundle contains a symlink or special file")
            opened = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
            try:
                if durable:
                    os.fsync(opened)
            except BaseException:
                os.close(opened)
                raise
            data = digest_fd(opened, cancellation)
            total += data["bytes"]
            if total > MAX_BUNDLE_BYTES or len(files) >= MAX_FILES:
                raise BundleError("bundle capacity exceeded")
            files[rel] = data
        if durable:
            os.fsync(fd)
    if not files:
        raise BundleError("empty bundle payload")
    return dict(sorted(files.items()))


def inventory(root, cancellation=None):
    fd = open_directory(root)
    try:
        return inventory_fd(fd, cancellation)
    finally:
        os.close(fd)


def canonical_json(value):
    return (json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True, allow_nan=False) + "\n").encode()


def private_output(path):
    fd = open_directory(path, create=True, private=True)
    os.close(fd)
    return Path(path).absolute()


def publication_id(value):
    if not isinstance(value, str) or not re.fullmatch(r"[a-z0-9][a-z0-9._-]{0,79}", value) or value in (".", ".."):
        raise BundleError("invalid publication identifier")
    return value


def assert_output_identity(path, original_fd):
    current_fd = open_directory(path, private=True)
    try:
        old, current = os.fstat(original_fd), os.fstat(current_fd)
        if (old.st_dev, old.st_ino) != (current.st_dev, current.st_ino):
            raise BundleError("capture output identity changed")
    finally:
        os.close(current_fd)


def rename_exclusive(source_fd, source, destination_fd, destination):
    """Native no-replace rename only; no check-then-rename fallback."""
    library = ctypes.CDLL(None, use_errno=True)
    if sys.platform == "darwin":
        function, flag = getattr(library, "renameatx_np", None), 0x00000004  # SDK RENAME_EXCL
    elif sys.platform == "linux":
        function, flag = getattr(library, "renameat2", None), 1  # RENAME_NOREPLACE
    else:
        function, flag = None, None
    if function is None:
        raise BundleError("native exclusive rename is unsupported")
    function.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
    function.restype = ctypes.c_int
    if function(source_fd, os.fsencode(source), destination_fd, os.fsencode(destination), flag):
        raise OSError(ctypes.get_errno(), "exclusive bundle commit failed")


def verify_fd(root_fd, publication, cancellation=None):
    publication_id(publication)
    manifest_fd = open_beneath(root_fd, "manifest.json")
    with os.fdopen(manifest_fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > 32 * 1024**2:
            raise BundleError("invalid bundle commit record")
        raw = stream.read(32 * 1024**2 + 1)
    data = strict_json(raw)
    if (not isinstance(data, dict) or type(data.get("schema")) is not int or data["schema"] != 1
            or data.get("publication") != publication
            or not isinstance(data.get("artifacts"), dict) or not data["artifacts"]):
        raise BundleError("invalid bundle manifest")
    for name, item in data["artifacts"].items():
        relative(name)
        if (not isinstance(item, dict) or set(item) != {"sha256", "bytes"}
                or not isinstance(item["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", item["sha256"])
                or type(item["bytes"]) is not int or not 0 <= item["bytes"] <= MAX_BUNDLE_BYTES):
            raise BundleError("invalid artifact identity")
    payload_fd = os.open("data", os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=root_fd)
    try:
        if inventory_fd(payload_fd, cancellation) != data["artifacts"]:
            raise BundleError("bundle integrity mismatch")
    finally:
        os.close(payload_fd)
    if set(os.listdir(root_fd)) != {"manifest.json", "data"}:
        raise BundleError("unexpected bundle member")
    check(cancellation)
    return data


def verify(path, cancellation=None):
    fd = open_directory(path)
    try:
        return verify_fd(fd, Path(path).name, cancellation)
    finally:
        os.close(fd)


def publish(staging, output, publication, metadata, cancellation, *, output_fd=None):
    publication_id(publication)
    owned_fd = output_fd is None
    output_fd = open_directory(output, create=True, private=True) if owned_fd else output_fd
    stage_fd = open_directory(staging)
    candidate_fd = payload_fd = None
    committed = False
    try:
        os.mkdir("candidate", mode=0o700, dir_fd=stage_fd)
        candidate_fd = os.open("candidate", os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=stage_fd)
        os.rename("payload", "data", src_dir_fd=stage_fd, dst_dir_fd=candidate_fd)
        payload_fd = os.open("data", os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=candidate_fd)
        metadata = dict(metadata)
        metadata.update(schema=1, publication=publication,
                        artifacts=inventory_fd(payload_fd, cancellation, durable=True))
        raw = canonical_json(metadata)
        fd = os.open("manifest.json", os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                     0o600, dir_fd=candidate_fd)
        with os.fdopen(fd, "wb") as stream:
            stream.write(raw)
            stream.flush()
            os.fsync(stream.fileno())
        os.fsync(candidate_fd)
        verify_fd(candidate_fd, publication, cancellation)
        check(cancellation)
        rename_exclusive(stage_fd, "candidate", output_fd, publication)
        committed = True  # Linearization point: never roll this commit back.
        os.fsync(stage_fd)
        os.fsync(output_fd)
        assert_output_identity(output, output_fd)
        check(cancellation)
        return BundleCommit(Path(output) / publication, hashlib.sha256(raw).hexdigest())
    except BaseException:
        if committed:
            raise CommitUncertain("bundle committed; completion is uncertain; no ship verdict") from None
        raise
    finally:
        failed = False
        for fd in (payload_fd, candidate_fd, stage_fd, output_fd if owned_fd else None):
            if fd is not None:
                try:
                    os.close(fd)
                except OSError:
                    failed = True
        if failed:
            if committed:
                raise CommitUncertain("bundle committed; descriptor cleanup uncertain; no ship verdict") from None
            raise BundleError("bundle descriptor cleanup failed") from None
