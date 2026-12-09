// The setup commands of the "Connect a coding client" dialog: one command
// per client and system that writes the client's own configuration where
// the client reads it, with the member's gateway address and key filled in.
// Each command is idempotent: a second run changes nothing, and settings
// the person already has are kept. The plan sign-in stays in the official
// client; the commands never touch it.

export type CodingClient = "claude_code" | "codex" | "antigravity";
export type ClientSystem = "posix" | "windows";

export const codingClients: {
  id: CodingClient;
  label: string;
  plan: string;
  signIn: string;
  start: string;
}[] = [
  {
    id: "claude_code",
    label: "Claude Code",
    plan: "Claude",
    signIn: "/login",
    start: "claude",
  },
  {
    id: "codex",
    label: "Codex",
    plan: "ChatGPT",
    signIn: "codex login",
    start: "codex --profile m7gtw",
  },
  {
    id: "antigravity",
    label: "Antigravity",
    plan: "Google Antigravity",
    signIn: "agy",
    start: "gateway antigravity",
  },
];

export const clientSystems: { id: ClientSystem; label: string }[] = [
  { id: "posix", label: "macOS / Linux" },
  { id: "windows", label: "Windows PowerShell" },
];

// The scopes a key for the client needs: its inference route, and the
// model list Claude Code and Codex read. Antigravity reads its models from
// Google through the same route.
export const clientScopes: Record<CodingClient, string[]> = {
  claude_code: ["route:messages", "route:models"],
  codex: ["route:responses", "route:models"],
  antigravity: ["route:code_assist"],
};

export type ConnectValues = {
  // The gateway's origin, as the console was reached: https://host[:port].
  origin: string;
  // The member's gateway key, the full secret.
  key: string;
  // Codex only: the alias the profile selects; omitted when unknown, and
  // Codex then uses its own default model.
  model?: string;
  // Antigravity only: the gateway's release, whose executable the command
  // installs; omitted when the gateway names none, and the command then
  // says where to get it.
  version?: string;
};

// Values go into single-quoted shell and PowerShell strings and into JSON
// and TOML strings unescaped, so only plain shapes are accepted: an origin
// without path, a key and an alias of safe characters. Anything else
// yields no command rather than a command that could break.
// Host labels may hold an underscore, as internal DNS names do.
// The origin is checked with the URL parser, not a pattern: the parsed origin
// must equal the value, so no path, query, user or fragment slips through,
// and the host may hold only the characters a shell or TOML value carries
// safely (letters, digits, dot, hyphen, underscore, colon, IPv6 brackets).
function originShapeValid(origin: string): boolean {
  let url: URL;
  try {
    url = new URL(origin);
  } catch {
    return false;
  }
  return (
    (url.protocol === "http:" || url.protocol === "https:") &&
    url.origin === origin &&
    origin.length <= 300 &&
    /^[A-Za-z0-9._:[\]-]+$/.test(url.host)
  );
}
const keyShape = /^[A-Za-z0-9_-]{8,256}$/;
const modelShape = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/;
const versionShape =
  /^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}(-[0-9A-Za-z.]{1,32})?$/;

export function connectValuesValid(values: ConnectValues): boolean {
  return (
    originShapeValid(values.origin) &&
    keyShape.test(values.key) &&
    (values.model === undefined || modelShape.test(values.model)) &&
    (values.version === undefined || versionShape.test(values.version))
  );
}

// The alias the Codex profile names: the first plan alias a command can
// hold, never a wildcard alias (it names no callable model); none, and
// Codex uses its own default model.
export function codexModel(aliases: string[]): string | undefined {
  return aliases.find((a) => !a.endsWith("/*") && modelShape.test(a));
}

// Plain HTTP to another machine: the key and, for a plan, the client's own
// sign-in would cross the network unencrypted. A local address is fine.
export function plainHTTPElsewhere(origin: string): boolean {
  let host = "";
  try {
    const u = new URL(origin);
    if (u.protocol !== "http:") return false;
    host = u.hostname;
  } catch {
    return false;
  }
  return !(
    host === "localhost" ||
    host.endsWith(".localhost") ||
    host === "[::1]" ||
    host === "::1" ||
    /^127\./.test(host)
  );
}

