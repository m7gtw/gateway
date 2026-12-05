// Markdown in evaluation comments: paragraphs, bullet and numbered lists, fenced code, `code`, **bold**,
// *italic*, http(s) links and mention tokens. It parses to a tree
// that React renders as elements, never as HTML, so a comment cannot inject
// markup, and a link other than http or https stays text.

export type Inline =
  | { t: "text"; v: string }
  | { t: "code"; v: string }
  | { t: "strong"; c: Inline[] }
  | { t: "em"; c: Inline[] }
  | { t: "link"; href: string; c: Inline[] }
  | { t: "mention"; name: string; id: string };

export type Block =
  | { t: "p"; lines: Inline[][] }
  | { t: "ul" | "ol"; items: Inline[][] }
  | { t: "pre"; v: string };

const inlineToken =
  /@\[([^\]\n]{1,80})\]\(user:(usr_[0-9a-f]{32})\)|`([^`\n]+)`|\*\*([^\n]+?)\*\*|\*(?!\s)([^*\n]+?)(?<!\s)\*|(?<!\w)_(?!\s)([^_\n]+?)(?<!\s)_(?!\w)|\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g;

export function parseInline(text: string): Inline[] {
  const out: Inline[] = [];
  let last = 0;
  for (const m of text.matchAll(inlineToken)) {
    const at = m.index ?? 0;
    if (at > last) out.push({ t: "text", v: text.slice(last, at) });
    if (m[2]) out.push({ t: "mention", name: m[1], id: m[2] });
    else if (m[3] !== undefined) out.push({ t: "code", v: m[3] });
    else if (m[4] !== undefined)
      out.push({ t: "strong", c: parseInline(m[4]) });
    else if (m[5] !== undefined) out.push({ t: "em", c: parseInline(m[5]) });
    else if (m[6] !== undefined) out.push({ t: "em", c: parseInline(m[6]) });
    else out.push({ t: "link", href: m[8], c: parseInline(m[7]) });
    last = at + m[0].length;
  }
  if (last < text.length) out.push({ t: "text", v: text.slice(last) });
  return out;
}

export function parseComment(content: string): Block[] {
  const blocks: Block[] = [];
  let code: string[] | null = null;
  for (const line of content.split("\n")) {
    if (/^\s*```/.test(line)) {
      if (code) {
        blocks.push({ t: "pre", v: code.join("\n") });
        code = null;
      } else code = [];
      continue;
    }
    if (code) {
      code.push(line);
      continue;
    }
    const bullet = /^\s*[-*] (.*)$/.exec(line);
    const numbered = /^\s*\d{1,3}[.)] (.*)$/.exec(line);
    const item = bullet || numbered;
    const kind = bullet ? "ul" : "ol";
    const prev = blocks[blocks.length - 1];
    if (item) {
      if (prev && prev.t === kind) prev.items.push(parseInline(item[1]));
      else blocks.push({ t: kind, items: [parseInline(item[1])] });
    } else if (!line.trim()) {
      blocks.push({ t: "p", lines: [] });
    } else if (prev && prev.t === "p" && prev.lines.length) {
      prev.lines.push(parseInline(line));
    } else {
      blocks.push({ t: "p", lines: [parseInline(line)] });
    }
  }
  // An unclosed fence keeps what followed it as code.
  if (code) blocks.push({ t: "pre", v: code.join("\n") });
  return blocks.filter((b) => b.t !== "p" || b.lines.length);
}
