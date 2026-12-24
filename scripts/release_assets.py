#!/usr/bin/env python3
"""The files a release attaches to its GitHub page. Standard library only.

A release ships the gateway as one executable per target, next to the image:

  m7gtw-<version>-<os>-<arch>.tar.gz   linux and darwin, amd64 and arm64
  m7gtw-<version>-<os>-<arch>.zip      windows, amd64 and arm64
  m7gtw-<version>-openapi.yaml         the HTTP contract, api/openapi.yaml
  m7gtw-<version>-sbom.cdx.json        the CycloneDX SBOM of the source, the
                                       one the release scan wrote and judged
  SHA256SUMS                           one line per file above
  <file>.sigstore.json                 the keyless signature of each archive
                                       and of SHA256SUMS (public releases)

Each archive holds one directory, m7gtw-<version>-<os>-<arch>/, with the
executable (gateway, gateway.exe), LICENSE, ee/LICENSE, the notices of the
embedded third-party catalog, the default configuration as a reference and a
README.txt. Archives are written without the build's clock, user or file
order, so the same inputs give the same bytes.

  pack --binaries DIR --edition DIR --version V --epoch N --out DIR
      DIR/<os>-<arch>/gateway[.exe] for every target, and the output of
      `go run ./cmd/edition`. Writes the archives, the OpenAPI document and
      SHA256SUMS; prints SHA256SUMS's own SHA-256, which the build job hands
      to the jobs after it.

  verify --assets DIR --version V [--sums-sha256 HEX] [--final]
      Fails unless DIR holds exactly the release's files, SHA256SUMS has the
      given SHA-256 and lists each of them with its digest, and every archive
      holds exactly its members. --final also requires the SBOM.

  finalize --assets DIR --version V --sums-sha256 HEX --sbom FILE
           --sbom-sha256 HEX
      After `verify`, adds the scan's SBOM and its line to SHA256SUMS. The
      SBOM must have the SHA-256 the scan job stated, and SHA256SUMS the
      build's (checked before any archive is opened). A second run with the
      same SBOM writes nothing. Prints the new SHA-256 of SHA256SUMS.

  record --assets DIR --version V
      Prints the JSON list the release record keeps: name, sha256 and size
      of every file, signatures included, after `verify --final`.

  binary --archive FILE --out FILE
      Writes the archive's executable to FILE.

  signed --version V, openapi --version V
      Print the names of the files a public release signs, and the name of
      the OpenAPI document (scripts/sign-release-assets.sh reads them).
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import stat
import sys
import tarfile
import time
import zipfile

ROOT = Path(__file__).resolve().parent.parent
PRODUCT = "m7gtw"
VERSION = re.compile(r"^(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-rc\.[1-9][0-9]*)?$")
SHA256 = re.compile(r"^[0-9a-f]{64}$")
TARGETS = (("linux", "amd64"), ("linux", "arm64"), ("darwin", "amd64"), ("darwin", "arm64"),
           ("windows", "amd64"), ("windows", "arm64"))
SUMS = "SHA256SUMS"
SIGNATURE = ".sigstore.json"
# Files of the source tree every archive carries, by their path inside it.
NOTICES = (("LICENSE", "LICENSE"), ("ee/LICENSE", "ee/LICENSE"),
           ("internal/gateway/third_party/codex/LICENSE", "third_party/codex/LICENSE"),
           ("internal/gateway/third_party/codex/NOTICE", "third_party/codex/NOTICE"),
           ("internal/gateway/third_party/codex/SOURCE.json", "third_party/codex/SOURCE.json"))
EDITION = (("config/gateway.yaml", "config/gateway.yaml"),
           ("config/edition-defaults.json", "config/edition-defaults.json"))
MAX_BINARY = 1 << 30
# The ZIP format cannot hold a time before 1980.
ZIP_EPOCH = 315532800

README = """m7gtw {version} for {goos}/{goarch}

m7gtw is a self-hosted AI gateway: one executable with the console embedded.
It needs a PostgreSQL 16 or later that you provide, and nothing else.

  {binary} version     what this build is (version, commit, platform)
  {binary} validate    checks the configuration and exits
  {binary}             starts the gateway (set GATEWAY_DATABASE_URL first)

Install, verify and first run, step by step:
  https://m7gtw.com/docs/start/install-binary/

