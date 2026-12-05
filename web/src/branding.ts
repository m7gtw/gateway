export type Branding = {
  product_name: string;
  accent_color?: string;
  logo_data_uri?: string;
  support_url?: string;
};

const defaultProductName = "m7gtw";
const ink = "#101529";
export const logoMaxBytes = 48 * 1024;

function luminance(hex: string): number {
  const channel = (i: number) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(1) + 0.7152 * channel(3) + 0.0722 * channel(5);
}

// accentContrast mirrors the server rule: dark console text on the accent
// must keep WCAG AA (4.5:1).
export function accentContrast(hex: string): number {
  if (!/^#[0-9a-fA-F]{6}$/.test(hex)) return 0;
  const a = luminance(hex);
  const b = luminance(ink);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

export function brandingPayload(draft: Branding, version: number) {
  const branding: Branding = { product_name: draft.product_name.trim() };
  if (draft.accent_color) branding.accent_color = draft.accent_color;
  if (draft.logo_data_uri) branding.logo_data_uri = draft.logo_data_uri;
  if (draft.support_url?.trim())
    branding.support_url = draft.support_url.trim();
  return { version, branding };
}

// pngHeaderOK checks the PNG signature before the image is uploaded; the
// server repeats the check and decodes the header.
export function pngHeaderOK(bytes: Uint8Array): boolean {
  const sig = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];
  return bytes.length > 8 && sig.every((b, i) => bytes[i] === b);
}

export function productName(b?: Branding | null): string {
  return b?.product_name || defaultProductName;
}

// applyBranding uses CSSOM (allowed by the console CSP) rather than inline
// style attributes.
export function applyBranding(b?: Branding | null) {
  const root = document.documentElement;
  if (b?.accent_color && accentContrast(b.accent_color) >= 4.5) {
    root.style.setProperty("--brand-accent", b.accent_color);
    root.classList.add("branded");
  } else {
    root.style.removeProperty("--brand-accent");
    root.classList.remove("branded");
  }
  document.title = b?.product_name
    ? `${b.product_name} · Console`
    : "m7gtw Console";
}
