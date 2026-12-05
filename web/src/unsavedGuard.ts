// Unsaved work that leaving a screen would drop. A screen with a
// draft registers a guard; whatever moves the reader to another screen
// (the rail, the tabs, a link the shell follows) asks it first. One guard
// at a time: the screen that holds the draft.

let guard: (() => boolean) | null = null;

// setUnsavedGuard registers the question asked before leaving (true lets
// the reader go), or clears it with null. It returns the clearing call.
export function setUnsavedGuard(ask: (() => boolean) | null): () => void {
  guard = ask;
  return () => {
    if (guard === ask) guard = null;
  };
}

// mayLeave asks the registered guard; with none, leaving is free.
export function mayLeave(): boolean {
  return guard ? guard() : true;
}
