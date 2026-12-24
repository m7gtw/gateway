#!/usr/bin/env python3
"""Render and check the design tokens shared by the console and the documentation site.

design-tokens/tokens.json is the only source. `write` renders:
  web/src/tokens.css                 console (dark and light, fonts inlined by Vite)
  docs-site/src/styles/tokens.css    documentation site (dark and light)
  the token tables between <!-- design-tokens:NAME --> markers in docs/design-system/

`check` fails when any of these is stale, when a declared text/background pair
misses its WCAG contrast minimum, when a consumer stylesheet uses a color literal
or an undefined token, when any console stylesheet or component writes a color
literal instead of a token, or when the console and the site stop reading
the same tokens. `contrast` prints the contrast table. Standard library only,
Python 3.9 or newer (the macOS system Python).
"""

import argparse
import json
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parent.parent
SOURCE = Path("design-tokens/tokens.json")
CONSOLE_CSS = Path("web/src/tokens.css")
SITE_CSS = Path("docs-site/src/styles/tokens.css")
DOCS_DIR = Path("docs/design-system")
# Hand-written layers that map tokens onto each product. They must not carry
# their own colors, or a token change would stop reaching them.
CONSUMERS = (Path("web/src/theme.css"), Path("docs-site/src/styles/m7gtw-theme.css"))
# Every stylesheet whose token references must resolve (a typo in var() falls
# back silently, so the check is the only thing that notices).
TOKEN_READERS = ("web/src/*.css", "web/src/*.tsx", "web/src/*.ts", "web/src/m7/*.ts", "docs-site/src/styles/*.css", "docs-site/src/components/*.astro")
# Site files: they must not read a console-only role, which has no light value.
SITE_READERS = ("docs-site/src/styles/*.css", "docs-site/src/components/*.astro")
# Every console stylesheet and component: a color is a token, never a
# literal, so changing a token reaches the whole console.
CONSOLE_SOURCES = ("web/src/*.css", "web/src/*.tsx", "web/src/*.ts", "web/src/m7/*.ts")
# The few literals that are data rather than console styling, with the exact
# number of times each occurs: a new use of the same value elsewhere in the
# file fails, and so does an entry that no longer occurs. The m7 engine
# (web/src/m7/) reads the brand tokens too: the favicon takes their computed
# values at run time, so no brand color is written in the console either.
LITERAL_ALLOWLIST = {
    "web/src/branding.ts": {
        "#101529": (1, "the branding contrast ink, mirrored from the server rule; pinned to --color-on-brand-accent below"),
    },
    "web/src/BrandingEditor.tsx": {
        "#9ca8ff": (2, "the color picker's value and placeholder when no accent is set: an API value an operator chooses, not a console color"),
    },
    "web/src/endpointCatalog.ts": {
        "#9ca8ff": (1, "an accent_color in an API request example"),
    },
}
# The browser chrome color of the console page cannot read CSS: it must be the page background.
THEME_COLOR = (Path("web/index.html"), re.compile(r'<meta name="theme-color" content="([^"]*)"'))
# The server's copy of the branding ink: the console, the server and the token agree.
BRANDING_INK = (Path("internal/config/branding.go"), re.compile(r'brandingInk\s*=\s*"(#[0-9a-fA-F]{6})"'))
BRANDING_INK_TS = re.compile(r'const ink = "(#[0-9a-fA-F]{6})";')
# Color-bearing JSX attributes and style keys whose value may be a named color.
JSX_COLOR_KEYS = r"(?:fill|stroke|color|stopColor|floodColor|lightingColor|background|backgroundColor|borderColor|outlineColor|caretColor|accentColor|textDecorationColor|fillStyle|strokeStyle)"
TOKEN_PREFIXES = ("color", "font", "line-height", "letter-spacing", "space", "size", "radius", "blur", "saturate", "opacity", "shadow", "motion", "breakpoint")
# Lengths that follow the console's desktop rem scale (scale_vars).
REM_GROUPS = ("space", "size", "radius", "breakpoint")
SCALE_GROUPS = ("space", "size", "radius", "blur", "saturate", "shadow", "motion", "breakpoint")
THEMES = ("dark", "light")
HEADER = "/* Generated from design-tokens/tokens.json ({target}).\n   Do not edit: change the JSON and regenerate it with the design-token tool. */\n"
HEX = re.compile(r"#[0-9a-fA-F]{3,8}\b")
COLOR_FUNCTION = re.compile(r"\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(", re.I)
NAMED_COLORS = set("""aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet
brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan
darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred
darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet deeppink deepskyblue
dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray
green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen
lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink
lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen
linen magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue
mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin navajowhite navy
oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip
peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue saddlebrown salmon sandybrown
seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal
thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen""".split())
# CSS system colors are colors too (they follow the OS, not the tokens).
NAMED_COLORS |= set("""canvas canvastext linktext visitedtext activetext buttonface buttontext buttonborder field
fieldtext highlight highlighttext selecteditem selecteditemtext mark marktext graytext accentcolor accentcolortext""".split())
# A named color only counts where a color is accepted, so `font-family: Gold`
# or `animation-name: tan` is not one. Custom properties may hold a color.
COLOR_PROPERTY = re.compile(r"^(?:--.*|.*color.*|background.*|border.*|outline.*|.*shadow|fill|stroke|column-rule.*|text-decoration.*|text-emphasis.*|filter|scrollbar-color|mask.*)$", re.I)
REF =re.compile(r"^\{([a-z0-9-]+)\}(?:/([0-9a-f]{2}))?$")


