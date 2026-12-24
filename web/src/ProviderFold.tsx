import { useState } from "react";
import { More } from "./Help";

// A closed fold that decides once, when it mounts, whether it starts open
// (a provider being edited that already has a value inside). Typing in a
// field later never opens or closes it; remount it with a new `key` to
// decide again.
export function ProviderFold({
  summary,
  open,
  children,
}: {
  summary: string;
  open: boolean;
  children: React.ReactNode;
}) {
  const [initial] = useState(open);
  return (
    <More summary={summary} defaultOpen={initial}>
      {children}
    </More>
  );
}
