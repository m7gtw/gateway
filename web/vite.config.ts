import { defineConfig, type Plugin } from 'vite'
import { writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

// The weight of each module in the bundle, as Rollup renders it (after tree
// shaking, before minification), grouped by package or by source file. It is
// written next to dist, never inside it: everything in dist is embedded and
// served under /ui/. scripts/check-bundle-budget.mjs prints its top rows.
const report: Plugin = {
  name: 'bundle-report',
  apply: 'build',
  generateBundle(_options, bundle) {
    const weights: Record<string, number> = {}
    for (const chunk of Object.values(bundle)) {
      if (chunk.type !== 'chunk') continue
      for (const [id, module] of Object.entries(chunk.modules)) {
        const packaged = id.split('node_modules/').pop()!
        const parts = packaged.split('/')
        const key = id.includes('node_modules/')
          ? parts.slice(0, parts[0].startsWith('@') ? 2 : 1).join('/')
          : id.replace(/^.*\/web\//, '')
        weights[key] = (weights[key] ?? 0) + module.renderedLength
      }
    }
    const rows = Object.entries(weights).sort((a, b) => b[1] - a[1])
    writeFileSync(fileURLToPath(new URL('./bundle-report.json', import.meta.url)), JSON.stringify(rows, null, 1) + '\n')
  },
}

export default defineConfig({ base: '/ui/', plugins: [report], build: {
    outDir: 'dist',
    emptyOutDir: true,
    manifest: 'asset-manifest.json',
    // The console already needs ES2022 browsers (structuredClone: Chrome 98,
    // Safari 15.4, Firefox 94), so its syntax is not lowered further: 54 KB
    // less JavaScript than Vite's default target.
    target: 'es2022',
    // The console is a self-contained bundle: the brand fonts go in as data URIs.
    assetsInlineLimit: (file: string) => (file.endsWith('.woff2') ? true : undefined),
  }, server: { proxy: { '/api': 'http://127.0.0.1:8080' } } })
