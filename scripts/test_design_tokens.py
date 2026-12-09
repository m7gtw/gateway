#!/usr/bin/env python3
"""Regression tests for scripts/design-tokens.py: each check must fail on its defect."""

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import shutil
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SPEC = importlib.util.spec_from_file_location("design_tokens", ROOT / "scripts" / "design-tokens.py")
tokens_module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(tokens_module)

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


class ContrastMath(unittest.TestCase):
    def test_known_ratios(self):
        self.assertAlmostEqual(tokens_module.ratio((255, 255, 255), (0, 0, 0)), 21.0, places=6)
        # #767676 on white is the classic 4.54:1 boundary sample.
        self.assertAlmostEqual(tokens_module.ratio((0x76, 0x76, 0x76), (255, 255, 255)), 4.54, places=2)

    def test_translucent_colors_are_composited(self):
        self.assertEqual(tokens_module.composite("#ffffff80", (0, 0, 0)), (128, 128, 128))
        self.assertEqual(tokens_module.composite("#123456", (0, 0, 0)), (0x12, 0x34, 0x56))

    def test_references_and_alphas_resolve(self):
        roles = {"a": {"dark": "#102030"}, "b": {"dark": "{a}"}, "c": {"dark": "{b}/66"}}
        self.assertEqual(tokens_module.resolve(roles, "c", "dark"), "#10203066")
        with self.assertRaises(tokens_module.TokenError):
            tokens_module.resolve({"x": {"dark": "{x}"}}, "x", "dark")
        with self.assertRaises(tokens_module.TokenError):
            tokens_module.resolve(roles, "missing", "dark")


