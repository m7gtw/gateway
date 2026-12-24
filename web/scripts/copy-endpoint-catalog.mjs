// Stage the on-demand catalog in public/ for Vite to copy into the embedded dist.
import { existsSync, readFileSync, writeFileSync } from "node:fs";

export function copyEndpointCatalog(target, endpoints) {
  const json = JSON.stringify(endpoints);
  if (!existsSync(target) || readFileSync(target, "utf8") !== json)
    writeFileSync(target, json);
}
