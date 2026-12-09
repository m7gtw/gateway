// Docs images (performance skill, 2026-11-28). A Markdown image from
// /docs/images/ is a file of public/ that Astro does not process, so it was
// served as written: a 318 KB PNG with no size, fetched with the page even
// below the fold. sync-docs.mjs writes a WebP beside each image a page shows
// (writeWebp), and MarkdownContent.astro gives each <img> (sizeImages):
//   - width and height from the file, so the page keeps its layout while it loads;
//   - loading="lazy" and decoding="async": the browser fetches it near the screen;
//   - the WebP in a <picture>, with the original as the fallback (50 KB, not 318 KB).
// The original stays: it is the fallback and what the Markdown twins link to.
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import sharp from "sharp";

/** Width and height of a PNG or JPEG, or null for anything else. */
export function imageSize(b) {
  if (b.length > 24 && b.readUInt32BE(0) === 0x89504e47) return { width: b.readUInt32BE(16), height: b.readUInt32BE(20) };
  if (b[0] === 0xff && b[1] === 0xd8) {
    for (let i = 2; i + 9 < b.length; ) {
      if (b[i] !== 0xff) return null;
      const marker = b[i + 1];
      const length = b.readUInt16BE(i + 2);
      // Start of frame (baseline, progressive, ...), not DHT, JPG or DAC.
      if (marker >= 0xc0 && marker <= 0xcf && ![0xc4, 0xc8, 0xcc].includes(marker)) return { width: b.readUInt16BE(i + 7), height: b.readUInt16BE(i + 5) };
      i += 2 + length;
    }
  }
  return null;
}

/**
 * Writes public/images/<name>.webp for every /docs/images/ PNG or JPEG the
 * pages reference. Quality 90: a screenshot of the console stays sharp, at
 * about a sixth of the PNG's bytes. Returns how many it wrote.
 */
export async function writeWebp(publicDir, markdowns) {
  const refs = new Set();
  for (const md of markdowns) for (const [, path] of md.matchAll(/\/docs\/(images\/[^\s)"'?#]+\.(?:png|jpe?g))/gi)) refs.add(path);
  let n = 0;
  for (const path of refs) {
    const file = join(publicDir, path);
    if (!existsSync(file)) continue;
    writeFileSync(file.replace(/\.[a-z]+$/i, ".webp"), await sharp(readFileSync(file)).webp({ quality: 90 }).toBuffer());
    n++;
  }
  return n;
}

/** The page's /docs/images/ PNG and JPEG <img> tags, sized, lazy and with their WebP. */
export function sizeImages(html, publicDir) {
  return html.replace(/<img\b([^>]*?)\ssrc="\/docs\/(images\/[^"?#]+\.(?:png|jpe?g))"([^>]*)>/gi, (tag, before, path, after) => {
    const file = join(publicDir, path);
    if (!existsSync(file)) return tag;
    const size = imageSize(readFileSync(file));
    const attrs = `${before} src="/docs/${path}"${after.replace(/\s*\/$/, "")}`;
    const img = `<img${attrs}${size ? ` width="${size.width}" height="${size.height}"` : ""} loading="lazy" decoding="async">`;
    const webp = path.replace(/\.[a-z]+$/i, ".webp");
    return existsSync(join(publicDir, webp)) ? `<picture><source srcset="/docs/${webp}" type="image/webp">${img}</picture>` : img;
  });
}