export function setupCommand(
  client: CodingClient,
  system: ClientSystem,
  values: ConnectValues,
): string | null {
  if (!connectValuesValid(values)) return null;
  if (client === "claude_code")
    return system === "posix"
      ? claudePosix(values.origin, values.key)
      : claudeWindows(values.origin, values.key);
  if (client === "antigravity")
    return system === "posix"
      ? antigravityPosix(values.origin, values.key, values.version)
      : antigravityWindows(values.origin, values.key, values.version);
  const url = values.origin + "/v1";
  return system === "posix"
    ? codexPosix(url, values.key, values.model)
    : codexWindows(url, values.key, values.model);
}

// Claude Code reads its environment from the env block of
// ~/.claude/settings.json, in a terminal, an IDE's chat view and a remote
// runtime alike. A new file is written by the shell itself; an existing one
// is merged by the first JSON tool the machine has (node, python3, then
// perl's core JSON::PP, which macOS always ships), touching only the two
// entries and keeping every other header of ANTHROPIC_CUSTOM_HEADERS.
function claudePosix(origin: string, key: string): string {
  return `sh <<'M7GTW'
# m7gtw: connect Claude Code to this gateway. Safe to run again.
umask 077
M7GTW_URL='${origin}'
M7GTW_KEY='${key}'
export M7GTW_URL M7GTW_KEY
file="$HOME/.claude/settings.json"
mkdir -p "$HOME/.claude" || exit 1
fresh() { printf '{\\n  "env": {\\n    "ANTHROPIC_BASE_URL": "%s",\\n    "ANTHROPIC_CUSTOM_HEADERS": "X-Gateway-Key: %s"\\n  }\\n}\\n' "$M7GTW_URL" "$M7GTW_KEY"; }
if [ ! -s "$file" ]; then
  fresh > "$file" || exit 1
  echo "Created $file"
elif [ "$(cat "$file")" = "$(fresh)" ]; then
  echo "$file already points at the gateway; nothing changed."
elif command -v node >/dev/null 2>&1; then
  node -e '
const fs = require("fs"), f = process.argv[1], u = process.env.M7GTW_URL, k = process.env.M7GTW_KEY;
let s;
try { s = JSON.parse(fs.readFileSync(f, "utf8")); } catch (e) { console.error("m7gtw: " + f + " is not valid JSON; nothing was changed."); process.exit(1); }
const obj = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
if (!obj(s) || (s.env !== undefined && !obj(s.env))) { console.error("m7gtw: " + f + " has no env object to add to; nothing was changed."); process.exit(1); }
const env = s.env || (s.env = {});
const h = String(env.ANTHROPIC_CUSTOM_HEADERS ?? "").split("\\n").filter((l) => l.trim() && !/^\\s*x-gateway-key\\s*:/i.test(l));
h.push("X-Gateway-Key: " + k);
if (env.ANTHROPIC_BASE_URL === u && env.ANTHROPIC_CUSTOM_HEADERS === h.join("\\n")) { console.log(f + " already points at the gateway; nothing changed."); process.exit(0); }
if (!fs.existsSync(f + ".m7gtw-backup")) fs.copyFileSync(f, f + ".m7gtw-backup");
env.ANTHROPIC_BASE_URL = u;
env.ANTHROPIC_CUSTOM_HEADERS = h.join("\\n");
fs.writeFileSync(f, JSON.stringify(s, null, 2) + "\\n");
fs.chmodSync(f, 0o600);
console.log("Updated " + f + " (the file as it was first is " + f + ".m7gtw-backup)");
' "$file" </dev/null || exit 1
elif command -v python3 >/dev/null 2>&1 && { [ "$(uname)" != Darwin ] || [ "$(command -v python3)" != /usr/bin/python3 ] || xcode-select -p >/dev/null 2>&1; }; then
  python3 -c '
import json, os, re, shutil, sys
f, u, k = sys.argv[1], os.environ["M7GTW_URL"], os.environ["M7GTW_KEY"]
try:
    with open(f, encoding="utf-8") as src:
        s = json.load(src)
except Exception:
    sys.exit("m7gtw: " + f + " is not valid JSON; nothing was changed.")
if not isinstance(s, dict) or not isinstance(s.setdefault("env", {}), dict):
    sys.exit("m7gtw: " + f + " has no env object to add to; nothing was changed.")
env = s["env"]
hs = [l for l in str(env.get("ANTHROPIC_CUSTOM_HEADERS") or "").split("\\n") if l.strip() and not re.match(r"\\s*x-gateway-key\\s*:", l, re.I)]
hs.append("X-Gateway-Key: " + k)
joined = "\\n".join(hs)
if env.get("ANTHROPIC_BASE_URL") == u and env.get("ANTHROPIC_CUSTOM_HEADERS") == joined:
    print(f + " already points at the gateway; nothing changed.")
    sys.exit(0)
if not os.path.exists(f + ".m7gtw-backup"):
    shutil.copyfile(f, f + ".m7gtw-backup")
env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_CUSTOM_HEADERS"] = u, joined
with open(f, "w", encoding="utf-8") as out:
    out.write(json.dumps(s, indent=2, ensure_ascii=False) + "\\n")
os.chmod(f, 0o600)
print("Updated " + f + " (the file as it was first is " + f + ".m7gtw-backup)")
' "$file" </dev/null || exit 1
elif perl -MJSON::PP -e 1 >/dev/null 2>&1; then
  perl -MJSON::PP -e '
my ($f, $u, $k) = ($ARGV[0], $ENV{M7GTW_URL}, $ENV{M7GTW_KEY});
open(my $in, "<:raw", $f) or die "m7gtw: cannot read $f\\n";
my $t = do { local $/; <$in> }; close $in;
my $j = JSON::PP->new->utf8->canonical->indent->space_after->indent_length(2);
my $s = eval { $j->decode($t) };
die "m7gtw: $f is not valid JSON; nothing was changed.\\n" unless ref $s eq "HASH";
$s->{env} = {} unless exists $s->{env};
die "m7gtw: $f has no env object to add to; nothing was changed.\\n" unless ref $s->{env} eq "HASH";
my $env = $s->{env};
my @h = grep { /\\S/ && !/^\\s*x-gateway-key\\s*:/i } split /\\n/, ($env->{ANTHROPIC_CUSTOM_HEADERS} // "");
push @h, "X-Gateway-Key: $k";
my $joined = join("\\n", @h);
if (($env->{ANTHROPIC_BASE_URL} // "") eq $u && ($env->{ANTHROPIC_CUSTOM_HEADERS} // "") eq $joined) { print "$f already points at the gateway; nothing changed.\\n"; exit 0; }
unless (-e "$f.m7gtw-backup") { open(my $b, ">:raw", "$f.m7gtw-backup") or die "m7gtw: cannot write $f.m7gtw-backup\\n"; print $b $t; close $b; }
$env->{ANTHROPIC_BASE_URL} = $u; $env->{ANTHROPIC_CUSTOM_HEADERS} = $joined;
open(my $o, ">:raw", $f) or die "m7gtw: cannot write $f\\n"; print $o $j->encode($s); close $o; chmod 0600, $f;
print "Updated $f (the file as it was first is $f.m7gtw-backup)\\n";
' "$file" </dev/null || exit 1
else
  echo "m7gtw: no node, python3 or perl to edit $file safely; nothing was changed."
  echo "Add these two entries to the \\"env\\" object of $file:"
  echo "  \\"ANTHROPIC_BASE_URL\\": \\"$M7GTW_URL\\","
  echo "  \\"ANTHROPIC_CUSTOM_HEADERS\\": \\"X-Gateway-Key: $M7GTW_KEY\\""
  exit 1
fi
if grep -Eq '"(ANTHROPIC_API_KEY|ANTHROPIC_AUTH_TOKEN|apiKeyHelper)"' "$file"; then
  echo "Note: $file sets ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN or apiKeyHelper, which replaces your plan sign-in. Remove it to use your plan."
fi
if [ -n "\${ANTHROPIC_API_KEY:-}\${ANTHROPIC_AUTH_TOKEN:-}" ]; then
  echo "Note: ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN is set in your shell and replaces your plan sign-in. Remove it from your shell profile."
fi
M7GTW`;
}