Files
  {binary:<28} the gateway
  config/gateway.yaml          the default configuration, as a reference: the
                               executable embeds it and uses it when
                               GATEWAY_CONFIG is unset
  config/edition-defaults.json the feature defaults of this build
  LICENSE                      Apache License 2.0, everything outside ee/
  ee/LICENSE                   m7gtw Enterprise License, the Enterprise
                               modules compiled into this executable
  third_party/codex/           notices of the embedded Codex CLI catalog

Verify this download with SHA256SUMS and its signature before running it;
the release page lists the commands.
"""


class AssetError(Exception):
    pass


def check_version(version):
    if not VERSION.fullmatch(version or ""):
        raise AssetError(f"{version!r} is not a release version (X.Y.Z or X.Y.Z-rc.N)")
    return version


def binary_name(goos):
    return "gateway.exe" if goos == "windows" else "gateway"


def archive_name(version, goos, goarch):
    return f"{PRODUCT}-{version}-{goos}-{goarch}" + (".zip" if goos == "windows" else ".tar.gz")


def openapi_name(version):
    return f"{PRODUCT}-{version}-openapi.yaml"


def sbom_name(version):
    return f"{PRODUCT}-{version}-sbom.cdx.json"


def built_names(version):
    return sorted([archive_name(version, *t) for t in TARGETS] + [openapi_name(version)])


def signed_names(version):
    """The files a public release signs: each archive and the checksums."""
    return sorted([archive_name(version, *t) for t in TARGETS] + [SUMS])


def members(version, goos, goarch):
    """The exact paths inside one archive, with whether each is executable."""
    top = f"{PRODUCT}-{version}-{goos}-{goarch}"
    names = [(binary_name(goos), True), ("README.txt", False)]
    names += [(inside, False) for _, inside in NOTICES + EDITION]
    return {f"{top}/{name}": executable for name, executable in names}


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, "rb") as handle:
        for block in iter(lambda: handle.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def read_file(path, what):
    try:
        data = Path(path).read_bytes()
    except OSError:
        raise AssetError(f"{what} is missing: {path}") from None
    if not data:
        raise AssetError(f"{what} is empty: {path}")
    return data


def write_tar(path, entries, epoch):
    """entries: sorted (name, bytes, executable). No clock, user or host in the bytes."""
    with open(path, "wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", fileobj=raw, compresslevel=9, mtime=0) as packed:
            with tarfile.open(fileobj=packed, mode="w", format=tarfile.USTAR_FORMAT) as tar:
                for name, data, executable in entries:
                    info = tarfile.TarInfo(name)
                    info.size, info.mtime, info.mode = len(data), epoch, 0o755 if executable else 0o644
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    tar.addfile(info, io.BytesIO(data))


def write_zip(path, entries, epoch):
    when = time.gmtime(max(epoch, ZIP_EPOCH))[:6]
    with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for name, data, executable in entries:
            info = zipfile.ZipInfo(name, date_time=when)
            info.compress_type = zipfile.ZIP_DEFLATED
            info.create_system = 3
            info.external_attr = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
            archive.writestr(info, data, compresslevel=9)


def write_sums(assets, names):
    text = "".join(f"{sha256_file(assets / name)}  {name}\n" for name in sorted(names))
    (assets / SUMS).write_text(text, encoding="ascii")
    return hashlib.sha256(text.encode("ascii")).hexdigest()


def pack(root, binaries, edition, version, epoch, out):
    check_version(version)
    root, binaries, edition, out = Path(root), Path(binaries), Path(edition), Path(out)
    if epoch < 0:
        raise AssetError("the epoch is the commit time, in seconds")
    if out.exists() and any(out.iterdir()):
        raise AssetError(f"{out} is not empty: the assets are written to a new directory")
    shared = [(inside, read_file(root / source, source)) for source, inside in NOTICES]
    shared += [(inside, read_file(edition / source, f"edition {source}")) for source, inside in EDITION]
    out.mkdir(parents=True, exist_ok=True)
    writes = []
    for goos, goarch in TARGETS:
        name = binary_name(goos)
        data = read_file(binaries / f"{goos}-{goarch}" / name, f"the {goos}/{goarch} executable")
        top = f"{PRODUCT}-{version}-{goos}-{goarch}"
        readme = README.format(version=version, goos=goos, goarch=goarch, binary=name)
        if goos == "windows":
            readme = readme.replace("\n", "\r\n")
        files = [(name, data, True), ("README.txt", readme.encode("utf-8"), False)]
        files += [(inside, content, False) for inside, content in shared]
        entries = sorted((f"{top}/{inside}", content, executable) for inside, content, executable in files)
        if {e[0] for e in entries} != set(members(version, goos, goarch)):
            raise AssetError("the archive's members differ from the declared ones")
        writer = write_zip if goos == "windows" else write_tar
        writes.append((writer, out / archive_name(version, goos, goarch), entries))
    # Each archive is its own file from its own entries, so they compress at
    # once (zlib releases the GIL) into the same bytes as one after another.
    with ThreadPoolExecutor(max_workers=min(len(writes), os.cpu_count() or 1)) as pool:
        for done in [pool.submit(writer, path, entries, epoch) for writer, path, entries in writes]:
            done.result()
    (out / openapi_name(version)).write_bytes(read_file(root / "api/openapi.yaml", "api/openapi.yaml"))
    return write_sums(out, built_names(version))


def read_sums(assets):
    try:
        text = (Path(assets) / SUMS).read_text(encoding="ascii")
    except (OSError, ValueError):
        raise AssetError(f"{SUMS} is missing or not ASCII") from None
    listed = {}
    for line in text.splitlines():
        match = re.fullmatch(r"([0-9a-f]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)", line)
        if not match or match.group(2) in listed:
            raise AssetError(f"{SUMS} has a malformed or repeated line")
        listed[match.group(2)] = match.group(1)
    return listed, hashlib.sha256(text.encode("ascii")).hexdigest()


def archive_members(path):
    """{name: (executable, size)} of an archive; refuses anything but plain files."""
    out = {}
    try:
        if path.name.endswith(".zip"):
            with zipfile.ZipFile(path) as archive:
                for info in archive.infolist():
                    mode = info.external_attr >> 16
                    if info.is_dir() or not stat.S_ISREG(mode) or info.filename in out:
                        raise AssetError(f"{path.name}: {info.filename} is not a plain file")
                    out[info.filename] = (bool(mode & 0o111), info.file_size)
        else:
            with tarfile.open(path, "r:gz") as tar:
                for info in tar:
                    if not info.isreg() or info.name in out:
                        raise AssetError(f"{path.name}: {info.name} is not a plain file")
                    out[info.name] = (bool(info.mode & 0o111), info.size)
    except (OSError, tarfile.TarError, zipfile.BadZipFile, EOFError):
        raise AssetError(f"{path.name} is not a readable archive") from None
    return out


def target_of(name, version):
    for goos, goarch in TARGETS:
        if name == archive_name(version, goos, goarch):
            return goos, goarch
    raise AssetError(f"{name} is not an archive of {version}")


def read_binary(path, version):
    """The executable's bytes, from an archive verified to hold only its members."""
    path = Path(path)
    goos, goarch = target_of(path.name, version)
    found = archive_members(path)
    wanted = members(version, goos, goarch)
    if set(found) != set(wanted) or any(found[n][0] != wanted[n] for n in wanted):
        raise AssetError(f"{path.name} does not hold exactly its members")
    member = next(n for n, executable in wanted.items() if executable)
    if not 0 < found[member][1] <= MAX_BINARY:
        raise AssetError(f"{path.name}: the executable's size is out of bounds")
    if path.name.endswith(".zip"):
        with zipfile.ZipFile(path) as archive:
            return archive.read(member)
    with tarfile.open(path, "r:gz") as tar:
        return tar.extractfile(member).read()