class TokenError(Exception):
    pass


def load(root=ROOT):
    return json.loads((root / SOURCE).read_text(encoding="utf-8"))


def public(mapping):
    return {k: v for k, v in mapping.items() if not k.startswith("$")}


# ---------------------------------------------------------------- colors


def parse_hex(value):
    value = value.lstrip("#")
    if len(value) not in (6, 8) or not re.fullmatch(r"[0-9a-fA-F]+", value):
        raise TokenError(f"color must be #rrggbb or #rrggbbaa: #{value}")
    rgb = tuple(int(value[i:i + 2], 16) for i in (0, 2, 4))
    alpha = int(value[6:8], 16) / 255 if len(value) == 8 else 1.0
    return rgb, alpha


def resolve(roles, name, theme, seen=()):
    """The literal #hex of a role in a theme, following {role} and {role}/aa references."""
    if name not in roles:
        raise TokenError(f"unknown color role: {name}")
    if name in seen:
        raise TokenError(f"reference cycle: {' -> '.join(seen + (name,))}")
    value = roles[name].get(theme)
    if not isinstance(value, str):
        raise TokenError(f"color role {name} has no {theme} value")
    match = REF.match(value)
    if not match:
        parse_hex(value)
        return value.lower()
    base = resolve(roles, match.group(1), theme, seen + (name,))
    return f"{base[:7]}{match.group(2)}" if match.group(2) else base


def console_only(role):
    """A role without a light value exists only in the console, which is dark."""
    return "light" not in role


def chart_series(tokens):
    """(token name, palette, key, {theme: #hex}) for every validated chart color."""
    out = []
    for palette, spec in public(tokens["color"].get("chart", {})).items():
        for key, value in spec["series"].items():
            values = value if isinstance(value, dict) else {"dark": value}
            for theme, hex_value in values.items():
                if theme not in THEMES:
                    raise TokenError(f"chart {palette}.{key}: unknown theme {theme}")
                # A validated palette is a set of fixed values, never references.
                parse_hex(hex_value)
            out.append((f"chart-{palette}-{key}", palette, key, values))
    return out


def colors(tokens, theme):
    roles = public(tokens["color"]["roles"])
    names = [name for name in roles if theme == "dark" or not console_only(roles[name])]
    out = {name: resolve(roles, name, theme) for name in names}
    for name, alphas in public(tokens["color"]["alphas"]).items():
        if name not in roles:
            raise TokenError(f"alpha variants of an unknown role: {name}")
        if name not in out:
            continue
        for alpha in alphas:
            if not re.fullmatch(r"[0-9a-f]{2}", alpha):
                raise TokenError(f"alpha must be two lowercase hex digits: {name}/{alpha}")
            if f"{name}-a{alpha}" in roles:
                raise TokenError(f"alpha variant {name}-a{alpha} collides with a role of the same name")
            out[f"{name}-a{alpha}"] = f"{out[name][:7]}{alpha}"
    for token, palette, key, values in chart_series(tokens):
        if token in roles:
            raise TokenError(f"chart color {token} collides with a role of the same name")
        if theme in values:
            out[token] = values[theme].lower()
    return out


def console_only_tokens(tokens):
    """Tokens declared for the dark console only: the site must not read them."""
    return set(colors(tokens, "dark")) - set(colors(tokens, "light"))


def luminance(rgb):
    def channel(v):
        c = v / 255
        return c / 12.92 if c <= 0.04045 else ((c + 0.055) / 1.055) ** 2.4
    r, g, b = (channel(v) for v in rgb)
    return 0.2126 * r + 0.7152 * g + 0.0722 * b


def composite(top, below):
    """Alpha-composite a #hex color over an opaque RGB tuple."""
    rgb, alpha = parse_hex(top)
    return tuple(round(alpha * c + (1 - alpha) * b) for c, b in zip(rgb, below))


def ratio(fg, bg):
    a, b = sorted((luminance(fg), luminance(bg)), reverse=True)
    return (a + 0.05) / (b + 0.05)