// Codex reads a profile from its own file, $CODEX_HOME/m7gtw.config.toml
// (~/.codex by default), layered over config.toml when started with
// `codex --profile m7gtw` (checked with codex-cli 0.174.0, which refuses a
// legacy [profiles.m7gtw] table in config.toml). The command owns that one
// file and never edits config.toml, so the person's own provider stays the
// default. The key goes in its own 0600 file (~/.config/m7gtw/gateway-key),
// written by the shell's builtins so that no program gets it in its
// arguments; the login shell (zsh, honouring ZDOTDIR; bash; fish through
// conf.d; else ~/.profile) only reads it, into M7GTW_GATEWAY_KEY, a name no
// other tool uses.
// The text holds no single quote: the macOS/Linux command quotes it whole.
// It holds no empty line either: a PowerShell that reads the command line by
// line (standard input, a console without PSReadLine) drops an empty line
// inside the here-string, and the profile it wrote then differed from the one
// a paste writes, so the next run rewrote the file (seen on Windows Server
// 2022, Windows PowerShell 5.1 and PowerShell 7.7).
function codexProfile(url: string, model?: string): string {
  return `# m7gtw: Codex through this gateway, for codex --profile m7gtw.
# Written by the "Connect a coding client" command of the m7gtw console; running it again rewrites this file.
model_provider = "m7gtw"${model ? `\nmodel = "${model}"` : ""}
[model_providers.m7gtw]
name = "m7gtw"
base_url = "${url}"
wire_api = "responses"
requires_openai_auth = true
env_http_headers = { "X-Gateway-Key" = "M7GTW_GATEWAY_KEY" }`;
}

