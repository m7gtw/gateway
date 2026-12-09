// A small Markdown renderer for the legal pages: headings, paragraphs,
// lists, bold, inline code and links, nothing else. The sources are this
// repository's own files; HTML in them is escaped, not passed through, so
// the pages keep their strict CSP and a stray tag can never become markup.

const escape = (s: string) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

/** A link is kept only to this site (a root-relative path) or to https. */
const safeHref = (href: string) => (/^(\/(?!\/)|https:\/\/)/.test(href) ? href : null);

/** The sources' HTML comments removed, repeated until none is left, so
 * text around a removed comment can never join into a new "<!--". */
export function stripComments(md: string): string {
  let out = md;
  let previous: string;
  do {
    previous = out;
    out = out.replace(/<!--[\s\S]*?-->/g, "");
  } while (out !== previous);
  return out;
}

export function inline(text: string): string {
  let out = escape(text);
  out = out.replace(/`([^`]+)`/g, '<code class="c-mail">$1</code>');
  out = out.replace(/\*\*([^*]+)\*\*/g, "<b>$1</b>");
  out = out.replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, label: string, href: string) => {
    // Links to this site are written absolute in the sources (so the docs
    // checker can tell them from repository paths) and served relative.
    const safe = safeHref(href.replace(/&amp;/g, "&").replace(/^https:\/\/m7gtw\.com\//, "/"));
    if (!safe) return label;
    const external = safe.startsWith("https://");
    return `<a class="c-link" href="${escape(safe)}"${external ? ' rel="noopener"' : ""}>${label}</a>`;
  });
  return out;
}

export interface Rendered {
  title: string;
  html: string;
}

/** Renders a document whose first line is "# Title"; the title is returned apart. */
export function render(md: string, slots: Record<string, string> = {}): Rendered {
  const lines = stripComments(md)
    .split("\n")
    // The source's own stamp; the page shows its date in its header.
    .filter((l) => !/^\*\*Last updated:\*\*/.test(l));
  let title = "";
  const out: string[] = [];
  let para: string[] = [];
  let list: string[] = [];
  const flush = () => {
    if (para.length) out.push(`<p>${inline(para.join(" "))}</p>`);
    if (list.length) out.push(`<ul>${list.map((li) => `<li>${inline(li)}</li>`).join("")}</ul>`);
    para = [];
    list = [];
  };
  for (const raw of lines) {
    const line = raw.trimEnd();
    const slot = line.match(/^\{\{(\w+)\}\}$/);
    if (slot) {
      flush();
      out.push(slots[slot[1]] ?? "");
    } else if (/^# /.test(line)) {
      flush();
      title = line.slice(2).trim();
    } else if (/^## /.test(line)) {
      flush();
      out.push(`<h2>${inline(line.slice(3).trim())}</h2>`);
    } else if (/^- /.test(line)) {
      if (para.length) flush();
      list.push(line.slice(2));
    } else if (!line.trim()) {
      flush();
    } else {
      if (list.length) flush();
      para.push(line.trim());
    }
  }
  flush();
  return { title, html: out.join("\n") };
}

/** The analytics section (site/analytics/content): its body, without the heading and the stamp. */
export function analyticsSection(md: string, button: string): string {
  const body = stripComments(md)
    .split("\n")
    .filter((l) => !/^# /.test(l) && !/^\*\*Last updated:\*\*/.test(l))
    .join("\n");
  const marker = body.match(/^\[([^\]]+)\]\s*$/m);
  const text = marker ? body.replace(marker[0], "") : body;
  const label = marker ? marker[1] : "";
  const html = render(`# x\n${text}`).html;
  return label ? `${html}\n<p><button type="button" class="c-lb" data-m7-consent-change>${escape(label)}</button></p>` : html;
}

/** The analytics section as Markdown, for the page's .md twin. */
export function analyticsMarkdown(md: string): string {
  return stripComments(md)
    .split("\n")
    .filter((l) => !/^# /.test(l) && !/^\*\*Last updated:\*\*/.test(l) && !/^\[[^\]]+\]\s*$/.test(l))
    .join("\n")
    .trim();
}