def verify(assets, version, sums_sha256=None, final=False):
    check_version(version)
    assets = Path(assets)
    listed, digest = read_sums(assets)
    if sums_sha256 is not None and (not SHA256.fullmatch(sums_sha256) or digest != sums_sha256):
        raise AssetError(f"{SUMS} differs from the digest the build job recorded")
    expected = set(built_names(version))
    has_sbom = sbom_name(version) in listed
    if final and not has_sbom:
        raise AssetError(f"{SUMS} does not list the SBOM")
    if has_sbom:
        expected.add(sbom_name(version))
    if set(listed) != expected:
        raise AssetError(f"{SUMS} does not list exactly the files of {version}")
    signatures = {name + SIGNATURE for name in signed_names(version)}
    present = {p.name for p in assets.iterdir()}
    if any(not (assets / name).is_file() or (assets / name).is_symlink() for name in present):
        raise AssetError("the assets directory holds something that is not a plain file")
    extra = present - expected - {SUMS} - signatures
    if extra or expected - present:
        raise AssetError("the assets directory does not hold exactly the listed files: "
                         + ", ".join(sorted(extra | (expected - present))))
    for name in sorted(expected):
        if sha256_file(assets / name) != listed[name]:
            raise AssetError(f"{name} differs from its line in {SUMS}")
    for goos, goarch in TARGETS:
        read_binary(assets / archive_name(version, goos, goarch), version)
    return listed, digest


