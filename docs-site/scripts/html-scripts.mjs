// The script elements of an HTML document, found the way the HTML
// tokenizer finds them (https://html.spec.whatwg.org/#script-data-state),
// not by a regular expression: the tag name in any case, attribute values
// that hold ">", and a body that ends at the first "</script" followed by
// whitespace, "/" or ">" outside the escaped "<!-- <script> -->" form. The
// site's and the docs' checks and their CSP hashes read inline scripts
// through this, so a script written in another legal form is never missed.
// No dependency: Node's built-ins only.

const SPACE = new Set(["\t", "\n", "\f", "\r", " "]);
const ends = (lower, i, word) => lower.startsWith(word, i) && (SPACE.has(lower[i + word.length]) || lower[i + word.length] === "/" || lower[i + word.length] === ">");

/** Where the start tag that begins at `from` ("<script" already matched) ends: the index after its ">". */
function startTagEnd(html, from) {
  let i = from;
  while (i < html.length) {
    const c = html[i];
    if (c === ">") return i + 1;
    if (c === "=") {
      i++;
      while (SPACE.has(html[i])) i++;
      const quote = html[i];
      if (quote === '"' || quote === "'") {
        const close = html.indexOf(quote, i + 1);
        if (close < 0) return html.length;
        i = close + 1;
        continue;
      }
      while (i < html.length && !SPACE.has(html[i]) && html[i] !== ">") i++;
      continue;
    }
    i++;
  }
  return html.length;
}

/** [body end, element end] of the script data that starts at `from`. */
function scriptDataEnd(lower, from) {
  let escaped = false;
  let double = false;
  for (let i = from; i < lower.length; i++) {
    if (!escaped) {
      if (lower.startsWith("<!--", i)) {
        escaped = true;
        i += 3;
      } else if (ends(lower, i, "</script")) {
        const close = lower.indexOf(">", i);
        return [i, close < 0 ? lower.length : close + 1];
      }
    } else if (lower.startsWith("-->", i)) {
      escaped = double = false;
      i += 2;
    } else if (!double && ends(lower, i, "</script")) {
      const close = lower.indexOf(">", i);
      return [i, close < 0 ? lower.length : close + 1];
    } else if (!double && ends(lower, i, "<script")) {
      double = true;
      i += 6;
    } else if (double && ends(lower, i, "</script")) {
      double = false;
      i += 7;
    }
  }
  return [lower.length, lower.length];
}

/** Every script element: `attrs` is the start tag's text after the name, `body` its content, unchanged. */
export function scriptElements(html) {
  const lower = html.toLowerCase();
  const found = [];
  let i = 0;
  while ((i = lower.indexOf("<script", i)) >= 0) {
    if (!ends(lower, i, "<script")) {
      i += 7;
      continue;
    }
    const open = startTagEnd(html, i + 7);
    const attrs = html.slice(i + 7, html[open - 1] === ">" ? open - 1 : open);
    const [bodyEnd, end] = scriptDataEnd(lower, open);
    found.push({ attrs, body: html.slice(open, bodyEnd) });
    i = end;
  }
  return found;
}

/** The executable inline scripts' bodies: no src, not a JSON data block (JSON-LD included). */
export const inlineScripts = (html) =>
  scriptElements(html)
    .filter(({ attrs }) => !/\ssrc=/i.test(attrs) && !/type="application\/(ld\+)?json"/i.test(attrs))
    .map(({ body }) => body)
    .filter(Boolean);
