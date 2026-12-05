// Copies the pinned Swagger UI into public/ under a versioned directory, so
// /docs is self-hosted (no CDN) and the immutable cache never serves a stale
// bundle after an upgrade.
import { copyFileSync, mkdirSync, readFileSync, rmSync, readdirSync } from "node:fs";
import { join } from "node:path";

const source = "node_modules/swagger-ui-dist";
const { version } = JSON.parse(readFileSync(join(source, "package.json"), "utf8"));
for (const entry of readdirSync("public")) {
  if (entry.startsWith("swagger-")) rmSync(join("public", entry), { recursive: true });
}
const target = join("public", `swagger-${version}`);
mkdirSync(target, { recursive: true });
for (const file of ["swagger-ui-bundle.js", "swagger-ui.css", "LICENSE", "NOTICE"]) {
  copyFileSync(join(source, file), join(target, file));
}
console.log(`swagger-ui ${version} -> ${target}`);
