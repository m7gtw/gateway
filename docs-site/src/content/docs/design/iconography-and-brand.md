---
title: "Iconography and brand"
description: "The product's mark is m7; its interface icons come from one line-icon set. Part of the design system."
---

The product's mark is m7; its interface icons come from one line-icon set. Part of the [design system](/docs/design/overview/).

## m7

One soft outline that reads "m7" as a ligature, the two humps of an m and the bar of a 7, with two capsule eyes. It is filled with a gradient from `--color-brand-light` through `--color-brand-strong` to `--color-brand-blue`, and its eyes are `--color-brand-eyes`. The console's engine (`web/src/m7/`, five modules: shape, physics, eyes, interaction and the SVG renderer) draws it every frame from a spring mesh. Everything else uses the static mark, the engine's rest pose computed from the same modules (`web/src/m7/staticMark.ts`), so the two never drift apart.

| Form | Where it comes from | Use |
|---|---|---|
| Live, non-interactive | `BotMark` in `web/src/BotMark.tsx`, mounting `web/src/m7` | The rail's brand, login card, boot screen, and inside the m7 ai launcher. It breathes, blinks and follows the pointer with its eyes; it cannot be pressed or dragged. |
| Static, inline | `docs-site/src/components/SiteTitle.astro`, built from `staticMark.ts` | The site title. It floats and blinks in CSS only, with no script. |
| Static file | `docs/images/brand/logo.svg`, copied to `docs-site/public/favicon.svg` | Slides, images, the site favicon; also `web/favicon.ico` (16, 32, 48 and 64 px), served at `/favicon.ico`. |
| Animated file | `docs/images/brand/logo-animated.svg` | Places that take an SVG file and can animate it with CSS only. |

The console's favicon is the static mark, built at run time by `setBotFavicon()` from the brand tokens' computed values (the console is a closed bundle and cannot ship a favicon file).

<!-- design-tokens:color-brand -->
| Token | Dark | Light | Use |
|---|---|---|---|
| `--color-brand-light` | `#8aeef8` | `#8aeef8` | First stop (0) of the m7 gradient, live and static. |
| `--color-brand-strong` | `#29bfd4` | `#29bfd4` | Middle stop (0.42) of the m7 gradient; the cyan glow of the m7 ai send button. |
| `--color-brand-blue` | `#3f6fe8` | `#3f6fe8` | Last stop (1) of the m7 gradient; the blue glow ring of the m7 ai launcher. |
| `--color-brand-mint` | `#35d6a6` | `#35d6a6` | Third hue of the background field (ribbons and rays); never text or a control. |
| `--color-brand-eyes` | `#07222a` | `#07222a` | m7's eyes. |
| `--color-brand-sheen` | `#ffffff` | `#ffffff` | The sheen over the live m7 (its stops fade it from 0.34 to 0). |
| `--color-on-brand-accent` | `#101529` | `#101529` | Text on an operator's branding accent. It is the server's contrast rule (brandingInk in internal/config/branding.go), so the check pins the three copies together. |
<!-- /design-tokens:color-brand -->

The SVG files cannot read CSS, so they carry the brand hex values literally: the three gradient stops and the eye ink, once each. The design-token check fails when a file stops using the values of the brand roles or the site favicon stops being a copy of `logo.svg`, and the console's `m7.test.mjs` fails when a file is not the engine's current rest pose. To change a color or the drawing, change the token or the engine and write the files again from `staticMark.ts`; never edit a file by hand.

### Using the mark

- Keep the live m7 at least 24px wide; below that, and for the favicon, use the static mark.
- Use the interactive form (press, pull, a click that changes its expression) only where it has room to be pulled; the console uses the non-interactive form everywhere.
- m7 keeps its colors in both themes. In the console it sits in the rail, which is dark glass in dark and in light; on a light surface (the light login card, the light site) it is a logo next to the product name, which carries the name in text (logos are exempt from the contrast minimum; see [Color](/docs/design/color/#contrast)). Never place it on a cyan ground.
- In the rail and on the boot screen m7 is drawn without a glow or a halo around it.
- Do not recolor m7 or its eyes, outline it, stretch it, add a tile behind it, or give it a mouth or limbs.
- A custom logo set in the console's Branding settings (`logo_data_uri`) replaces m7 in the console and brings back the rounded tile behind it; see [Console branding](/docs/features/console-branding/).

## Interface icons

The console uses [Lucide](https://lucide.dev) through `lucide-react` (pinned in `web/package.json`), imported icon by icon so the bundle only carries what it uses.

- **Size:** existing screens use 13 to 20px, set per icon with the `size` prop. New work uses 16px in buttons, fields and table actions, and 18px in panel headers.
- **Where icons are left out:** the rail is text only, and the stats at the top of a page have no icon tiles. An icon earns its place by naming an action, not by decorating a label.
- **Stroke:** Lucide's default 2px; do not mix in filled icons.
- **Color:** icons inherit the text color (`currentColor`); state icons take their state's color.
- **Status marks** are not icons: a status is a word with a small mark drawn in CSS, whose shape changes with the state (see [Color](/docs/design/color/#status)).
- **The theme switch** is the one icon drawn inline instead of taken from the set: a disc, half filled, 18px, in `currentColor`.
- **Label:** an icon that is the only content of a button needs an accessible name (`aria-label`) and, for mouse users, a `title`. Decorative icons next to text are hidden from assistive technology.

```tsx
import { RefreshCw } from "lucide-react";

<button className="identity-button" type="button">
  <RefreshCw size={16} aria-hidden="true" />
  Refresh
</button>;
```

The site uses Starlight's built-in icons (search, theme switch, external links, card arrows) and adds none of its own.