def contrast_rows(tokens):
    """One row per declared pair and theme: (theme, pair, ratio, passed)."""
    rows = []
    for pair in tokens["contrast"]:
        # Only graphics (a logo, a decorative mark) may carry an exception;
        # text and UI components always meet their minimum.
        if pair.get("exception") and pair.get("kind") != "graphic":
            raise TokenError(f"contrast {pair['fg']} on {pair['bg']}: only a \"kind\": \"graphic\" pair may carry an exception")
        palettes = {theme: colors(tokens, theme) for theme in THEMES}
        names = (pair["fg"], pair["bg"], pair.get("over", "bg"))
        # A pair of console-only roles is checked in the console's dark theme;
        # naming a theme explicitly still fails when a role is missing there.
        default = [t for t in THEMES if all(n in palettes[t] for n in names)] or list(THEMES)
        for theme in pair.get("themes", default):
            palette = palettes[theme]
            for name in names:
                if name not in palettes["dark"]:
                    raise TokenError(f"contrast {pair['fg']} on {pair['bg']}: unknown color token {name}")
                if name not in palette:
                    raise TokenError(f"contrast {pair['fg']} on {pair['bg']}: {name} has no {theme} value (a console-only role)")
            base_rgb, base_alpha = parse_hex(palette[pair.get("over", "bg")])
            if base_alpha < 1:
                raise TokenError(f"backdrop {pair.get('over', 'bg')} must be opaque ({theme})")
            bg = composite(palette[pair["bg"]], base_rgb)
            fg = composite(palette[pair["fg"]], bg)
            value = ratio(fg, bg)
            # A justified exception is reported, never silently dropped.
            rows.append((theme, pair, value, value + 1e-9 >= pair["min"] or bool(pair.get("exception"))))
    return rows


# ---------------------------------------------------------------- CSS


def scale_vars(tokens):
    """Every non-color custom property, in a stable order."""
    font = tokens["font"]
    out = [(f"font-{k}", v) for k, v in font["family"].items()]
    out += [(f"font-size-{k}", v) for k, v in font["size"].items()]
    out += [(f"font-weight-{k}", v) for k, v in font["weight"].items()]
    out += [(f"line-height-{k}", v) for k, v in font["line-height"].items()]
    out += [(f"letter-spacing-{k}", v) for k, v in font["letter-spacing"].items()]
    for group in SCALE_GROUPS:
        out += [(f"{group}-{k}", rem(v) if group in REM_GROUPS else v) for k, v in public(tokens[group]).items()]
    out += themed_vars(tokens, "dark")
    return out


def rem(value):
    """A length of 3px or more in rem at a 16px root, so the console's desktop
    rem scale (web/src/density.css) moves spacing, sizes and radii with the
    type; hairlines (edges, rims, sheens under 3px) stay in px."""
    if isinstance(value, str) and re.fullmatch(r"[0-9.]+px", value) and float(value[:-2]) >= 3:
        return f"{float(value[:-2]) / 16:g}rem"
    return value


def themed_vars(tokens, theme):
    """Non-color tokens with one value per theme (the background field's opacities)."""
    out = []
    for name, values in public(tokens.get("themed", {})).items():
        if sorted(values) != sorted(THEMES):
            raise TokenError(f"themed token {name} needs exactly a dark and a light value")
        out.append((name, values[theme]))
    return out


def light_block(tokens):
    """The light theme: every color, and the themed tokens, under data-theme."""
    pairs = [(f"color-{k}", v) for k, v in colors(tokens, "light").items()] + themed_vars(tokens, "light")
    return ':root[data-theme="light"] {\n  color-scheme: light;\n' + declarations(pairs) + "}\n"


def declarations(pairs, indent="  "):
    return "".join(f"{indent}--{name}: {value};\n" for name, value in pairs)


def reduced_transparency(tokens, selector):
    body = declarations(public(tokens["reduced-transparency"]).items(), "    ")
    return f"@media (prefers-reduced-transparency: reduce) {{\n  {selector} {{\n{body}  }}\n}}\n"


def root_block(tokens):
    pairs = [(f"color-{k}", v) for k, v in colors(tokens, "dark").items()] + scale_vars(tokens)
    return ":root {\n  color-scheme: dark;\n" + declarations(pairs) + "}\n"


def render_console(tokens):
    font = tokens["font"]
    faces = ""
    for source in font["sources"]:
        faces += (
            "@font-face {\n"
            f'  font-family: "{source["family"]}";\n'
            "  font-style: normal;\n"
            "  font-display: swap;\n"
            f"  font-weight: {source['weight']};\n"
            f'  src: url("../node_modules/{source["package"]}/files/{source["console-file"]}")\n'
            '    format("woff2-variations");\n'
            f"  unicode-range: {font['console-unicode-range']};\n"
            "}\n"
        )
    return (
        HEADER.format(target="console: dark by default, light under data-theme; the latin font subsets are inlined as data URIs")
        + faces
        + root_block(tokens)
        + light_block(tokens)
        + reduced_transparency(tokens, ':root,\n  :root[data-theme="light"]')
    )


