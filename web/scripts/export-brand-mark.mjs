// Writes the static m7 mark from the console's own engine source.
//   node web/scripts/export-brand-mark.mjs [--ico] [--social]
// The geometry is the engine's rest pose (web/src/m7/staticMark.ts and
// animatedMark.ts: the same
// shape and eye modules the live bot runs); the gradient stops and the eye ink
// are the design tokens brand-light, brand-strong, brand-blue and brand-eyes
// from design-tokens/tokens.json. Outputs:
//   docs/images/brand/logo.svg            static: favicon, README, slides
//   docs/images/brand/logo-animated.svg   CSS-only float and blink, no script
//   docs-site/public/favicon.svg          a copy of logo.svg
//   web/favicon.ico (with --ico)          logo.svg at 16, 32, 48 and 64 px
// web/tests/m7.test.mjs fails when a file differs from what this writes.
import { readFileSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const root = join(here, '..', '..');
const { staticMarkSVG } = await import(pathToFileURL(join(root, 'web/src/m7/staticMark.ts')).href);
const { animatedMarkSVG } = await import(pathToFileURL(join(root, 'web/src/m7/animatedMark.ts')).href);
const roles = JSON.parse(readFileSync(join(root, 'design-tokens/tokens.json'), 'utf8')).color.roles;
const colors = {
  light: roles['brand-light'].dark,
  strong: roles['brand-strong'].dark,
  blue: roles['brand-blue'].dark,
  eyes: roles['brand-eyes'].dark,
};
const still = staticMarkSVG(colors);
const animated = animatedMarkSVG(colors);
for (const [path, body] of [
  ['docs/images/brand/logo.svg', still],
  ['docs/images/brand/logo-animated.svg', animated],
  ['docs-site/public/favicon.svg', still],
]) {
  writeFileSync(join(root, path), body);
  console.log('wrote', path, `${body.length} bytes`);
}

if (process.argv.includes('--ico')) {
  // PNGs drawn by Chromium from logo.svg, packed into one ICO (PNG entries).
  const require = createRequire(join(root, 'web/package.json'));
  const { chromium } = require('@playwright/test');
  const browser = await chromium.launch();
  const page = await browser.newPage();
  const sizes = [16, 32, 48, 64];
  const pngs = [];
  for (const size of sizes) {
    await page.setViewportSize({ width: size, height: size });
    await page.setContent(`<style>html,body{margin:0;background:transparent}svg{display:block;width:${size}px;height:${size}px}</style>${still}`);
    pngs.push(await page.screenshot({ omitBackground: true, clip: { x: 0, y: 0, width: size, height: size } }));
  }
  await browser.close();
  const header = Buffer.alloc(6 + 16 * sizes.length);
  header.writeUInt16LE(0, 0);
  header.writeUInt16LE(1, 2);
  header.writeUInt16LE(sizes.length, 4);
  let offset = header.length;
  sizes.forEach((size, i) => {
    const at = 6 + 16 * i;
    header.writeUInt8(size % 256, at);
    header.writeUInt8(size % 256, at + 1);
    header.writeUInt8(0, at + 2);
    header.writeUInt8(0, at + 3);
    header.writeUInt16LE(1, at + 4);
    header.writeUInt16LE(32, at + 6);
    header.writeUInt32LE(pngs[i].length, at + 8);
    header.writeUInt32LE(offset, at + 12);
    offset += pngs[i].length;
  });
  const ico = Buffer.concat([header, ...pngs]);
  writeFileSync(join(root, 'web/favicon.ico'), ico);
  console.log('wrote web/favicon.ico', `${ico.length} bytes`);
}

// The hosted docs' social card and structured-data logo, drawn by
// Chromium with the site's own fonts and the dark theme's tokens:
//   docs-site/public/og.png    1200 x 630, Open Graph and Twitter card
//   docs-site/public/logo.png  512 x 512, the Organization logo (JSON-LD)
if (process.argv.includes('--social')) {
  const require = createRequire(join(root, 'web/package.json'));
  const { chromium } = require('@playwright/test');
  const font = (pkg, family) => {
    const file = join(root, `web/node_modules/@fontsource-variable/${pkg}/files/${pkg}-latin-wght-normal.woff2`);
    return `@font-face{font-family:"${family}";font-weight:100 900;src:url(data:font/woff2;base64,${readFileSync(file).toString('base64')}) format("woff2")}`;
  };
  const tone = (name) => roles[name].dark;
  const css = `${font('space-grotesk', 'Space Grotesk')}${font('manrope', 'Manrope')}
    html,body{margin:0}
    .card{box-sizing:border-box;width:1200px;height:630px;padding:88px 96px;display:flex;align-items:center;gap:72px;
      color:${tone('text')};font-family:Manrope;
      background:radial-gradient(circle at 18% 30%,${tone('brand-blue')}55,transparent 46%),radial-gradient(circle at 92% 88%,${tone('brand-mint')}33,transparent 40%),${tone('bg')}}
    .card svg{width:300px;height:300px;flex:none}
    h1{font-family:"Space Grotesk";font-size:112px;font-weight:600;letter-spacing:-0.02em;margin:0 0 20px}
    p{font-size:40px;line-height:1.25;margin:0;color:${tone('text-soft')}}
    .url{margin-top:44px;font-size:30px;color:${tone('primary')}}
    .logo{width:512px;height:512px;display:grid;place-items:center;background:${tone('bg')}}
    .logo svg{width:400px;height:400px}`;
  const browser = await chromium.launch();
  const page = await browser.newPage();
  const shoot = async (html, width, height, out) => {
    await page.setViewportSize({ width, height });
    await page.setContent(`<style>${css}</style>${html}`);
    await page.evaluate(() => document.fonts.ready);
    const png = await page.screenshot({ clip: { x: 0, y: 0, width, height } });
    writeFileSync(join(root, out), png);
    console.log('wrote', out, `${png.length} bytes`);
  };
  await shoot(
    `<div class="card">${still}<div><h1>m7gtw</h1><p>The self-hosted AI gateway: one API for every provider, with cost, governance and tracing.</p><p class="url">m7gtw.com/docs</p></div></div>`,
    1200,
    630,
    'docs-site/public/og.png',
  );
  await shoot(`<div class="logo">${still}</div>`, 512, 512, 'docs-site/public/logo.png');
  await browser.close();
}
