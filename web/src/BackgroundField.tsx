// The design system's Background: diffuse blobs, blurred light
// ribbons and, on the entry screens, five edge rays. It is decorative and
// static in the console (dense screens are not a landing): nothing moves,
// so there is no pause control. The geometry of each shape is in theme.css.
export function BackgroundField({ variant }: { variant: "shell" | "entry" }) {
  // The key gives each variant its own nodes: the boot screen's field and the
  // shell's sit at the same place in the tree, and reusing them moved the
  // blobs from one geometry to the other, a layout shift of 0.32 on every
  // desktop load (performance skill, 2026-11-28).
  return (
    <div
      key={variant}
      className={"m7-field m7-field-" + variant}
      aria-hidden="true"
    >
      <i className="m7-blob blue" />
      <i className="m7-blob cyan" />
      <i className="m7-ribbon">
        <b />
        <b className="sheen" />
      </i>
      <i className="m7-ribbon blue">
        <b />
        <b className="sheen" />
      </i>
      {variant === "entry" && (
        <>
          <i className="m7-ray" />
          <i className="m7-ray blue" />
          <i className="m7-ray" />
          <i className="m7-ray mint" />
          <i className="m7-ray blue" />
        </>
      )}
    </div>
  );
}