def render_site(tokens):
    imports = "".join(f'@import "{s["package"]}";\n' for s in tokens["font"]["sources"])
    return (
        HEADER.format(target="documentation site: dark by default, light under data-theme")
        + imports
        + root_block(tokens)
        + light_block(tokens)
        # The light block is more specific than :root, so the flat override
        # names it too; var() resolves per theme.
        + reduced_transparency(tokens, ':root,\n  :root[data-theme="light"]')
    )


# ---------------------------------------------------------------- docs tables


def swatch(value):
    return f"`{value}`"


def color_table(tokens, group):
    roles = public(tokens["color"]["roles"])
    dark, light = colors(tokens, "dark"), colors(tokens, "light")
    lines = ["| Token | Dark | Light | Use |", "|---|---|---|---|"]
    for name, role in roles.items():
        if role["group"] == group:
            shown = swatch(light[name]) if name in light else "console only"
            lines.append(f"| `--color-{name}` | {swatch(dark[name])} | {shown} | {role['use']} |")
    return lines


def chart_table(tokens):
    lines = ["| Palette | Token | Dark | Light | Where | Validated |", "|---|---|---|---|---|---|"]
    for palette, spec in public(tokens["color"].get("chart", {})).items():
        for token, name, key, values in chart_series(tokens):
            if name == palette:
                shown = swatch(values["light"]) if "light" in values else "console only"
                lines.append(f"| {spec['use']} | `--color-{token}` | {swatch(values['dark'])} | {shown} | `{spec['where']}` | {spec['validated']} |")
    return lines


def table(rows, head):
    return [f"| {' | '.join(head)} |", "|" + "---|" * len(head)] + [f"| {' | '.join(r)} |" for r in rows]


def doc_tables(tokens):
    font = tokens["font"]
    out = {f"color-{g}": color_table(tokens, g) for g in ("surface", "glass", "border", "text", "accent", "state", "brand")}
    out["color-chart"] = chart_table(tokens)
    out["color-alphas"] = table(
        [(f"`--color-{n}-a{a}`", f"`{n}` at alpha `0x{a}` ({round(int(a, 16) / 2.55)}%)") for n, al in public(tokens["color"]["alphas"]).items() for a in al],
        ("Token", "Value"),
    )
    out["font-family"] = table([(f"`--font-{k}`", f"`{v}`") for k, v in font["family"].items()], ("Token", "Stack"))
    out["font-source"] = table(
        [(s["family"], f"`{s['package']}`", s["weight"], f"`{s['console-file']}` (latin subset, inlined)", "every subset of the package") for s in font["sources"]],
        ("Family", "Package", "Weights", "Console", "Site"),
    )
    out["font-size"] = table([(f"`--font-size-{k}`", f"`{v}`", f"{float(v[:-3]) * 16:g}px") for k, v in font["size"].items()], ("Token", "Value", "At 16px root"))
    out["font-weight"] = table([(f"`--font-weight-{k}`", f"`{v}`") for k, v in font["weight"].items()], ("Token", "Value"))
    out["line-height"] = table(
        [(f"`--line-height-{k}`", f"`{v}`") for k, v in font["line-height"].items()] + [(f"`--letter-spacing-{k}`", f"`{v}`") for k, v in font["letter-spacing"].items()],
        ("Token", "Value"),
    )
    out["themed"] = table([(f"`--{k}`", f"`{v['dark']}`", f"`{v['light']}`") for k, v in public(tokens.get("themed", {})).items()], ("Token", "Dark", "Light"))
    for group in SCALE_GROUPS:
        out[group] = table([(f"`--{group}-{k}`", f"`{v}`") for k, v in public(tokens[group]).items()], ("Token", "Value"))
    out["reduced-transparency"] = table([(f"`--{k}`", f"`{v}`") for k, v in public(tokens["reduced-transparency"]).items()], ("Token", "Under reduced transparency"))
    out["contrast"] = table(
        [
            (f"`{p['fg']}` on `{p['bg']}`" + (f" (over `{p['over']}`)" if "over" in p else ""), theme, f"{value:.2f}:1", f"{p['min']:g}:1", ("pass" if value + 1e-9 >= p["min"] else f"exception: {p['exception']}") if ok else "**fail**", p["use"])
            for theme, p, value, ok in contrast_rows(tokens)
        ],
        ("Pair", "Theme", "Ratio", "Minimum", "Result", "Use"),
    )
    return out


MARKER = re.compile(r"(<!-- design-tokens:([a-z-]+) -->\n)(.*?)(<!-- /design-tokens:\2 -->)", re.S)
OPENING = re.compile(r"<!-- design-tokens:([a-z-]+) -->")
CLOSING = re.compile(r"<!-- /design-tokens:([a-z-]+) -->")


def fill_docs(text, tables, path):
    def replace(match):
        name = match.group(2)
        if name not in tables:
            raise TokenError(f"{path}: unknown token table {name}")
        return match.group(1) + "\n".join(tables[name]) + "\n" + match.group(4)
    return MARKER.sub(replace, text)


# ---------------------------------------------------------------- consumer checks