class CheckFailsOnEachDefect(unittest.TestCase):
    def test_repository_is_current(self):
        self.assertEqual(tokens_module.check(ROOT), [])

    def test_render_is_deterministic_and_shares_the_root_block(self):
        data = tokens_module.load(ROOT)
        console, site = tokens_module.render_console(data), tokens_module.render_site(data)
        self.assertEqual(console, tokens_module.render_console(data))
        block = tokens_module.root_block(data)
        self.assertIn(block, console)
        self.assertIn(block, site)
        # Both products carry the light theme: the same block, under
        # the same selector the documentation site's theme switch sets.
        light = tokens_module.light_block(data)
        self.assertIn(light, site)
        self.assertIn(light, console)
        self.assertIn("--opacity-ribbon: 0.25;", light)
        self.assertNotIn("@import", console)
        self.assertNotIn("http", console.split("*/", 1)[1])

    def test_changed_token_without_write_is_stale(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["roles"]["bg"].update(dark="#081119"))
            errors = c.errors()
            self.assertIn("web/src/tokens.css is stale", errors)
            self.assertIn("docs-site/src/styles/tokens.css is stale", errors)
            self.assertIn("docs/design-system/color.md is stale", errors)
            c.write()
            self.assertEqual(c.errors(), "")

    def test_one_value_reaches_both_products(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["roles"]["primary"].update(dark="#70e4f2"))
            c.write()
            for path in ("web/src/tokens.css", "docs-site/src/styles/tokens.css"):
                text = (c.root / path).read_text(encoding="utf-8")
                self.assertIn("--color-primary: #70e4f2;", text)
                self.assertIn("--color-primary-a26: #70e4f226;", text)

    def test_contrast_failure_is_reported(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["roles"]["text-faint"].update(light="#9fb0b8"))
            c.write()
            self.assertIn("contrast text-faint on bg (light)", c.errors())

    def test_exception_requires_a_reason(self):
        with Checkout() as c:
            def drop(d):
                for pair in d["contrast"]:
                    pair.pop("exception", None)
            c.tokens(drop)
            c.write()
            self.assertIn("contrast brand-strong on bg (light)", c.errors())

    def test_exception_only_for_graphics(self):
        with Checkout() as c:
            def abuse(d):
                d["color"]["roles"]["text-faint"]["light"] = "#c0c8cc"
                for pair in d["contrast"]:
                    if pair["fg"] == "text-faint" and pair["bg"] == "bg":
                        pair["exception"] = "x"
            c.tokens(abuse)
            self.assertIn('only a "kind": "graphic" pair may carry an exception', c.errors())

    def test_alpha_variant_cannot_shadow_a_role(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["roles"].update({"primary-a12": {"dark": "#000000", "light": "#000000", "group": "accent", "use": "x"}}))
            self.assertIn("collides with a role", c.errors())

    def test_deleted_or_unclosed_docs_table(self):
        with Checkout() as c:
            text = (c.root / "docs/design-system/color.md").read_text(encoding="utf-8")
            start = text.index("<!-- design-tokens:contrast -->")
            end = text.index("<!-- /design-tokens:contrast -->") + len("<!-- /design-tokens:contrast -->")
            (c.root / "docs/design-system/color.md").write_text(text[:start] + text[end:], encoding="utf-8")
            self.assertIn("token table contrast is not published", c.errors())
        with Checkout() as c:
            c.edit("docs/design-system/color.md", "<!-- /design-tokens:color-text -->", "")
            self.assertIn("color.md: a design-tokens marker is not paired", c.errors())

    def test_color_functions_and_names_in_a_consumer_layer(self):
        for literal in ("rgb(138 155 167)", "hsl(0 100% 50%)", "white"):
            with Checkout() as c:
                c.edit("web/src/theme.css", "color: var(--color-text-faint);", f"color: {literal};")
                self.assertIn("web/src/theme.css", c.errors(), literal)

    def test_named_color_on_a_wrapped_line_or_in_a_fallback(self):
        with Checkout() as c:
            c.edit("web/src/theme.css", "    var(--color-field-cyan),", "    white,")
            self.assertIn("color literal white", c.errors())
        with Checkout() as c:
            c.edit("web/src/theme.css", "color: var(--color-text-faint);", "color: var(--color-text-faint, white);")
            self.assertIn("color literal white", c.errors())
        with Checkout() as c:
            # Words in strings and color-named classes in selectors are not colors.
            c.edit("web/src/theme.css", ".eyebrow,\n", ".eyebrow,\n.badge.gold:not(.red),\n")
            c.edit("web/src/theme.css", "color: var(--color-text-faint);", 'color: var(--color-text-faint);\n  content: "Gold tier";')
            self.assertNotIn("color literal", c.errors())

    def test_one_recolored_eye_is_caught(self):
        with Checkout() as c:
            c.edit("docs-site/public/favicon.svg", "#07222a", "#00ff00")
            self.assertIn("docs-site/public/favicon.svg: colors", c.errors())
        with Checkout() as c:
            # A favicon that is no longer the static logo is caught even with the right colors.
            c.edit("docs-site/public/favicon.svg", 'stroke-width="6.4"', 'stroke-width="6.5"')
            self.assertIn("docs-site/public/favicon.svg must be a copy of docs/images/brand/logo.svg", c.errors())

    def test_color_literal_in_a_consumer_layer(self):
        with Checkout() as c:
            c.edit("web/src/theme.css", "color: var(--color-text-faint);", "color: #8a9ba7;")
            self.assertIn("web/src/theme.css", c.errors())
            self.assertIn("color literal #8a9ba7", c.errors())

    def test_undefined_token_in_a_stylesheet(self):
        with Checkout() as c:
            c.edit("docs-site/src/styles/m7gtw-theme.css", "var(--color-line-contrast)", "var(--color-line-contrst)")
            self.assertIn("var(--color-line-contrst) is not a design token", c.errors())

    def test_undefined_token_inside_a_composed_token(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["alphas"]["primary"].remove("4d"))
            c.write()
            self.assertIn("--shadow-focus uses var(--color-primary-a4d)", c.errors())

    def test_wiring_and_font_pins(self):
        with Checkout() as c:
            c.edit("web/src/main.tsx", 'import "./tokens.css";\n', "")
            c.edit("docs-site/astro.config.mjs", '"./src/styles/tokens.css", ', "")
            c.edit("docs-site/package.json", '"@fontsource-variable/manrope": "5.3.0"', '"@fontsource-variable/manrope": "5.3.1"')
            errors = c.errors()
            self.assertIn("web/src/main.tsx", errors)
            self.assertIn("customCss must start", errors)
            self.assertIn("@fontsource-variable/manrope must be pinned", errors)

    def test_brand_marks_follow_the_brand_roles(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["roles"]["brand-eyes"].update(dark="#08232b", light="#08232b"))
            c.write()
            errors = c.errors()
            for path in ("docs/images/brand/logo.svg", "docs/images/brand/logo-animated.svg", "docs-site/public/favicon.svg"):
                self.assertIn(path, errors)

    def test_diverging_root_blocks(self):
        with Checkout() as c:
            c.edit("docs-site/src/styles/tokens.css", "--blur-glass: 12px;", "--blur-glass: 20px;")
            self.assertIn("do not declare the same :root tokens", c.errors())


