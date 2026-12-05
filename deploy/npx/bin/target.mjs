// The packed filenames use Go target names; Node uses x64 and win32 instead.
export function binaryName(platform, arch) {
  const targets = {
    "darwin:arm64": "darwin-arm64",
    "darwin:x64": "darwin-amd64",
    "linux:arm64": "linux-arm64",
    "linux:x64": "linux-amd64",
    "win32:x64": "windows-amd64.exe",
  };
  return targets[`${platform}:${arch}`] ?? null;
}