def defined_tokens(tokens):
    names = {f"color-{k}" for k in colors(tokens, "dark")}
    names |= {name for name, _ in scale_vars(tokens)}
    return names


def strip_comments(text):
    return re.sub(r"/\*.*?\*/", "", text, flags=re.S)


def blank(pattern, text, flags=0):
    """Replace each match with spaces but keep its newlines, so line numbers hold."""
    return re.sub(pattern, lambda m: re.sub(r"[^\n]", " ", m.group(0)), text, flags=flags)


# An inline SVG up to the quote that opened it (its attributes use the other quote).
SVG_DATA = re.compile(r"\"data:image/svg\+xml[^\"]*|'data:image/svg\+xml[^']*|`data:image/svg\+xml[^`]*|\(\s*data:image/svg\+xml[^)]*", re.I)
SVG_PAINT = re.compile(r"\b(?:fill|stroke|stop-color|flood-color|lighting-color|color)\s*[=:]\s*['\"]?([a-zA-Z]+)")


def svg_data_literals(text):
    """Colors inside inline SVG data URIs (`%23` is an escaped `#`), which the
    string blanking below would otherwise hide."""
    found = []
    for match in SVG_DATA.finditer(text):
        number = text.count("\n", 0, match.start()) + 1
        svg = match.group(0).replace("%23", "#").replace("%28", "(").replace("%29", ")")
        found += [(number, literal) for literal in HEX.findall(svg) + COLOR_FUNCTION.findall(svg)]
        found += [(number, word) for word in SVG_PAINT.findall(svg) if word.lower() in NAMED_COLORS]
    return found


def css_literals(text):
    """(line, literal) for every color literal in a stylesheet's declarations."""
    found = svg_data_literals(text)
    text = blank(r"/\*.*?\*/|\"[^\"\n]*\"|'[^'\n]*'", text, re.S)
    # url(#fragment) names an SVG element, not a color.
    text = blank(r"url\([^)]*\)", text)
    # Only declaration values (which Prettier may wrap over several lines)
    # count, never selectors (`#add-row`, `.badge.gold`): a chunk that ends in
    # "{" is a selector. A var() fallback is still a value.
    for match in re.finditer(r"[^;{}]*[;{}]", text):
        chunk = match.group(0)
        if chunk.endswith("{") or ":" not in chunk:
            continue
        colon = chunk.index(":")
        prop = chunk[:colon].strip()
        value = chunk[colon + 1:]
        start = match.start() + colon + 1
        for literal in list(HEX.finditer(value)) + list(COLOR_FUNCTION.finditer(value)):
            found.append((text.count("\n", 0, start + literal.start()) + 1, literal.group(0)))
        if not COLOR_PROPERTY.match(prop):
            continue
        value = re.sub(r"var\(--[a-z0-9-]+", lambda m: " " * len(m.group(0)), value)
        for word in re.finditer(r"[a-zA-Z]+", value):
            if word.group(0).lower() in NAMED_COLORS:
                found.append((text.count("\n", 0, start + word.start()) + 1, word.group(0)))
    return sorted(found)


# In components: a hex anywhere (strings, SVG attributes, style objects, a
# var() fallback), a color function, or a named color given to a color-bearing
# style key (`fill: "red"`) or SVG/canvas attribute (`stroke="red"`). JSX
# `color=` is left out: components use it as a variant prop.
# `color(` only with a color space, so a JavaScript function called color() is not one.
SCRIPT_FUNCTION = re.compile(
    r"\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch)\(|\bcolor\(\s*(?:srgb|srgb-linear|display-p3|a98-rgb|prophoto-rgb|rec2020|xyz|xyz-d50|xyz-d65)\b",
    re.I,
)
# Places in a component where a string is a paint: a style key (quoted or
# not, the whole rest of the line, so `ok ? "green" : "red"` counts), an SVG or
# canvas paint attribute, `el.style.x =`, setAttribute/setProperty, and CSS
# written inside a string (`style="color: red"`, a template stylesheet).
STYLE_KEYS = r"(?:fill|stroke|color|stopColor|floodColor|lightingColor|background\w*|border\w*|outline\w*|boxShadow|textShadow|caretColor|accentColor|textDecoration\w*|columnRule\w*|fillStyle|strokeStyle|shadowColor)"
SCRIPT_PAINT = re.compile(
    r"(?:[\"']?\b%s[\"']?\s*:|\b(?:fill|stroke|stopColor|floodColor|lightingColor)\s*=|\.style\.\w+\s*=|\.(?:fillStyle|strokeStyle|shadowColor)\s*=|setAttribute\(\s*[\"'](?:fill|stroke|color|stop-color|style)[\"']\s*,|setProperty\()(.*)"
    % STYLE_KEYS
)
STRING = re.compile(r"\"(?:[^\"\\\n]|\\.)*\"|'(?:[^'\\\n]|\\.)*'|`[^`]*`")
CSS_IN_STRING = re.compile(r"\b(?:[a-z-]*color|background[a-z-]*|border[a-z-]*|outline[a-z-]*|[a-z-]*shadow|fill|stroke)\s*:\s*([^;\"'`}]*)", re.I)