function codexPosix(url: string, key: string, model?: string): string {
  return `sh <<'M7GTW'
# m7gtw: connect Codex to this gateway. Safe to run again.
umask 077
M7GTW_KEY='${key}'
dir="\${CODEX_HOME:-$HOME/.codex}"
file="$dir/m7gtw.config.toml"
mkdir -p "$dir" || exit 1
# The profile is a quoted string, not a here-document: one that cannot
# get its temporary file would leave the profile empty.
want='${codexProfile(url, model)}'
[ -n "$want" ] || exit 1
if [ -f "$file" ] && [ "$(cat "$file")" = "$want" ]; then
  echo "$file is already set; nothing changed."
else
  if [ -f "$file" ] && [ ! -e "$file.m7gtw-backup" ]; then cp "$file" "$file.m7gtw-backup" || exit 1; fi
  printf '%s\\n' "$want" > "$file" || exit 1
  echo "Wrote $file"
fi
if grep -Eqs '^[[:space:]]*(\\[profiles\\.("m7gtw"|m7gtw)\\]|profile[[:space:]]*=[[:space:]]*"m7gtw")' "$dir/config.toml"; then
  echo "Note: $dir/config.toml has a [profiles.m7gtw] table or profile = \\"m7gtw\\", which Codex refuses beside $file. Remove it."
fi
# The key goes in a file of its own, for its owner only, written by the
# shell itself: no program receives it in its arguments. The shell profile
# only reads that file.
keys="$HOME/.config/m7gtw"
mkdir -p "$keys" || exit 1
if [ -f "$keys/gateway-key" ] && [ "$(cat "$keys/gateway-key")" = "$M7GTW_KEY" ]; then
  echo "$keys/gateway-key already holds this key; nothing changed."
else
  printf '%s\\n' "$M7GTW_KEY" > "$keys/gateway-key" || exit 1
  echo "Wrote the key to $keys/gateway-key"
fi
chmod 600 "$keys/gateway-key" || exit 1
# Codex's shared background server (remote control) makes the requests with
# the environment it started with, not this terminal's.
if [ -s "$dir/app-server-daemon/app-server.pid" ]; then
  echo "Note: Codex keeps a shared background server on this machine. One started before this setup has no key: restart it from a new terminal, or start Codex with --no-daemon."
fi
newline() { if [ -s "$1" ] && [ -n "$(tail -c 1 "$1")" ]; then echo >> "$1"; fi; }
case "\${SHELL:-}" in
  */fish)
    conf="$HOME/.config/fish/conf.d/m7gtw.fish"
    line='test -r ~/.config/m7gtw/gateway-key; and set -gx M7GTW_GATEWAY_KEY (cat ~/.config/m7gtw/gateway-key) # m7gtw'
    mkdir -p "$HOME/.config/fish/conf.d" || exit 1
    if [ -f "$conf" ] && [ "$(cat "$conf")" = "$line" ]; then
      echo "$conf already reads the key; nothing changed."
    else
      printf '%s\\n' "$line" > "$conf" || exit 1
      echo "Wrote $conf"
    fi
    exit 0 ;;
  */zsh) rc="\${ZDOTDIR:-$HOME}/.zshrc" ;;
  */bash) if [ "$(uname)" = Darwin ]; then rc="$HOME/.bash_profile"; else rc="$HOME/.bashrc"; fi ;;
  *) rc="$HOME/.profile" ;;
esac
line='[ -r "$HOME/.config/m7gtw/gateway-key" ] && export M7GTW_GATEWAY_KEY="$(cat "$HOME/.config/m7gtw/gateway-key")" # m7gtw'
if grep -qsxF "$line" "$rc"; then
  echo "$rc already reads the key; nothing changed."
else
  newline "$rc"
  printf '%s\\n' "$line" >> "$rc" || exit 1
  echo "Added the line that reads the key to $rc"
fi
M7GTW`;
}

