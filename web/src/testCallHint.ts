type TestCall = { id: string; at: number };

export const testCallLifetimeMS = 120_000;
let calls: readonly TestCall[] = [];
let session = 0;
const listeners = new Set<() => void>();

export function subscribeToTestCalls(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export const testCalls = () => calls;

export function clearTestCalls() {
  session++;
  if (!calls.length) return;
  calls = [];
  listeners.forEach((listener) => listener());
}

// Hold only request IDs in this tab's memory. The callback cannot publish
// after the console session that sent the call has ended.
export function testCallMarker() {
  const owner = session;
  return (id: string, replaces?: string) => {
    if (owner !== session || !/^[A-Za-z0-9._:-]{1,128}$/.test(id)) return;
    const at = Date.now();
    if (calls[0]?.id === id && at - calls[0].at < testCallLifetimeMS) return;
    calls = [
      { id, at },
      ...calls
        .filter(
          (call) =>
            call.id !== id &&
            call.id !== replaces &&
            at - call.at < testCallLifetimeMS,
        )
        .slice(0, 7),
    ];
    listeners.forEach((listener) => listener());
  };
}