def named_in(text):
    return [w for w in re.findall(r"[a-zA-Z]+", re.sub(r"var\(--[a-z0-9-]+", " ", text)) if w.lower() in NAMED_COLORS]


def script_literals(text):
    found = []
    for number, line in enumerate(text.splitlines(), 1):
        for literal in HEX.findall(line) + SCRIPT_FUNCTION.findall(line):
            found.append((number, literal))
        words = []
        for match in SCRIPT_PAINT.finditer(line):
            for string in STRING.findall(match.group(1)):
                words += named_in(string[1:-1])
        for string in STRING.findall(line):
            body = string[1:-1]
            for css in CSS_IN_STRING.findall(body):
                words += named_in(css)
            if "color-mix(" in body:
                words += named_in(body.split("color-mix(", 1)[1])
        found += [(number, word) for word in dict.fromkeys(words)]
    # Multi-line template strings (a stylesheet in a component).
    for string in re.finditer(r"`[^`]*\n[^`]*`", text):
        number = text.count("\n", 0, string.start()) + 1
        found += [(number, w) for css in CSS_IN_STRING.findall(string.group(0)) for w in named_in(css)]
    found += svg_data_literals(text)
    return found


def console_literal_errors(root, tokens):
    """Every console color must come from a token: no literal in any
    console stylesheet or component outside the generated tokens.css."""
    errors = []
    dark = colors(tokens, "dark")
    skip = {(root / p).resolve() for p in (CONSOLE_CSS,) + CONSUMERS}
    seen = {(path, literal): 0 for path, entries in LITERAL_ALLOWLIST.items() for literal in entries}
    for pattern in CONSOLE_SOURCES:
        for path in sorted(root.glob(pattern)):
            if path.resolve() in skip:
                continue
            rel = path.relative_to(root).as_posix()
            text = path.read_text(encoding="utf-8")
            found = css_literals(text) if path.suffix == ".css" else script_literals(text)
            allowed = LITERAL_ALLOWLIST.get(rel, {})
            for number, literal in found:
                key = literal.lower()
                if key in allowed:
                    seen[(rel, key)] += 1
                    continue
                errors.append(f"{rel}:{number}: color literal {literal}; use a token from {SOURCE}")
    for (rel, literal), count in sorted(seen.items()):
        expected = LITERAL_ALLOWLIST[rel][literal][0]
        if count == 0:
            errors.append(f"{rel}: allowed color literal {literal} no longer occurs; remove it from LITERAL_ALLOWLIST")
        elif count != expected:
            errors.append(f"{rel}: allowed color literal {literal} occurs {count} times, LITERAL_ALLOWLIST allows {expected}; use a token for the new use")
    # The branding ink is one value in three places: the server rule, the
    # editor's contrast preview and the token the console paints with.
    ink = dark.get("on-brand-accent", "")[:7]
    go_path, go_rule = BRANDING_INK
    server = go_rule.search((root / go_path).read_text(encoding="utf-8")) if (root / go_path).exists() else None
    preview = BRANDING_INK_TS.search((root / "web/src/branding.ts").read_text(encoding="utf-8"))
    if not server or not preview or not ink or {server.group(1).lower(), preview.group(1).lower()} != {ink}:
        errors.append(
            f"branding ink must be the same in {go_path} (brandingInk), web/src/branding.ts (ink) and --color-on-brand-accent: "
            f"{server.group(1) if server else None}, {preview.group(1) if preview else None}, {ink or None}"
        )
    return errors


def site_reader_errors(root, tokens):
    """The site has a light theme; a console-only token would keep its dark value there."""
    errors = []
    dark_only = console_only_tokens(tokens)
    for pattern in SITE_READERS:
        for path in sorted(root.glob(pattern)):
            if path.resolve() == (root / SITE_CSS).resolve():
                continue
            text = strip_comments(path.read_text(encoding="utf-8"))
            for name in sorted(set(re.findall(r"var\(--color-([a-z0-9-]+)", text)) & dark_only):
                errors.append(f"{path.relative_to(root)}: var(--color-{name}) is console-only (no light value)")
    return errors


