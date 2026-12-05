import { useEffect, useRef, useState, type ReactNode } from "react";
import "./dataDisplay.css";

// ScrollTable is the one wrapper for a table wider than its box.
// A wide table used to sit in a plain overflow box: on a phone
// only its first column showed and nothing said there was more. Here the
// box measures itself; when the table overflows it fades the clipped edge,
// says so in a hint and can be scrolled with the keyboard. `sticky` keeps
// the first column in place while the others scroll. `stack` turns each
// row into a card below a width ("sm" < 600 px, "md" < 768 px); cells then
// need a data-label, which the card prints before the value.
export function ScrollTable({
  label,
  sticky = false,
  stack,
  className = "",
  children,
}: {
  label: string;
  sticky?: boolean;
  stack?: "sm" | "md";
  className?: string;
  children: ReactNode;
}) {
  const box = useRef<HTMLDivElement>(null);
  const [edges, setEdges] = useState({
    overflow: false,
    start: false,
    end: false,
  });
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => {
      const room = el.scrollWidth - el.clientWidth;
      const next = {
        overflow: room > 1,
        start: el.scrollLeft > 1,
        end: el.scrollLeft < room - 1,
      };
      setEdges((old) =>
        old.overflow === next.overflow &&
        old.start === next.start &&
        old.end === next.end
          ? old
          : next,
      );
    };
    measure();
    el.addEventListener("scroll", measure, { passive: true });
    const observer =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    observer?.observe(el);
    if (el.firstElementChild) observer?.observe(el.firstElementChild);
    return () => {
      el.removeEventListener("scroll", measure);
      observer?.disconnect();
    };
  }, []);
  const classes = [
    "scroll-table",
    sticky ? "scroll-table-sticky" : "",
    stack ? `stack-table-${stack}` : "",
    edges.overflow ? "has-overflow" : "",
    edges.overflow && edges.start ? "fade-start" : "",
    edges.overflow && edges.end ? "fade-end" : "",
    className,
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <div className={classes}>
      <div
        ref={box}
        className="table-scroll scroll-table-box"
        role="region"
        aria-label={label}
        tabIndex={edges.overflow ? 0 : undefined}
      >
        {children}
      </div>
      {edges.overflow && (
        <p className="scroll-table-hint">
          Scroll sideways for more columns{edges.end ? " →" : ""}
        </p>
      )}
    </div>
  );
}
