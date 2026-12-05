import { useEffect, useState } from "react";

// The console has two themes and comes up light when nothing is chosen
//; dark and "follow the system" are choices. The
// choice lives under the documentation site's own storage key, so the console
// and /docs on the same origin keep the same theme.
export type ThemeChoice = "system" | "dark" | "light";
export type Theme = "dark" | "light";

// The theme of a visitor who never chose one. docs-site's ThemeProvider.astro
// and the data-theme attribute of index.html carry the same default.
export const defaultTheme: ThemeChoice = "light";

const storageKey = "starlight-theme";
// "System" is stored as a word. The empty string is not a choice: until it was fixed
// the documentation site wrote it on every visit, chosen or not, so it cannot
// tell a reader who picked System from one who picked nothing.
const systemValue = "auto";
const changed = "console-theme-change";
// The choice made on this page, for a browser that blocks storage: the
// switch must still say what the page shows.
let unstored: ThemeChoice | null = null;

export function storedTheme(): ThemeChoice {
  if (unstored) return unstored;
  try {
    const value = window.localStorage.getItem(storageKey);
    if (value === "dark" || value === "light") return value;
    return value === systemValue ? "system" : defaultTheme;
  } catch {
    // Storage can be blocked; the console then keeps the default.
    return defaultTheme;
  }
}

const systemQuery = () => window.matchMedia("(prefers-color-scheme: light)");

export function resolveTheme(choice: ThemeChoice): Theme {
  if (choice !== "system") return choice;
  return systemQuery().matches ? "light" : "dark";
}

function apply(choice: ThemeChoice) {
  const root = document.documentElement;
  root.dataset.theme = resolveTheme(choice);
  root.dataset.themeChoice = choice;
  // The browser chrome cannot read CSS: it takes the page background of the
  // theme just applied (index.html carries the light value for first paint).
  const background = getComputedStyle(root)
    .getPropertyValue("--color-bg")
    .trim();
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta && background) meta.setAttribute("content", background);
}

export function setTheme(choice: ThemeChoice) {
  try {
    window.localStorage.setItem(
      storageKey,
      choice === "system" ? systemValue : choice,
    );
    unstored = null;
  } catch {
    // The choice still applies to this page.
    unstored = choice;
  }
  apply(choice);
  window.dispatchEvent(new CustomEvent(changed, { detail: choice }));
}

let started = false;

// Called once before the first render, so the first paint has the theme.
export function initTheme() {
  apply(storedTheme());
  if (started) return;
  started = true;
  systemQuery().addEventListener("change", () => {
    const choice = storedTheme();
    if (choice !== "system") return;
    apply(choice);
    window.dispatchEvent(new CustomEvent(changed, { detail: choice }));
  });
  // Another tab, or the documentation site, changed the choice.
  window.addEventListener("storage", (event) => {
    // A null key is a whole-storage clear, which removes the choice too.
    if (event.key !== null && event.key !== storageKey) return;
    const choice = storedTheme();
    apply(choice);
    window.dispatchEvent(new CustomEvent(changed, { detail: choice }));
  });
}

export function useThemeChoice(): [ThemeChoice, (choice: ThemeChoice) => void] {
  const [choice, setChoice] = useState<ThemeChoice>(storedTheme);
  useEffect(() => {
    const onChange = () => setChoice(storedTheme());
    window.addEventListener(changed, onChange);
    return () => window.removeEventListener(changed, onChange);
  }, []);
  return [choice, setTheme];
}