def consumer_errors(root, tokens):
    errors = []
    for path in CONSUMERS:
        for number, literal in css_literals((root / path).read_text(encoding="utf-8")):
            errors.append(f"{path}:{number}: color literal {literal}; use a token from {SOURCE}")
    known = defined_tokens(tokens)
    prefix = re.compile(r"var\(--((?:%s)-[a-z0-9-]+)" % "|".join(TOKEN_PREFIXES))
    # Tokens built from other tokens (shadows, the flat override) must name
    # existing ones too: an undefined var() makes the whole value invalid.
    composed = scale_vars(tokens) + [(f"reduced-transparency {k}", v) for k, v in public(tokens["reduced-transparency"]).items()]
    for name, value in composed:
        for ref in sorted(set(prefix.findall(value)) - known):
            errors.append(f"{SOURCE}: --{name} uses var(--{ref}), which is not a design token")
    for pattern in TOKEN_READERS:
        for path in sorted(root.glob(pattern)):
            if path.resolve() in {(root / CONSOLE_CSS).resolve(), (root / SITE_CSS).resolve()}:
                continue
            text = strip_comments(path.read_text(encoding="utf-8"))
            local = set(re.findall(r"--([a-z0-9-]+)\s*:", text))
            for name in sorted(set(prefix.findall(text)) - known - local):
                errors.append(f"{path.relative_to(root)}: var(--{name}) is not a design token")
    return errors


def wiring_errors(root, tokens):
    errors = []
    main = (root / "web/src/main.tsx").read_text(encoding="utf-8")
    imports = re.findall(r'^import "\./([^"]+\.css)";', main, re.M)
    if "tokens.css" not in imports or "theme.css" not in imports or imports.index("tokens.css") > imports.index("theme.css") or imports[-1] != "theme.css":
        errors.append('web/src/main.tsx: import "./tokens.css" before "./theme.css", and keep theme.css last')
    astro = (root / "docs-site/astro.config.mjs").read_text(encoding="utf-8")
    css = re.search(r"customCss:\s*\[([^\]]*)\]", astro)
    if not css or not re.match(r'\s*"\./src/styles/tokens\.css"', css.group(1)):
        errors.append('docs-site/astro.config.mjs: customCss must start with "./src/styles/tokens.css"')
    # The same font release in both builds, or "the same family" means two files.
    pins = {}
    for manifest in ("web/package.json", "docs-site/package.json"):
        deps = json.loads((root / manifest).read_text(encoding="utf-8")).get("dependencies", {})
        for source in tokens["font"]["sources"]:
            pins.setdefault(source["package"], {})[manifest] = deps.get(source["package"])
    for package, found in pins.items():
        if len(set(found.values())) != 1 or None in found.values():
            errors.append(f"font package {package} must be pinned to the same version in both builds: {found}")
    # The static m7 files carry literal colors (an SVG file cannot read CSS):
    # the three gradient stops and the eye ink, each once, from the brand roles.
    # web/tests/m7.test.mjs checks that their shape is the engine's rest pose.
    dark = colors(tokens, "dark")
    expected = sorted(dark[n][:7] for n in ("brand-light", "brand-strong", "brand-blue", "brand-eyes"))
    marks = ("docs/images/brand/logo.svg", "docs/images/brand/logo-animated.svg", "docs-site/public/favicon.svg")
    for path in marks:
        found = sorted(HEX.findall((root / path).read_text(encoding="utf-8").lower()))
        if found != expected:
            errors.append(f"{path}: colors {found} must be --color-brand-light, --color-brand-strong, --color-brand-blue and --color-brand-eyes {expected}")
    # The site favicon is the static logo, byte for byte.
    if (root / marks[2]).read_bytes() != (root / marks[0]).read_bytes():
        errors.append(f"{marks[2]} must be a copy of {marks[0]}")
    return errors


def shared_block_errors(root):
    """The console and the site must declare the very same :root tokens."""
    blocks = []
    for path in (CONSOLE_CSS, SITE_CSS):
        text = (root / path).read_text(encoding="utf-8")
        match = re.search(r"^:root \{\n.*?^\}\n", text, re.S | re.M)
        blocks.append(match.group(0) if match else None)
    if blocks[0] is None or blocks[0] != blocks[1]:
        return [f"{CONSOLE_CSS} and {SITE_CSS} do not declare the same :root tokens"]
    return []


# ---------------------------------------------------------------- commands


def outputs(root, tokens):
    files = {CONSOLE_CSS: render_console(tokens), SITE_CSS: render_site(tokens)}
    tables = doc_tables(tokens)
    for path in sorted((root / DOCS_DIR).glob("*.md")):
        text = path.read_text(encoding="utf-8")
        files[path.relative_to(root)] = fill_docs(text, tables, path.relative_to(root))
    # The console page's browser-chrome color cannot read CSS; it is written
    # from --color-bg of the default theme (light), the one index.html
    # paints before the script runs, so a background change reaches it too.
    page, rule = THEME_COLOR
    html = (root / page).read_text(encoding="utf-8")
    if not rule.search(html):
        raise TokenError(f"{page}: <meta name=\"theme-color\"> not found")
    bg = colors(tokens, "light")["bg"][:7]
    files[page] = rule.sub(lambda m: m.group(0).replace(m.group(1), bg), html, count=1)
    return files