// PowerShell 5.1 and 7: ConvertFrom-Json and ConvertTo-Json merge the
// settings; the file is written as UTF-8 without a byte order mark, which
// Claude Code's JSON reader would refuse.
function claudeWindows(origin: string, key: string): string {
  return `& {
  # m7gtw: connect Claude Code to this gateway. Safe to run again.
  $url = '${origin}'
  $key = '${key}'
  $dir = Join-Path $HOME '.claude'
  $file = Join-Path $dir 'settings.json'
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  if ((Test-Path $file) -and (Get-Item $file).Length -gt 0) {
    try { $settings = Get-Content -Raw -Encoding UTF8 $file | ConvertFrom-Json -ErrorAction Stop } catch { Write-Host "m7gtw: $file is not valid JSON; nothing was changed."; return }
    if ($settings -isnot [System.Management.Automation.PSCustomObject]) { Write-Host "m7gtw: $file has no env object to add to; nothing was changed."; return }
  } else { $settings = [pscustomobject]@{} }
  if ($null -eq $settings.PSObject.Properties['env']) { $settings | Add-Member -NotePropertyName env -NotePropertyValue ([pscustomobject]@{}) }
  $block = $settings.env
  if ($block -isnot [System.Management.Automation.PSCustomObject]) { Write-Host "m7gtw: $file has no env object to add to; nothing was changed."; return }
  $headers = @([string]$block.ANTHROPIC_CUSTOM_HEADERS -split "\`n" | Where-Object { $_.Trim() -and $_ -notmatch '^\\s*x-gateway-key\\s*:' })
  $headers += "X-Gateway-Key: $key"
  $joined = $headers -join "\`n"
  if ($env:ANTHROPIC_API_KEY -or $env:ANTHROPIC_AUTH_TOKEN -or $block.ANTHROPIC_API_KEY -or $block.ANTHROPIC_AUTH_TOKEN -or $settings.apiKeyHelper) { Write-Host 'Note: ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN or apiKeyHelper is set and replaces your plan sign-in. Remove it to use your plan.' }
  if ($block.ANTHROPIC_BASE_URL -ceq $url -and $block.ANTHROPIC_CUSTOM_HEADERS -ceq $joined) { Write-Host "$file already points at the gateway; nothing changed."; return }
  if ((Test-Path $file) -and -not (Test-Path "$file.m7gtw-backup")) { Copy-Item $file "$file.m7gtw-backup" }
  foreach ($pair in @(@('ANTHROPIC_BASE_URL', $url), @('ANTHROPIC_CUSTOM_HEADERS', $joined))) {
    if ($block.PSObject.Properties[$pair[0]]) { $block.($pair[0]) = $pair[1] } else { $block | Add-Member -NotePropertyName $pair[0] -NotePropertyValue $pair[1] }
  }
  [IO.File]::WriteAllText($file, ($settings | ConvertTo-Json -Depth 100) + "\`n", (New-Object System.Text.UTF8Encoding $false))
  Write-Host "Updated $file"
}`;
}