class ConsoleColorLiterals(unittest.TestCase):
    """No color literal anywhere in the console outside the token source."""

    STYLE = "background: var(--color-surface-strong);"

    def test_any_literal_in_a_component_stylesheet(self):
        for literal in ("#2a3e4c", "#fff", "#2a3e4c80", "rgb(42 62 76)", "rgba(42, 62, 76, 0.5)", "hsl(205 29% 23%)", "oklch(0.35 0.03 230)", "slategray", "White"):
            with Checkout() as c:
                c.edit("web/src/style.css", self.STYLE, f"background: {literal};")
                self.assertIn("web/src/style.css:", c.errors(), literal)
                self.assertIn(f"color literal {literal.split('(')[0]}", c.errors(), literal)

    def test_literal_as_a_var_fallback_or_in_a_gradient(self):
        for value in ("var(--panel, #172033)", "linear-gradient(90deg, var(--color-primary), #5966dc)"):
            with Checkout() as c:
                c.edit("web/src/style.css", self.STYLE, f"background: {value};")
                self.assertIn("web/src/style.css:", c.errors(), value)

    def test_selectors_strings_and_keywords_are_not_colors(self):
        with Checkout() as c:
            c.edit(
                "web/src/style.css",
                self.STYLE,
                'background: transparent;\n  border-color: currentColor;\n  content: "#fff red";\n  font-family: Gold, Tan;\n  grid-area: green;\n  clip-path: url(#bad);',
            )
            c.edit("web/src/style.css", ".primary {", "#add-row .badge.red .gold,\n.primary {")
            self.assertEqual(c.errors(), "")

    def test_svg_data_uri_and_system_colors(self):
        for value in (
            "url(\"data:image/svg+xml,%3Csvg stroke='%239aa7c2'%3E%3C/svg%3E\")",
            "url(\"data:image/svg+xml,%3Csvg fill='white'%3E%3C/svg%3E\")",
            "Canvas",
        ):
            with Checkout() as c:
                c.edit("web/src/style.css", self.STYLE, f"background: {value};")
                self.assertIn("web/src/style.css:", c.errors(), value)

    def test_literal_in_a_component(self):
        cases = (
            ('stroke="var(--color-line)"', 'stroke="#7d8ba3"'),
            ('stroke="var(--color-line)"', 'stroke="var(--grid, #7d8ba3)"'),
            ('stroke="var(--color-line)"', 'stroke="rgb(125 139 163)"'),
            ('stroke="var(--color-line)"', 'stroke="gray"'),
            ('stroke="var(--color-line)"', 'style={{ stroke: "silver" }}'),
            ('stroke="var(--color-line)"', 'style={{ border: "1px solid red" }}'),
            ('stroke="var(--color-line)"', 'style={{ boxShadow: "0 0 0 2px white" }}'),
            ('stroke="var(--color-line)"', 'style={{ color: selected ? "green" : "var(--color-text)" }}'),
            ('stroke="var(--color-line)"', 'style={{ "color": "red" }}'),
            ('stroke="var(--color-line)"', 'style={{ background: "color-mix(in srgb, var(--color-primary), white)" }}'),
            ('stroke="var(--color-line)"', 'style={{ color: "color(display-p3 1 0 0)" }}'),
            ('stroke="var(--color-line)"', 'data-x={String(ref.current?.setAttribute("fill", "red"))}'),
            ('stroke="var(--color-line)"', 'data-x={`a{color: red}`}'),
        )
        for old, new in cases:
            with Checkout() as c:
                c.edit("web/src/AnalyticsChart.tsx", old, new)
                self.assertIn("web/src/AnalyticsChart.tsx:", c.errors(), new)

    def test_variant_props_named_like_colors_are_allowed(self):
        with Checkout() as c:
            # Metric takes color="violet" as a variant class, not as a paint;
            # a JavaScript function named color() is not a color function.
            c.edit("web/src/AnalyticsChart.tsx", 'stroke="var(--color-line)"', 'stroke="var(--color-line)"\n                color="violet"\n                data-color={color(1)}')
            self.assertEqual(c.errors(), "")

    def test_style_assignment_in_code(self):
        with Checkout() as c:
            c.edit("web/src/branding.ts", "  const root = document.documentElement;", '  const root = document.documentElement;\n  root.style.color = "red";')
            self.assertIn("web/src/branding.ts:", c.errors())

    def test_theme_color_follows_the_page_background(self):
        with Checkout() as c:
            c.edit("web/index.html", 'content="#e3ecf1"', 'content="#0a1220"')
            self.assertIn("web/index.html is stale", c.errors())

    def test_undefined_token_in_a_component(self):
        with Checkout() as c:
            c.edit("web/src/AnalyticsChart.tsx", "var(--color-chart-usage-1)", "var(--color-chart-usage-9)")
            self.assertIn("var(--color-chart-usage-9) is not a design token", c.errors())

    def test_allowlist_is_exact_and_cannot_go_stale(self):
        with Checkout() as c:
            # The allowed literal in another file is still refused.
            c.edit("web/src/AnalyticsChart.tsx", 'stroke="var(--color-line)"', 'stroke="#9ca8ff"')
            self.assertIn("web/src/AnalyticsChart.tsx:", c.errors())
        with Checkout() as c:
            text = (c.root / "web/src/endpointCatalog.ts").read_text(encoding="utf-8")
            (c.root / "web/src/endpointCatalog.ts").write_text(text.replace('"#9ca8ff"', '"#abcdef"'), encoding="utf-8")
            errors = c.errors()
            self.assertIn("web/src/endpointCatalog.ts: allowed color literal #9ca8ff no longer occurs", errors)
            self.assertIn("color literal #abcdef", errors)
        with Checkout() as c:
            # A second use of an allowed value in the same file is a new paint.
            c.edit("web/src/branding.ts", "  const root = document.documentElement;", '  const root = document.documentElement;\n  const shade = "#101529";')
            self.assertIn("web/src/branding.ts: allowed color literal #101529 occurs 2 times", c.errors())

    def test_m7_engine_carries_no_color(self):
        # The live m7 reads the brand tokens; a fallback color in the engine is a literal.
        with Checkout() as c:
            c.edit("web/src/m7/renderer.ts", '"var(--color-brand-light)"', '"var(--color-brand-light, #8aeef8)"')
            self.assertIn("web/src/m7/renderer.ts:", c.errors())
            self.assertIn("color literal #8aeef8", c.errors())
        with Checkout() as c:
            c.edit("web/src/m7/renderer.ts", '"var(--color-brand-eyes)"', '"var(--color-brand-eye)"')
            self.assertIn("web/src/m7/renderer.ts: var(--color-brand-eye) is not a design token", c.errors())

    def test_branding_ink_has_one_value(self):
        for path, old, new in (
            ("internal/config/branding.go", 'brandingInk = "#101529"', 'brandingInk = "#101528"'),
            ("web/src/branding.ts", 'const ink = "#101529";', 'const ink = "#101528";'),
        ):
            with Checkout() as c:
                c.edit(path, old, new)
                self.assertIn("branding ink must be the same", c.errors(), path)
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["roles"]["on-brand-accent"].update(dark="#101528"))
            c.write()
            self.assertIn("branding ink must be the same", c.errors())


