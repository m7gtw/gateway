---
title: "Install from a release binary"
description: "Every release after 0.0.1 attaches the gateway to its GitHub release page as one executable, with the console embedded, for Linux, macOS and Windows on amd64..."
---

Every release after 0.0.1 attaches the gateway to its [GitHub release page](https://github.com/m7gtw/gateway/releases) as one executable, with the console embedded, for Linux, macOS and Windows on amd64 and arm64. You download one archive, verify it, set seven variables and start it. It needs a PostgreSQL 16 or later that you provide; it needs no Docker, Node or Go.

- The whole path takes about five minutes on a machine that already has a PostgreSQL.
- The executable is the same build as the container image: same version, same features, same licence.
- To try the gateway with everything bundled, use the [Quickstart](/docs/start/quickstart/) instead; for Kubernetes, see [deployment modes](/docs/operate/deployment-modes/).

## What a release attaches

| File | What it is |
| --- | --- |
| `m7gtw-<version>-linux-amd64.tar.gz`, `-linux-arm64.tar.gz` | Linux, statically linked: any distribution, glibc or musl |
| `m7gtw-<version>-darwin-amd64.tar.gz`, `-darwin-arm64.tar.gz` | macOS on Intel and on Apple Silicon |
| `m7gtw-<version>-windows-amd64.zip`, `-windows-arm64.zip` | Windows |
| `m7gtw-<version>-openapi.yaml` | The HTTP contract of this version ([API reference](/docs/api/)) |
| `m7gtw-<version>-sbom.cdx.json` | The CycloneDX SBOM of the source the release was built from: its Go modules and npm packages, including the ones only the build, the tests and the documentation site use |
| `SHA256SUMS` | The SHA-256 of each file above |
| `<file>.sigstore.json` | The signature of each archive and of `SHA256SUMS` |

Each archive unpacks into one directory, `m7gtw-<version>-<os>-<arch>/`:

- `gateway` (`gateway.exe` on Windows), the executable;
- `config/gateway.yaml`, the default configuration as a reference, and `config/edition-defaults.json`;
- `LICENSE` (Apache License 2.0) and `ee/LICENSE` (the Enterprise modules compiled into the same executable, see [editions](/docs/operate/editions/));
- `third_party/`, the notices of the embedded third-party catalog, and `README.txt`.

## What you need

- **A PostgreSQL 16 or later** the machine can reach, with an empty database and a user that owns it. The gateway creates its tables on the first start ([managed PostgreSQL](/docs/operate/managed-postgres/)).
- **Port 8080 free**, or another one set in a configuration file ([change the port or the configuration](#change-the-port-or-the-configuration)).
- **To verify the signature:** [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3 or later. The checksum alone needs nothing you do not have.
- **An API key of a model provider** for real calls. The gateway starts without one; you add providers later in the console.

## 1. Download

Pick the archive of your system, and download it with `SHA256SUMS` and its signature into an empty directory. The examples use `0.1.10`. Set the version you want to install.

On Linux and macOS (`uname -m` prints `x86_64` for amd64, `arm64` or `aarch64` for arm64):

```sh
VERSION=0.1.10            # the release you install, without the v
TARGET=linux-amd64       # linux-arm64, darwin-amd64 or darwin-arm64
BASE="https://github.com/m7gtw/gateway/releases/download/v$VERSION"
curl -fsSLO "$BASE/m7gtw-$VERSION-$TARGET.tar.gz"
curl -fsSLO "$BASE/SHA256SUMS"
curl -fsSLO "$BASE/SHA256SUMS.sigstore.json"
```

On Windows, in PowerShell (`$env:PROCESSOR_ARCHITECTURE` prints `AMD64` or `ARM64`):

```powershell
$Version = "0.1.10"           # the release you install, without the v
$Target = "windows-amd64"    # or windows-arm64
$Releases = "https://github.com/m7gtw/gateway/releases/download"
foreach ($File in "m7gtw-$Version-$Target.zip", "SHA256SUMS", "SHA256SUMS.sigstore.json") {
  Invoke-WebRequest "$Releases/v$Version/$File" -OutFile $File
}
```

**You should see:** three files in the directory. With the GitHub CLI, `gh release download v$VERSION --repo m7gtw/gateway --pattern "*$TARGET*" --pattern "SHA256SUMS*"` fetches the same three and a fourth, the archive's own signature file.

**If it fails:** `404` means the version has no such file. Releases up to 0.0.1 have no binaries; list a release's files with `gh release view v$VERSION --repo m7gtw/gateway`.

## 2. Verify the download

Do both checks before you run anything. The checksum proves the archive is the file the release lists; the signature proves that list was written by the project's release workflow, and not by someone who replaced both files.

**The checksum.** On Linux:

```sh
sha256sum --check --ignore-missing SHA256SUMS
```

On macOS:

```sh
shasum -a 256 --check --ignore-missing SHA256SUMS
```

On Windows:

```powershell
$Archive = "m7gtw-$Version-$Target.zip"
$Listed = (Select-String -Path SHA256SUMS -Pattern "  $([regex]::Escape($Archive))$").Line.Split(" ")[0]
if ((Get-FileHash $Archive -Algorithm SHA256).Hash.ToLower() -eq $Listed) { "${Archive}: OK" } else { throw "${Archive}: checksum mismatch" }
```

**You should see:** `m7gtw-<version>-<target>.tar.gz: OK` (or the `.zip`), and exit status 0. Anything else: delete the files and download them again. On Alpine, BusyBox's `sha256sum` has no `--ignore-missing`: run `grep "m7gtw-$VERSION-$TARGET" SHA256SUMS | sha256sum -c` instead.

**The signature.** For v0.1.10 and later, use this command on any system with cosign 3.0.1 or later, or cosign 2.6.0 or later.

`RELEASED.md` gives the exact verification command for releases v0.1.9 and earlier, which `release.yml` signed at their release tag.

```sh
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  SHA256SUMS
```

**You should see:** `Verified OK`.

- **What it proves:** these checksums were signed by `deliver.yml` on `main` in `m7gtw/gateway`, and the signature is in Sigstore's public log.
- **Pin the exact identity.** A pattern such as `--certificate-identity-regexp '.*m7gtw.*'` also accepts a fork's signature.
- **Each archive has its own signature** too, `<archive>.sigstore.json`, verified with the same command when you mirror one file without `SHA256SUMS`.

**The build provenance**, optional, with the GitHub CLI: it shows the commit and the workflow run that built the file.

```sh
gh attestation verify m7gtw-0.1.10-linux-amd64.tar.gz --repo m7gtw/gateway \
  --signer-workflow m7gtw/gateway/.github/workflows/deliver.yml --source-ref refs/heads/main
```

**If it fails:** `no matching signatures` or a certificate identity error means verification failed. Check the release version and signer identity before running the archive. How the release is built, scanned and signed is in [secure development](/docs/security/secure-development/#release-publishing-controls).

## 3. Unpack and check the build

On Linux and macOS:

```sh
tar -xzf "m7gtw-$VERSION-$TARGET.tar.gz"
cd "m7gtw-$VERSION-$TARGET"
./gateway version
```

On Windows:

```powershell
Expand-Archive "m7gtw-$Version-$Target.zip" -DestinationPath .
Set-Location "m7gtw-$Version-$Target"
.\gateway.exe version
```

**You should see:** one JSON line with the version you downloaded, the source commit, `"modified":false` and your platform:

```json
{"product":"m7gtw","version":"0.1.10","revision":"<the commit>","modified":false,"go":"go1.x","platform":"linux/amd64"}
```

**If it fails:**

- **macOS says the developer cannot be verified.** A browser download is quarantined, and the executable is not notarized by Apple. After the checks of step 2, remove the mark with `xattr -d com.apple.quarantine gateway`. A `curl` download is not quarantined.
- **`exec format error` or "not a valid application".** The archive is for another architecture; download the other one.
- **Windows SmartScreen warns.** The executable has no Authenticode signature; its integrity is what step 2 verified. Choose **More info**, then **Run anyway**.

To run it from anywhere, move the directory where you keep software and put it on your `PATH`; the rest of this page runs from inside it.

## 4. Provide PostgreSQL

The gateway needs one database and its URL. With a PostgreSQL you already run, create them once:

```sql
CREATE USER gateway WITH PASSWORD '<a password>';
CREATE DATABASE gateway OWNER gateway;
```

The URL is then `postgres://gateway:<password>@<host>:5432/gateway`. Add `?sslmode=disable` only for a server on the same machine without TLS; a managed service gives its own parameters ([managed PostgreSQL](/docs/operate/managed-postgres/)).

To try it on a machine with Docker, this starts a disposable one on loopback, the same pinned image the Quickstart uses. Replace `<a password>` with a password of your own, without spaces, before you run it; step 5 uses the same one in the URL:

```sh
docker run -d --name gateway-postgres -p 127.0.0.1:5432:5432 \
  -e POSTGRES_DB=gateway -e POSTGRES_USER=gateway -e POSTGRES_PASSWORD='<a password>' \
  -v gateway_db:/var/lib/postgresql/data \
  postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab
```

## 5. Create the first administrator and the secrets

The gateway reads its secrets from the environment and stores none of them in a file of its own. The default configuration needs seven variables:

| Variable | What it is |
| --- | --- |
| `GATEWAY_DATABASE_URL` | The PostgreSQL URL of step 4 |
| `GATEWAY_UI_ADMIN_SHA256` | SHA-256 of the administrator token: the first administrator's console sign-in |
| `GATEWAY_UI_VIEWER_SHA256` | SHA-256 of a read-only console token |
| `GATEWAY_CLIENT_KEY_SHA256` | SHA-256 of the first client key, `local-app`, for API calls |
| `GATEWAY_UI_SESSION_KEY` | 32 random bytes in hex: signs console sessions |
| `GATEWAY_PROVIDER_ENCRYPTION_KEY` | 32 random bytes in hex: encrypts provider credentials stored in the database |
| `OPENAI_API_KEY` | The key of the example provider; a placeholder starts the gateway without it |

`gateway keygen` prints a new random token and its SHA-256; the gateway keeps only the hash. This writes the three tokens and an environment file, each readable by you only. On Linux and macOS:

```sh
umask 077
new_token() { ./gateway keygen > "$1.keygen"; sed -n 's/^token: //p' "$1.keygen" > "$1.token"; sed -n 's/^sha256: //p' "$1.keygen"; rm "$1.keygen"; }
new_key() { ./gateway keygen | sed -n 's/^token: gw_//p'; }
cat > gateway.env <<EOF
GATEWAY_DATABASE_URL='postgres://gateway:<a password>@127.0.0.1:5432/gateway?sslmode=disable'
GATEWAY_UI_ADMIN_SHA256=$(new_token admin)
GATEWAY_UI_VIEWER_SHA256=$(new_token viewer)
GATEWAY_CLIENT_KEY_SHA256=$(new_token client)
GATEWAY_UI_SESSION_KEY=$(new_key)
GATEWAY_PROVIDER_ENCRYPTION_KEY=$(new_key)
OPENAI_API_KEY=sk-local-placeholder
EOF
```

On Windows:

```powershell
function New-Token($Name) { $Out = .\gateway.exe keygen; ($Out[0] -replace '^token: ', '') | Set-Content "$Name.token"; $Out[1] -replace '^sha256: ', '' }
function New-Key { (.\gateway.exe keygen)[0] -replace '^token: gw_', '' }
@"
GATEWAY_DATABASE_URL=postgres://gateway:<a password>@127.0.0.1:5432/gateway?sslmode=disable
GATEWAY_UI_ADMIN_SHA256=$(New-Token admin)
GATEWAY_UI_VIEWER_SHA256=$(New-Token viewer)
GATEWAY_CLIENT_KEY_SHA256=$(New-Token client)
GATEWAY_UI_SESSION_KEY=$(New-Key)
GATEWAY_PROVIDER_ENCRYPTION_KEY=$(New-Key)
OPENAI_API_KEY=sk-local-placeholder
"@ | Set-Content gateway.env
```

**You should see:** `gateway.env` and three files, `admin.token`, `viewer.token` and `client.token`. Put the real database URL in `gateway.env`, and your provider key in `OPENAI_API_KEY` if you have one.

- **Keep `gateway.env` and the token files private.** On Windows, restrict the directory to your account.
- **Keep the two keys for the life of the installation.** Losing `GATEWAY_PROVIDER_ENCRYPTION_KEY` makes stored provider credentials unreadable ([keyring rotation](/docs/security/keyring-rotation/)).
- **In production** take the variables from your secret manager instead of a file ([secret managers](/docs/operate/secret-managers/)).

## 6. Start the gateway and sign in

Load the file and check the configuration, then start. On Linux and macOS:

```sh
set -a; . ./gateway.env; set +a
./gateway validate
./gateway
```

On Windows:

```powershell
Get-Content gateway.env | ForEach-Object { $Name, $Value = $_ -split '=', 2; Set-Item "env:$Name" $Value }
.\gateway.exe validate
.\gateway.exe
```

**You should see:** `configuration valid`, then JSON log lines: `database_ready`, one `migration_applied` per schema step on the first start, and `gateway starting` with the `listen` address. The first start took 4 seconds on the validation machine. From another terminal:

```sh
curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080/health/ready
```

prints `200`. Sign in with the administrator token in `admin.token`, without printing it: copy it to the clipboard, then open the console and paste it. On Linux and macOS:

```sh
sh -c 'IFS= read -r v; [ -n "$v" ] || { echo "no token read" >&2; exit 1; }; [ -z "$SSH_CONNECTION$SSH_TTY" ] || { echo "over SSH the clipboard would be the remote one: read the token instead" >&2; exit 1; }; for t in pbcopy wl-copy xclip xsel clip.exe; do case $t in wl-copy) [ -n "$WAYLAND_DISPLAY" ] || { t=; continue; };; xclip|xsel) [ -n "$DISPLAY" ] || { t=; continue; };; esac; command -v $t >/dev/null 2>&1 && break; t=; done; case $t in xclip) set -- -selection clipboard;; xsel) set -- --clipboard --input;; "") echo "no clipboard tool: pbcopy, wl-copy, xclip, xsel or clip.exe" >&2; exit 1;; *) set --;; esac; printf %s "$v" | $t "$@"' < admin.token
open http://localhost:8080/ui/ 2>/dev/null || xdg-open http://localhost:8080/ui/
```

On Windows:

```powershell
Get-Content admin.token | Set-Clipboard
Start-Process http://localhost:8080/ui/
```

The first line hands the file to the first clipboard tool found on its input, so the token never shows on the screen or in the process list. Over SSH (the clipboard would be the remote machine's), without a clipboard tool (`wl-copy` needs a Wayland session, `xclip` and `xsel` an X display), or with an empty file, it copies nothing and says why: the token is the content of `admin.token`.

That token is the first administrator. From there you add providers, models, users and keys ([console](/docs/features/console/)), and the next steps of the [Quickstart](/docs/start/quickstart/#7-create-a-key-for-an-app) apply unchanged. Until you create a named administrator and turn the shared token off, the console shows a warning ([turn off the shared token sign-in](/docs/features/console/#turn-off-the-shared-token-sign-in)).

The client key works at once. On Linux and macOS:

```sh
curl -s -o /dev/null -w "%{http_code}\n" -H "Authorization: Bearer $(cat client.token)" http://localhost:8080/v1/models
```

On Windows:

```powershell
(Invoke-WebRequest http://localhost:8080/v1/models -Headers @{ Authorization = "Bearer $(Get-Content client.token)" }).StatusCode
```

Both print `200`. Without the header the answer is `401` (PowerShell reports it as an error).

**If it fails:** the gateway names what is missing and exits before it listens.

| Message | Meaning | What to do |
| --- | --- | --- |
| `invalid configuration: ui admin token SHA-256 secret missing or invalid` | `GATEWAY_UI_ADMIN_SHA256` is not set in this shell | Load `gateway.env` again (first command of this step) |
| `invalid configuration: admin_viewer requires a distinct SHA-256 viewer token` | `GATEWAY_UI_VIEWER_SHA256` is missing or equal to the administrator's | Generate another token |
| `invalid configuration: ui session key must have at least 32 bytes` | `GATEWAY_UI_SESSION_KEY` is missing or short | Generate it as in step 5 |
| `invalid configuration: PostgreSQL is required: set GATEWAY_DATABASE_URL ...` | No database URL | Set it in `gateway.env` |
| `invalid configuration: provider_management requires a 32-byte hex encryption key` | `GATEWAY_PROVIDER_ENCRYPTION_KEY` is missing or not 64 hex characters | Generate it as in step 5 |
| `invalid configuration: key "local-app" requires a SHA-256 digest` | `GATEWAY_CLIENT_KEY_SHA256` is missing | Generate it as in step 5 |
| `invalid configuration: provider "openai": missing environment secret reference or value` | `OPENAI_API_KEY` is not set | Set your key, or the placeholder |
| `startup_failed` with stage `database unavailable` | The URL is set but the database does not answer | Check host, port, password and `sslmode` |

To stop it, press Ctrl+C or send SIGTERM: it drains the requests in flight and exits ([shutdown](/docs/operate/shutdown/)).

## Change the port or the configuration

With `GATEWAY_CONFIG` unset, the executable uses the configuration it embeds, the same text as `config/gateway.yaml` in the archive. To change anything, the port included, copy that file, edit the copy and point the variable at it with an absolute path:

```sh
cp config/gateway.yaml /etc/m7gtw/gateway.yaml     # then edit: listen: ":9090"
export GATEWAY_CONFIG=/etc/m7gtw/gateway.yaml
./gateway validate
```

A path that does not exist is an error; the gateway never falls back to the embedded defaults. Every field is in [runtime configuration](/docs/operate/runtime-configuration/), and every command of the executable in the [CLI](/docs/reference/cli/).

## Keep it running and upgrade it

- **As a service.** Run the executable under your process manager (systemd, launchd, a Windows service wrapper) with the variables of `gateway.env` and a restart policy. It logs JSON to stdout, drains on SIGTERM, and answers `/health/live` and `/health/ready` ([operations](/docs/operate/operations/)).
- **Upgrade.** Download and verify the new version as above, stop the gateway, start the new executable with the same variables. Pending schema migrations apply on that start ([upgrading](/docs/operate/upgrade-n1-n/)); read the release notes first.
- **Roll back.** Start the previous executable again, after the rollback notes of the version you leave.
- **More than one replica.** Start the same executable with the same variables on each machine, behind your load balancer; they share the PostgreSQL ([deployment modes](/docs/operate/deployment-modes/#delivery-contract-and-operator-responsibilities)).