// Codex on Windows: the same profile file, rewritten only when it differs;
// the key is stored for the Windows user (what setx does) only when it
// differs, and set in this window so Codex can start right away.
function codexWindows(url: string, key: string, model?: string): string {
  // A single-quoted here-string takes the text as it is.
  const profile = codexProfile(url, model);
  return `& {
  # m7gtw: connect Codex to this gateway. Safe to run again.
  $key = '${key}'
  $dir = if ($env:CODEX_HOME) { $env:CODEX_HOME } else { Join-Path $HOME '.codex' }
  $file = Join-Path $dir 'm7gtw.config.toml'
  $want = (@'
${profile}
'@ -replace "\`r\`n", "\`n") + "\`n"
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  if ((Test-Path $file) -and [IO.File]::ReadAllText($file) -ceq $want) { Write-Host "$file is already set; nothing changed." } else {
    if ((Test-Path $file) -and -not (Test-Path "$file.m7gtw-backup")) { Copy-Item $file "$file.m7gtw-backup" }
    [IO.File]::WriteAllText($file, $want, (New-Object System.Text.UTF8Encoding $false))
    Write-Host "Wrote $file"
  }
  $config = Join-Path $dir 'config.toml'
  if ((Test-Path $config) -and [IO.File]::ReadAllText($config) -match '(?m)^\\s*(\\[profiles\\.("m7gtw"|m7gtw)\\]|profile\\s*=\\s*"m7gtw")') { Write-Host "Note: $config has a [profiles.m7gtw] table or profile = \`"m7gtw\`", which Codex refuses beside $file. Remove it." }
  if ([Environment]::GetEnvironmentVariable('M7GTW_GATEWAY_KEY', 'User') -cne $key) {
    [Environment]::SetEnvironmentVariable('M7GTW_GATEWAY_KEY', $key, 'User')
    Write-Host 'Saved M7GTW_GATEWAY_KEY for your Windows user'
  } else { Write-Host 'M7GTW_GATEWAY_KEY is already saved; nothing changed.' }
  $env:M7GTW_GATEWAY_KEY = $key
  if (Test-Path (Join-Path $dir 'app-server-daemon\\app-server.pid')) { Write-Host 'Note: Codex keeps a shared background server on this machine. One started before this setup has no key: restart it from a new terminal, or start Codex with --no-daemon.' }
}`;
}

// Antigravity's CLI (agy) cannot add a header, so the gateway's own
// executable runs a forwarder on 127.0.0.1 that agy is pointed at
// (`gateway antigravity`, which starts agy with CLOUD_CODE_URL set). The
// command writes the gateway's address and the key in files of their own,
// for their owner only (~/.config/m7gtw/gateway-url and antigravity-key;
// not the Codex setup's gateway-key, so each client keeps its own key and
// scopes), and installs the executable of this gateway's release in
// ~/.config/m7gtw/bin when no executable of that release is there, checked
// against the release's SHA256SUMS before it is kept.
export const releaseBase = "https://github.com/m7gtw/gateway/releases/download";
const installBinaryDocs = "https://m7gtw.com/docs/install-binary/";