def dark_only_role(data):
    """A role with no light value: the shape the check must keep out of the light theme."""
    data["color"]["roles"]["probe-dark-only"] = {"dark": "#7a1d24", "group": "state", "use": "x"}


class ConsoleOnlyRolesAndCharts(unittest.TestCase):
    def test_every_role_and_chart_series_has_both_themes(self):
        # The console has a light theme: no role and no chart series is dark-only.
        data = tokens_module.load(ROOT)
        self.assertEqual(tokens_module.console_only_tokens(data), set())
        for token, _, _, values in tokens_module.chart_series(data):
            self.assertEqual(sorted(values), ["dark", "light"], token)

    def test_console_only_role_stays_out_of_the_light_theme(self):
        data = tokens_module.load(ROOT)
        dark_only_role(data)
        data["contrast"].append({"fg": "text", "bg": "probe-dark-only", "min": 4.5, "use": "x"})
        self.assertNotIn("probe-dark-only", tokens_module.colors(data, "light"))
        self.assertIn("probe-dark-only", tokens_module.colors(data, "dark"))
        site = tokens_module.render_site(data).split(':root[data-theme="light"]', 1)[1]
        self.assertNotIn("--color-probe-dark-only:", site)
        themes = {theme for theme, pair, *_ in tokens_module.contrast_rows(data) if pair["bg"] == "probe-dark-only"}
        self.assertEqual(themes, {"dark"})

    def test_site_cannot_read_a_console_only_role(self):
        with Checkout() as c:
            c.tokens(dark_only_role)
            c.write()
            c.edit("docs-site/src/styles/m7gtw-theme.css", "var(--color-accent-low)", "var(--color-probe-dark-only)")
            self.assertIn("var(--color-probe-dark-only) is console-only", c.errors())

    def test_light_pair_on_a_console_only_role_fails(self):
        with Checkout() as c:
            c.tokens(dark_only_role)
            c.tokens(lambda d: d["contrast"].append({"fg": "text", "bg": "probe-dark-only", "min": 4.5, "themes": ["light"], "use": "x"}))
            self.assertIn("probe-dark-only has no light value", c.errors())

    def test_reference_to_a_console_only_role_needs_a_light_value(self):
        with Checkout() as c:
            c.tokens(dark_only_role)
            c.tokens(lambda d: d["color"]["roles"]["accent-low"].update(light="{probe-dark-only}"))
            self.assertIn("has no light value", c.errors())

    def test_themed_token_needs_both_themes(self):
        with Checkout() as c:
            c.tokens(lambda d: d["themed"]["opacity-blob"].pop("light"))
            self.assertIn("themed token opacity-blob needs exactly a dark and a light value", c.errors())

    def test_chart_values_are_fixed_literals_and_reach_the_console(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["chart"]["usage"]["series"].update({"1": {"dark": "{primary}", "light": "#5c51b5"}}))
            self.assertIn("color must be #rrggbb", c.errors())
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["chart"]["usage"]["series"].update({"1": {"dark": "#9a94fe", "light": "#5c51b6"}}))
            c.write()
            css = (c.root / "web/src/tokens.css").read_text(encoding="utf-8")
            self.assertIn("--color-chart-usage-1: #9a94fe;", css)
            # The light value reaches the console too.
            self.assertIn("--color-chart-usage-1: #5c51b6;", css.split(':root[data-theme="light"]', 1)[1])

    def test_chart_series_below_three_to_one_fails(self):
        with Checkout() as c:
            c.tokens(lambda d: d["color"]["chart"]["usage"]["series"].update({"1": {"dark": "#1a2430", "light": "#5c51b5"}}))
            c.write()
            self.assertIn("contrast chart-usage-1 on glass (dark)", c.errors())


if __name__ == "__main__":
    unittest.main()
