// The downloadable copy of deploy/terraform/local/, published with the
// site at /docs/downloads/m7gtw-terraform-local.zip and linked from the
// Quickstart. The archive is reproducible: the same files give the same
// bytes on any machine, whatever their timestamps, owners or modes on disk.
// Entries are sorted, stored without compression (a compressor's output may
// differ between zlib builds), dated 1980-01-01 00:00 and marked 0644.
//
// Only the module's own files go in, by name: the five *.tf files, the
// port-forward script, the provider lock, the README and the .gitignore that
// keeps a state out of a reader's repository. A local .terraform/ directory,
// a state, a tfvars, an *_override.tf file or the .port-forward/ directory of
// a running forward left in the folder is never published.
//
// usage: node docs-site/scripts/terraform-zip.mjs <output.zip> [module directory]
import { readFileSync, readdirSync, writeFileSync, mkdirSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { crc32 } from "node:zlib";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..", "..");
export const MODULE_DIR = join(repo, "deploy", "terraform", "local");
export const ZIP_ROOT = "m7gtw-terraform-local";
export const ZIP_NAME = `${ZIP_ROOT}.zip`;

export const MODULE_FILES = [".gitignore", ".terraform.lock.hcl", "README.md", "expose.tf", "main.tf", "outputs.tf", "port-forward.sh", "variables.tf", "versions.tf"];

export function moduleFiles(dir = MODULE_DIR) {
  const present = new Set(readdirSync(dir, { withFileTypes: true }).filter((e) => e.isFile()).map((e) => e.name));
  for (const required of MODULE_FILES) {
    if (!present.has(required)) throw new Error(`terraform-zip: ${required} is missing from ${dir}`);
  }
  return [...MODULE_FILES].sort();
}

// MS-DOS time and date of 1980-01-01 00:00:00, the earliest a zip can hold.
const DOS_TIME = 0;
const DOS_DATE = (0 << 9) | (1 << 5) | 1;
const UNIX_FILE_0644 = (0o100644 << 16) >>> 0;

export function buildZip(dir = MODULE_DIR) {
  const locals = [];
  const centrals = [];
  let offset = 0;
  for (const name of moduleFiles(dir)) {
    const data = readFileSync(join(dir, name));
    const path = Buffer.from(`${ZIP_ROOT}/${name}`, "utf8");
    const crc = crc32(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(10, 4); // version needed: 1.0, stored
    local.writeUInt16LE(0x0800, 6); // UTF-8 names
    local.writeUInt16LE(0, 8); // stored
    local.writeUInt16LE(DOS_TIME, 10);
    local.writeUInt16LE(DOS_DATE, 12);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(data.length, 18);
    local.writeUInt32LE(data.length, 22);
    local.writeUInt16LE(path.length, 26);
    local.writeUInt16LE(0, 28);
    locals.push(local, path, data);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE((3 << 8) | 10, 4); // made by: Unix, 1.0
    central.writeUInt16LE(10, 6);
    central.writeUInt16LE(0x0800, 8);
    central.writeUInt16LE(0, 10);
    central.writeUInt16LE(DOS_TIME, 12);
    central.writeUInt16LE(DOS_DATE, 14);
    central.writeUInt32LE(crc, 16);
    central.writeUInt32LE(data.length, 20);
    central.writeUInt32LE(data.length, 24);
    central.writeUInt16LE(path.length, 28);
    central.writeUInt16LE(0, 30); // extra
    central.writeUInt16LE(0, 32); // comment
    central.writeUInt16LE(0, 34); // disk
    central.writeUInt16LE(0, 36); // internal attributes
    central.writeUInt32LE(UNIX_FILE_0644, 38);
    central.writeUInt32LE(offset, 42);
    centrals.push(central, path);
    offset += local.length + path.length + data.length;
  }
  const directory = Buffer.concat(centrals);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(centrals.length / 2, 8);
  end.writeUInt16LE(centrals.length / 2, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, directory, end]);
}

export function writeZip(output, dir = MODULE_DIR) {
  mkdirSync(dirname(output), { recursive: true });
  writeFileSync(output, buildZip(dir));
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  if (process.argv.length < 3 || process.argv.length > 4) {
    console.error("usage: node docs-site/scripts/terraform-zip.mjs <output.zip> [module directory]");
    process.exit(2);
  }
  writeZip(resolve(process.argv[2]), process.argv[3] ? resolve(process.argv[3]) : MODULE_DIR);
}