def docs_marker_errors(root, tokens):
    """Every table is published somewhere, and every marker is closed: a lost
    closing marker would otherwise freeze a table without failing."""
    errors, seen = [], set()
    for path in sorted((root / DOCS_DIR).glob("*.md")):
        text = path.read_text(encoding="utf-8")
        pairs = [m.group(2) for m in MARKER.finditer(text)]
        if sorted(pairs) != sorted(OPENING.findall(text)) or sorted(pairs) != sorted(CLOSING.findall(text)):
            errors.append(f"{path.relative_to(root)}: a design-tokens marker is not paired")
        seen.update(pairs)
    for name in sorted(set(doc_tables(tokens)) - seen):
        errors.append(f"{DOCS_DIR}: token table {name} is not published on any page")
    return errors


def check(root=ROOT):
    errors = []
    try:
        tokens = load(root)
        for path, text in outputs(root, tokens).items():
            current = (root / path).read_text(encoding="utf-8") if (root / path).exists() else None
            if current != text:
                errors.append(f"{path} is stale; run python3 scripts/design-tokens.py write")
        for theme, pair, value, ok in contrast_rows(tokens):
            if not ok:
                errors.append(f"contrast {pair['fg']} on {pair['bg']} ({theme}) is {value:.2f}:1, below {pair['min']:g}:1 ({pair['use']})")
        errors += docs_marker_errors(root, tokens)
        errors += consumer_errors(root, tokens)
        errors += console_literal_errors(root, tokens)
        errors += site_reader_errors(root, tokens)
        errors += wiring_errors(root, tokens)
        errors += shared_block_errors(root)
    except (TokenError, KeyError, OSError, json.JSONDecodeError) as exc:
        errors.append(f"design tokens: {exc!r}")
    return errors


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("command", choices=("write", "check", "contrast"))
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    root = args.root
    if args.command == "write":
        for path, text in outputs(root, load(root)).items():
            target = root / path
            if not target.exists() or target.read_text(encoding="utf-8") != text:
                target.write_text(text, encoding="utf-8")
                print(f"wrote {path}")
        return 0
    if args.command == "contrast":
        rows = contrast_rows(load(root))
        for theme, pair, value, ok in rows:
            mark = "FAIL" if not ok else "ok  " if value + 1e-9 >= pair["min"] else "EXC "
            print(f"{mark} {theme:5} {value:5.2f}:1 >= {pair['min']:g}  {pair['fg']} on {pair['bg']}  ({pair['use']})")
        return 0 if all(ok for *_, ok in rows) else 1
    errors = check(root)
    for error in errors:
        print(error, file=sys.stderr)
    if not errors:
        print("design tokens: generated CSS and docs current, contrast pairs pass, consumers read the tokens, no console color literal")
    return 1 if errors else 0


def _self_test():
    import contextlib
    import io
    import json
    from pathlib import Path
    import shutil
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    tokens_module = sys.modules[__name__]

    COPIED = (
        "design-tokens/tokens.json",
        "web/src/*.css",
        "web/src/*.tsx",
        "web/src/*.ts",
        "web/src/m7/*.ts",
        "internal/config/branding.go",
        "web/index.html",
        "web/package.json",
        "docs-site/src/styles/*.css",
        "docs-site/src/components/*.astro",
        "docs-site/astro.config.mjs",
        "docs-site/package.json",
        "docs-site/public/favicon.svg",
        "docs/images/brand/*.svg",
        "docs/design-system/*.md",
    )

    class Checkout:
        """A private copy of every file the check reads, so a test can break one."""

        def __enter__(self):
            self.dir = tempfile.TemporaryDirectory(prefix="design-tokens-")
            self.root = Path(self.dir.name)
            for pattern in COPIED:
                for source in ROOT.glob(pattern):
                    target = self.root / source.relative_to(ROOT)
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(source, target)
            return self

        def __exit__(self, *exc):
            self.dir.cleanup()

        def edit(self, path, old, new):
            file = self.root / path
            text = file.read_text(encoding="utf-8")
            if old not in text:
                raise AssertionError(f"{old!r} not in {path}")
            file.write_text(text.replace(old, new, 1), encoding="utf-8")

        def tokens(self, change):
            file = self.root / "design-tokens/tokens.json"
            data = json.loads(file.read_text(encoding="utf-8"))
            change(data)
            file.write_text(json.dumps(data, indent=2), encoding="utf-8")

        def write(self):
            with contextlib.redirect_stdout(io.StringIO()):
                tokens_module.main(["write", "--root", str(self.root)])

        def errors(self):
            return "\n".join(tokens_module.check(self.root))

    class CheckFailsOnEachDefect(unittest.TestCase):

        def test_repository_is_current(self):
            self.assertEqual(tokens_module.check(ROOT), [])

        def test_contrast_failure_is_reported(self):
            with Checkout() as c:
                c.tokens(lambda d: d["color"]["roles"]["text-faint"].update(light="#9fb0b8"))
                c.write()
                self.assertIn("contrast text-faint on bg (light)", c.errors())

    suite = unittest.TestSuite([
        CheckFailsOnEachDefect('test_contrast_failure_is_reported'),
        CheckFailsOnEachDefect('test_repository_is_current'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
