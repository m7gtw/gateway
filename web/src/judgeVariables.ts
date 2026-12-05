// Judge variable mapping, on the console side. Mirrors
// ee/evals/evals_variables.go: the server validates and resolves
// again; here it serves to list the prompt's variables and show the preview.

export type VariableSource = "input" | "output" | "expected" | "metadata";
type JudgeVariable = { from: VariableSource; path?: string };
export type JudgeVariables = Record<string, JudgeVariable>;

// tools: the tools the judged request offered.
const builtinVariables = ["input", "output", "expected", "tools"];
const variablePattern = /\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}/g;
const stepPattern =
  /^(?:\.([A-Za-z_][A-Za-z0-9_-]*)|\[(-?[0-9]{1,6})\]|\['([^'\]]{1,128})'\])/;

export function promptVariables(prompt: string): string[] {
  return [
    ...new Set([...prompt.matchAll(variablePattern)].map((m) => m[1])),
  ].sort();
}

// The variables that need a mapping: every one the prompt uses except the
// built-ins, which have a default source.
export function customVariables(prompt: string): string[] {
  return promptVariables(prompt).filter((v) => !builtinVariables.includes(v));
}

// Keeps only the mappings the prompt still uses, filling new variables with
// a metadata source, so the request never carries a stale name.
export function syncVariables(
  prompt: string,
  current: JudgeVariables,
): JudgeVariables {
  const next: JudgeVariables = {};
  for (const name of customVariables(prompt))
    next[name] = current[name] ?? { from: "metadata", path: "$." + name };
  return next;
}

export function pathError(path: string): string {
  if (!path) return "";
  if (path.length > 256 || !path.startsWith("$"))
    return "Start with $ (at most 256 characters)";
  let rest = path.slice(1);
  let steps = 0;
  while (rest) {
    const m = stepPattern.exec(rest);
    if (!m) return "Use .key, ['key'] or [index] steps";
    rest = rest.slice(m[0].length);
    if (++steps > 16) return "At most 16 steps";
  }
  return "";
}

// Resolves a path; undefined when a step is missing, as on the server.
export function resolvePath(doc: unknown, path: string): unknown {
  if (!path || pathError(path)) return path ? undefined : doc;
  let rest = path.slice(1);
  let current = doc;
  while (rest) {
    const m = stepPattern.exec(rest)!;
    rest = rest.slice(m[0].length);
    const key = m[1] ?? m[3];
    if (key !== undefined) {
      if (!current || typeof current !== "object" || Array.isArray(current))
        return undefined;
      // Own properties only: "__proto__" or "constructor" must not reach
      // the prototype chain of a parsed document.
      if (!Object.hasOwn(current as Record<string, unknown>, key))
        return undefined;
      current = (current as Record<string, unknown>)[key];
    } else {
      if (!Array.isArray(current)) return undefined;
      let i = Number(m[2]);
      if (i < 0) i += current.length;
      if (i < 0 || i >= current.length) return undefined;
      current = current[i];
    }
  }
  return current;
}

// The text the judge would see: strings as they are, anything else as JSON.
export function previewValue(value: unknown): string {
  if (value === undefined || value === null) return "";
  return typeof value === "string" ? value : JSON.stringify(value);
}