def check_sbom(path, sha256=None):
    try:
        data = Path(path).read_bytes()
    except OSError:
        data = None
    if sha256 is not None and (data is None or hashlib.sha256(data).hexdigest() != sha256):
        raise AssetError(f"{path} differs from the digest the scan job stated")
    try:
        sbom = json.loads(data)
        ok = sbom["bomFormat"] == "CycloneDX" and isinstance(sbom["components"], list) and sbom["components"]
    except (ValueError, KeyError, TypeError):
        ok = False
    if not ok:
        raise AssetError(f"{path} is not a CycloneDX SBOM with components")
    return data


def finalize(assets, version, sums_sha256, sbom, sbom_sha256=None):
    check_version(version)
    assets = Path(assets)
    name = sbom_name(version)
    # The digest first: no archive of a directory that is not the build's is
    # opened. Already final, the digest handed in is the build's (the
    # checksums without the SBOM's line) or the final one.
    listed, digest = read_sums(assets)
    accepted = {digest}
    if name in listed:
        without = "".join(f"{listed[n]}  {n}\n" for n in sorted(listed) if n != name)
        accepted.add(hashlib.sha256(without.encode("ascii")).hexdigest())
    if sums_sha256 not in accepted:
        raise AssetError(f"{SUMS} differs from the digest the build job recorded")
    data = check_sbom(sbom, sbom_sha256)
    verify(assets, version, digest)
    if name in listed:
        if hashlib.sha256(data).hexdigest() != listed[name]:
            raise AssetError("the assets already carry another SBOM")
        return digest, False
    (assets / name).write_bytes(data)
    return write_sums(assets, sorted([*listed, name])), True


def record(assets, version):
    assets = Path(assets)
    verify(assets, version, final=True)
    signatures = sorted(p.name for p in assets.iterdir() if p.name.endswith(SIGNATURE))
    if signatures and signatures != sorted(n + SIGNATURE for n in signed_names(version)):
        raise AssetError("the signatures are incomplete: every archive and the checksums, or none")
    names = sorted([*built_names(version), sbom_name(version), SUMS, *signatures])
    return [{"name": n, "sha256": sha256_file(assets / n), "size": (assets / n).stat().st_size} for n in names]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("pack")
    p.add_argument("--root", type=Path, default=ROOT)
    p.add_argument("--binaries", type=Path, required=True)
    p.add_argument("--edition", type=Path, required=True)
    p.add_argument("--epoch", type=int, required=True)
    p.add_argument("--out", type=Path, required=True)
    for name in ("verify", "finalize", "record"):
        p = sub.add_parser(name)
        p.add_argument("--assets", type=Path, required=True)
    sub.choices["verify"].add_argument("--sums-sha256")
    sub.choices["verify"].add_argument("--final", action="store_true")
    sub.choices["finalize"].add_argument("--sums-sha256", required=True)
    sub.choices["finalize"].add_argument("--sbom", type=Path, required=True)
    sub.choices["finalize"].add_argument("--sbom-sha256", required=True)
    p = sub.add_parser("binary")
    p.add_argument("--archive", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True)
    sub.add_parser("signed")
    sub.add_parser("openapi")
    for p in sub.choices.values():
        p.add_argument("--version", required=True)
    args = parser.parse_args(argv)
    try:
        if args.command == "pack":
            print(pack(args.root, args.binaries, args.edition, args.version, args.epoch, args.out))
        elif args.command == "verify":
            listed, digest = verify(args.assets, args.version, args.sums_sha256, args.final)
            print(f"{len(listed)} files match {SUMS} ({digest})", file=sys.stderr)
        elif args.command == "finalize":
            digest, changed = finalize(args.assets, args.version, args.sums_sha256, args.sbom, args.sbom_sha256)
            print(f"SBOM: {int(changed)} added, 0 changed, 0 removed", file=sys.stderr)
            print(digest)
        elif args.command == "record":
            json.dump(record(args.assets, args.version), sys.stdout, indent=2)
            print()
        elif args.command == "signed":
            print("\n".join(signed_names(check_version(args.version))))
        elif args.command == "openapi":
            print(openapi_name(check_version(args.version)))
        else:
            check_version(args.version)
            data = read_binary(args.archive, args.version)
            descriptor = os.open(args.out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o755)
            with os.fdopen(descriptor, "wb") as handle:
                handle.write(data)
    except AssetError as error:
        print(f"release-assets: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