// Where the command installs the executable, as each shell names it.
export const antigravityStart: Record<ClientSystem, string> = {
  posix: "~/.config/m7gtw/bin/gateway antigravity",
  windows: '& "$env:USERPROFILE\\.config\\m7gtw\\bin\\gateway.exe" antigravity',
};

function antigravityPosix(
  origin: string,
  key: string,
  version?: string,
): string {
  const install = version
    ? `# The gateway executable of this release runs the local forwarder.
if [ -x "$bin" ] && "$bin" version 2>/dev/null | grep -q "\\"version\\":\\"$M7GTW_VERSION\\""; then
  echo "$bin is already version $M7GTW_VERSION; nothing changed."
else
  case "$(uname -s)-$(uname -m)" in
    Linux-x86_64) target=linux-amd64 ;;
    Linux-aarch64|Linux-arm64) target=linux-arm64 ;;
    Darwin-x86_64) target=darwin-amd64 ;;
    Darwin-arm64) target=darwin-arm64 ;;
    *) echo "m7gtw: no release build for $(uname -s) $(uname -m); see ${installBinaryDocs}"; exit 1 ;;
  esac
  base='${releaseBase}'/v$M7GTW_VERSION
  archive="m7gtw-$M7GTW_VERSION-$target.tar.gz"
  work="$(mktemp -d)" || exit 1
  trap 'rm -rf "$work"' EXIT
  if ! curl -fsSL -o "$work/$archive" "$base/$archive" || ! curl -fsSL -o "$work/SHA256SUMS" "$base/SHA256SUMS"; then
    echo "m7gtw: release $M7GTW_VERSION has no $target build to download. Get the gateway executable as ${installBinaryDocs} says and put it at $bin."
    exit 1
  fi
  want="$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1 }' "$work/SHA256SUMS")"
  if command -v sha256sum >/dev/null 2>&1; then got="$(sha256sum "$work/$archive" | awk '{ print $1 }')"; else got="$(shasum -a 256 "$work/$archive" | awk '{ print $1 }')"; fi
  if [ -z "$want" ] || [ "$want" != "$got" ]; then
    echo "m7gtw: the download does not match the release's SHA256SUMS; nothing was installed."
    exit 1
  fi
  tar -xzf "$work/$archive" -C "$work" || exit 1
  mkdir -p "$dir/bin" || exit 1
  cp "$work/m7gtw-$M7GTW_VERSION-$target/gateway" "$bin.new" && chmod 700 "$bin.new" && mv "$bin.new" "$bin" || exit 1
  echo "Installed the gateway executable $M7GTW_VERSION at $bin"
fi`
    : `# The gateway executable runs the local forwarder.
if [ ! -x "$bin" ]; then
  echo "Get the gateway executable as ${installBinaryDocs} says and put it at $bin."
fi`;
  return `sh <<'M7GTW'
# m7gtw: connect Antigravity to this gateway. Safe to run again.
umask 077
M7GTW_URL='${origin}'
M7GTW_KEY='${key}'${version ? `\nM7GTW_VERSION='${version}'` : ""}
dir="$HOME/.config/m7gtw"
bin="$dir/bin/gateway"
mkdir -p "$dir" || exit 1
# Each value goes in a file of its own, for its owner only, written by
# the shell itself: no program receives the key in its arguments.
save() {
  if [ -f "$dir/$1" ] && [ "$(cat "$dir/$1")" = "$2" ]; then
    echo "$dir/$1 already holds this $3; nothing changed."
  else
    printf '%s\\n' "$2" > "$dir/$1" || exit 1
    echo "Wrote the $3 to $dir/$1"
  fi
  chmod 600 "$dir/$1" || exit 1
}
save gateway-url "$M7GTW_URL" address
save antigravity-key "$M7GTW_KEY" key
${install}
echo "Next: sign in to Antigravity in agy, then start it through the gateway: $bin antigravity"
M7GTW`;
}

