/**
 * The static m7 as a file that floats and blinks in CSS only (no script),
 * with the documented values: float 3s, blink 4.8s with the lids at
 * scaleY(.09) from 45% to 46%. Under prefers-reduced-motion only the blink
 * remains, as on the live bot. Used to write docs/images/brand/
 * logo-animated.svg; the console does not import it.
 */
import { type StaticColors, staticMarkSVG } from "./staticMark.ts";

const MOTION =
  "<style>" +
  ".m7-float{transform-box:fill-box;transform-origin:center;animation:m7-float 3s ease-in-out infinite alternate}" +
  ".m7-blink{transform-box:fill-box;transform-origin:center;animation:m7-blink 4.8s ease-in-out infinite}" +
  "@keyframes m7-float{0%{transform:translateY(3px) rotate(-2deg)}100%{transform:translateY(-5px) rotate(2deg)}}" +
  "@keyframes m7-blink{0%,44%,47%,100%{transform:scaleY(1)}45%,46%{transform:scaleY(.09)}}" +
  "@media (prefers-reduced-motion:reduce){.m7-float{animation:none}}" +
  "</style>";

export function animatedMarkSVG(colors: StaticColors): string {
  return staticMarkSVG(colors, { motion: MOTION });
}
