import { useState } from "react";
import { Info, X } from "lucide-react";

// Harder screens open by explaining what they are for, in an "About" block.
// Whoever already understands dismisses it; the choice stays in the browser
// and a button brings the explanation back.
export function AboutPanel({
  id,
  title,
  children,
}: {
  id: string;
  title: string;
  children: React.ReactNode;
}) {
  const storageKey = "about-dismissed:" + id;
  const [hidden, setHidden] = useState(() => {
    try {
      return window.localStorage.getItem(storageKey) === "1";
    } catch {
      return false;
    }
  });
  function remember(value: boolean) {
    setHidden(value);
    try {
      if (value) window.localStorage.setItem(storageKey, "1");
      else window.localStorage.removeItem(storageKey);
    } catch {
      // Without storage, the choice only lasts until reload.
    }
  }
  if (hidden)
    return (
      <button className="about-reopen" onClick={() => remember(false)}>
        <Info size={14} /> {title}
      </button>
    );
  return (
    <section className="about-panel" aria-label={title}>
      <Info size={18} aria-hidden="true" />
      <div>
        <strong>{title}</strong>
        {children}
      </div>
      <button
        className="icon-button"
        aria-label={"Dismiss " + title}
        onClick={() => remember(true)}
      >
        <X size={15} />
      </button>
    </section>
  );
}