// PowerShell 5.1 and 7. The text holds no empty line (see codexProfile).
function antigravityWindows(
  origin: string,
  key: string,
  version?: string,
): string {
  const install = version
    ? `  $current = $null
  if (Test-Path $bin) { try { $current = (& $bin version | ConvertFrom-Json).version } catch { $current = $null } }
  if ($current -ceq $version) { Write-Host "$bin is already version $version; nothing changed." } else {
    $target = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'windows-arm64' } else { 'windows-amd64' }
    $base = '${releaseBase}/v' + $version
    $archive = "m7gtw-$version-$target.zip"
    $work = Join-Path ([IO.Path]::GetTempPath()) ('m7gtw-' + [guid]::NewGuid())
    New-Item -ItemType Directory -Path $work | Out-Null
    try {
      try {
        Invoke-WebRequest -UseBasicParsing "$base/$archive" -OutFile (Join-Path $work $archive)
        Invoke-WebRequest -UseBasicParsing "$base/SHA256SUMS" -OutFile (Join-Path $work 'SHA256SUMS')
      } catch { Write-Host "m7gtw: release $version has no $target build to download. Get the gateway executable as ${installBinaryDocs} says and put it at $bin."; return }
      $want = Get-Content (Join-Path $work 'SHA256SUMS') | ForEach-Object { $f = $_ -split '\\s+'; if ($f[1] -ceq $archive -or $f[1] -ceq "*$archive") { $f[0] } } | Select-Object -First 1
      $got = (Get-FileHash -Algorithm SHA256 (Join-Path $work $archive)).Hash
      if (-not $want -or $want -ne $got) { Write-Host "m7gtw: the download does not match the release's SHA256SUMS; nothing was installed."; return }
      try {
        Expand-Archive -Path (Join-Path $work $archive) -DestinationPath $work -ErrorAction Stop
        New-Item -ItemType Directory -Force -Path (Split-Path $bin) -ErrorAction Stop | Out-Null
        Copy-Item (Join-Path $work "m7gtw-$version-$target\\gateway.exe") "$bin.new" -Force -ErrorAction Stop
        Move-Item "$bin.new" $bin -Force -ErrorAction Stop
      } catch { Write-Host "m7gtw: the gateway executable could not be installed at $bin (is gateway antigravity still running?): $($_.Exception.Message)"; return }
      Write-Host "Installed the gateway executable $version at $bin"
    } finally { Remove-Item -Recurse -Force $work }
  }`
    : `  if (-not (Test-Path $bin)) { Write-Host "Get the gateway executable as ${installBinaryDocs} says and put it at $bin." }`;
  return `& {
  # m7gtw: connect Antigravity to this gateway. Safe to run again.
  $url = '${origin}'
  $key = '${key}'${version ? `\n  $version = '${version}'` : ""}
  $ProgressPreference = 'SilentlyContinue'
  $dir = Join-Path $env:USERPROFILE '.config\\m7gtw'
  $bin = Join-Path $dir 'bin\\gateway.exe'
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  foreach ($entry in @(@('gateway-url', $url, 'address'), @('antigravity-key', $key, 'key'))) {
    $file = Join-Path $dir $entry[0]
    if ((Test-Path $file) -and [IO.File]::ReadAllText($file).TrimEnd() -ceq $entry[1]) { Write-Host "$file already holds this $($entry[2]); nothing changed." } else {
      [IO.File]::WriteAllText($file, $entry[1] + "\`n", (New-Object System.Text.UTF8Encoding $false))
      Write-Host "Wrote the $($entry[2]) to $file"
    }
  }
${install}
  Write-Host "Next: sign in to Antigravity in agy, then start it through the gateway: & '$bin' antigravity"
}`;
}
