/**
 * Interaction Engine: Pointer Events in, plain numbers out.
 *
 * It owns no physics and draws nothing. It reports presses, drags, releases
 * and taps through callbacks, and keeps the last pointer position for the
 * eyes. Mouse, pen and touch all arrive as Pointer Events, so one code path
 * serves desktop, iPhone and Android.
 */

export interface InteractionHandlers {
  /** Is this point (element pixels) on the body? */
  hit(x: number, y: number): boolean;
  press(x: number, y: number): void;
  /** Pointer position while held, after it left the tap slop. */
  drag(x: number, y: number, startX: number, startY: number): void;
  /** Release after a drag, with the pointer velocity in pixels per second. */
  release(vx: number, vy: number): void;
  /** Release without a drag. */
  tap(): void;
}

export interface PointerState {
  /** Last known pointer position, element pixels. */
  x: number;
  y: number;
  /** performance.now() of the last movement; -Infinity before the first. */
  movedAt: number;
  /** A pointer is on the page (mouse) or on the glass (touch). */
  present: boolean;
  down: boolean;
  dragging: boolean;
}

export interface Interaction {
  readonly pointer: PointerState;
  /** Forget the cached element position (after a resize, scroll or rotation). */
  invalidate(): void;
  destroy(): void;
}

/** Movement under this many pixels still counts as a click. */
const TAP_SLOP_MOUSE = 6;
const TAP_SLOP_TOUCH = 10;

export function createInteraction(
  el: SVGSVGElement,
  handlers: InteractionHandlers,
  interactive: boolean,
  trackWindow: boolean,
): Interaction {
  const pointer: PointerState = {
    x: 0,
    y: 0,
    movedAt: -Infinity,
    present: false,
    down: false,
    dragging: false,
  };
  let left = 0;
  let top = 0;
  let rectValid = false;
  let activeId = -1;
  let startX = 0;
  let startY = 0;
  let slop = TAP_SLOP_MOUSE;
  let lastX = 0;
  let lastY = 0;
  let lastT = 0;
  let velX = 0;
  let velY = 0;

  const measure = (): void => {
    const r = el.getBoundingClientRect();
    left = r.left;
    top = r.top;
    rectValid = true;
  };
  const invalidate = (): void => {
    rectValid = false;
  };
  const locate = (e: PointerEvent): void => {
    if (!rectValid) measure();
    pointer.x = e.clientX - left;
    pointer.y = e.clientY - top;
    pointer.movedAt = performance.now();
    pointer.present = true;
  };

  const onDown = (e: PointerEvent): void => {
    if (activeId !== -1 || (e.pointerType === "mouse" && e.button !== 0))
      return;
    measure();
    locate(e);
    if (!handlers.hit(pointer.x, pointer.y)) return;
    // Keeps the page from scrolling or selecting text under a drag.
    e.preventDefault();
    activeId = e.pointerId;
    try {
      el.setPointerCapture(activeId);
    } catch {
      /* a synthetic pointer cannot be captured; the window listeners cover it */
    }
    pointer.down = true;
    pointer.dragging = false;
    startX = lastX = pointer.x;
    startY = lastY = pointer.y;
    lastT = pointer.movedAt;
    velX = velY = 0;
    slop = e.pointerType === "mouse" ? TAP_SLOP_MOUSE : TAP_SLOP_TOUCH;
    handlers.press(pointer.x, pointer.y);
  };

  const onMove = (e: PointerEvent): void => {
    if (activeId !== -1 && e.pointerId !== activeId) return;
    locate(e);
    if (activeId === -1) return;
    const dt = Math.max(1, pointer.movedAt - lastT) / 1000;
    // Smoothed, so one late event does not fling the body across the stage.
    velX += ((pointer.x - lastX) / dt - velX) * 0.4;
    velY += ((pointer.y - lastY) / dt - velY) * 0.4;
    lastX = pointer.x;
    lastY = pointer.y;
    lastT = pointer.movedAt;
    if (
      !pointer.dragging &&
      Math.hypot(pointer.x - startX, pointer.y - startY) > slop
    )
      pointer.dragging = true;
    if (pointer.dragging) handlers.drag(pointer.x, pointer.y, startX, startY);
  };

  const onUp = (e: PointerEvent): void => {
    if (e.pointerId !== activeId) return;
    locate(e);
    try {
      el.releasePointerCapture(activeId);
    } catch {
      /* already released */
    }
    activeId = -1;
    const wasDrag = pointer.dragging;
    pointer.down = false;
    pointer.dragging = false;
    // A finger that lifts is gone; a mouse is still there.
    if (e.pointerType !== "mouse") pointer.present = false;
    if (wasDrag) {
      const stale = performance.now() - lastT > 90;
      handlers.release(stale ? 0 : velX, stale ? 0 : velY);
    } else if (e.type === "pointercancel") {
      handlers.release(0, 0);
    } else {
      handlers.tap();
    }
  };

  const onLeave = (): void => {
    if (activeId === -1) pointer.present = false;
  };

  // iOS Safari decides to scroll at touchstart, before any Pointer Event can
  // object, so a touch that lands on the body is claimed here. The renderer
  // also sets touch-action: none on the body path; a touch beside the body
  // still scrolls the page.
  const onTouchStart = (e: TouchEvent): void => {
    const t = e.changedTouches[0];
    if (!t) return;
    measure();
    if (handlers.hit(t.clientX - left, t.clientY - top)) e.preventDefault();
  };

  const passive: AddEventListenerOptions = { passive: true };
  if (interactive) {
    el.addEventListener("pointerdown", onDown);
    el.addEventListener("touchstart", onTouchStart, { passive: false });
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onUp);
  }
  const moveTarget: EventTarget = trackWindow ? window : el;
  moveTarget.addEventListener("pointermove", onMove as EventListener, passive);
  if (trackWindow)
    document.documentElement.addEventListener("pointerleave", onLeave, passive);
  else el.addEventListener("pointerleave", onLeave, passive);
  window.addEventListener("scroll", invalidate, {
    passive: true,
    capture: true,
  });

  return {
    pointer,
    invalidate,
    destroy(): void {
      el.removeEventListener("pointerdown", onDown);
      el.removeEventListener("touchstart", onTouchStart);
      window.removeEventListener("pointerup", onUp);
      window.removeEventListener("pointercancel", onUp);
      moveTarget.removeEventListener("pointermove", onMove as EventListener);
      document.documentElement.removeEventListener("pointerleave", onLeave);
      el.removeEventListener("pointerleave", onLeave);
      window.removeEventListener("scroll", invalidate, { capture: true });
    },
  };
}
