import { defineConfig, type Plugin } from 'vite'
import { writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { endpoints } from './src/endpointCatalog.ts'
import { keyRouteCatalogFrom } from './src/keyRouteScopes.ts'
import { copyEndpointCatalog } from './scripts/copy-endpoint-catalog.mjs'

copyEndpointCatalog(new URL('./public/endpoint-catalog.json', import.meta.url), endpoints)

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

const sourceDir = fileURLToPath(new URL('./src/', import.meta.url)).replaceAll('\\', '/')

// Most references use these tokens. Give them a prefix distinct from the
// general color prefix so their aliases cannot collide with other colors.
const colorAliases = new Map([
  ['text-soft', 'ts'],
  ['line-strong', 'ls'],
  ['line', 'l'],
  ['text', 't'],
  ['text-faint', 'tf'],
  ['primary', 'p'],
  ['surface', 's'],
  ['text-high', 'th'],
  ['surface-raised', 'sr'],
  ['danger-text', 'dt'],
  ['text-body', 'tb'],
])

// The color properties are internal to the closed page. Shorten their names
// in CSS and TypeScript. Runtime palette lookups keep their suffixes.
const compactColorProperties: Plugin = {
  name: 'compact-color-properties',
  apply: 'build',
  enforce: 'pre',
  transform(source, id) {
    if (!id.startsWith(sourceDir) || !/\.(css|tsx?)$/.test(id) || !source.includes('--color-')) return
    const code = source.replace(/--color-([\w-]*)/g, (_, name: string) => {
      const alias = colorAliases.get(name)
      return alias ? `--t-${alias}` : `--c-${name}`
    })
    return { code, map: null }
  },
}

// Use system stacks in the closed console. The generated design tokens also
// serve surfaces that use the brand's embedded fonts.
const consoleFonts: Plugin = {
  name: 'console-fonts',
  enforce: 'pre',
  transform(source, id) {
    if (id !== sourceDir + 'tokens.css') return
    return source
      .replace(/@font-face\s*\{[^}]*\}\s*/g, '')
      .replace(/--font-(body|display):[^;]+;/g, '--font-$1:system-ui,sans-serif;')
      .replace(/--font-mono:[^;]+;/g, '--font-mono:ui-monospace,monospace;')
  },
}

export default defineConfig(({ command }) => ({
  base: '/ui/',
  define: {
    __KEY_ROUTE_CATALOG__: JSON.stringify(
      keyRouteCatalogFrom(endpoints).map(({ scope, path, title, capability, feature }) =>
        [scope, path, title, capability, feature],
      ),
    ),
  },
  plugins: [consoleFonts, compactColorProperties, report],
  oxc: command === 'build' ? {
    // Positional children save a property name on each JSX element.
    jsx: { runtime: 'classic', pragma: '__consoleElement', pragmaFrag: '__consoleFragment' },
    jsxInject: "import { element as __consoleElement, fragment as __consoleFragment } from '/src/consoleJsx.ts'",
  } : undefined,
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    manifest: 'asset-manifest.json',
    // The console already needs ES2022 browsers (structuredClone: Chrome 98,
    // Safari 15.4, Firefox 94), so its syntax is not lowered further: 54 KB
    // less JavaScript than Vite's default target.
    target: 'es2022',
    // Keep any remaining console assets inline in the closed page.
    assetsInlineLimit: (file: string) => (file.endsWith('.woff2') ? true : undefined),
  },
  server: { proxy: { '/api': 'http://127.0.0.1:8080' } },
}))
