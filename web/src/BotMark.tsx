import { useEffect, useRef } from "react";
import { mountM7, type M7Handle } from "./m7/index.ts";
import { staticMarkSVG } from "./m7/staticMark.ts";

// m7, the product's live mark: the engine in ./m7 draws it every frame
// from a spring mesh, so it breathes, blinks and follows the pointer with its
// eyes. Here it is always the non-interactive form (no press, no drag): the
// header, the login card and the m7 ai launcher are too small to pull it.
// Under prefers-reduced-motion only the blinks remain. Its colors are the
// brand tokens; the brand-identity skill says where the mark is used.

export function BotMark({
  size = 24,
  fit = 0.94,
  decorative = false,
  onReady,
}: {
  size?: number;
  /** Share of the square the body fills. */
  fit?: number;
  /** Inside a labelled control: hidden from assistive technology. */
  decorative?: boolean;
  /** Receives the running bot (and null when it goes), e.g. to poke it. */
  onReady?: (m7: M7Handle | null) => void;
}) {
  const svgRef = useRef<SVGSVGElement>(null);
  const ready = useRef(onReady);
  ready.current = onReady;
  useEffect(() => {
    const svg = svgRef.current;
    if (!svg) return;
    const m7 = mountM7(svg, { fit, interactive: false });
    ready.current?.(m7);
    return () => {
      ready.current?.(null);
      m7.destroy();
    };
  }, [fit]);
  return (
    <svg
      ref={svgRef}
      className="bot-mark m7-live"
      width={size}
      height={size}
      {...(decorative
        ? { "aria-hidden": true }
        : { role: "img", "aria-label": "m7" })}
    />
  );
}

// The console is one inline bundle (no external files), so the favicon is
// set at run time as a data URI of the static m7: the engine's rest pose,
// painted with the brand tokens' computed values. Without the token sheet
// the gateway's /favicon.ico (the same mark) stays in use.
export function setBotFavicon() {
  const css = getComputedStyle(document.documentElement);
  const token = (name: string) =>
    css.getPropertyValue(`--color-brand-${name}`).trim();
  const colors = {
    light: token("light"),
    strong: token("strong"),
    blue: token("blue"),
    eyes: token("eyes"),
  };
  if (Object.values(colors).some((value) => !value)) return;
  const link = document.createElement("link");
  link.rel = "icon";
  link.type = "image/svg+xml";
  link.href = "data:image/svg+xml," + encodeURIComponent(staticMarkSVG(colors));
  document.head.appendChild(link);
}
