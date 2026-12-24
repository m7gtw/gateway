import {
  PlaygroundError,
  playgroundLimits,
  unsupportedPlaygroundResponse,
  playgroundStreamTooLarge,
} from "./playgroundProtocol.ts";

// readSSE reads a bounded server-sent event stream and hands each complete
// event (its name and data) to onEvent, which returns true once the
// dialect's terminal event has been seen. Used by the Responses and
// Messages dialects; nothing in an event is executed.
export async function readSSE(
  response: Response,
  signal: AbortSignal,
  onEvent: (name: string, data: string) => boolean,
  allowCompleteEOF = false,
): Promise<void> {
  if (
    !response.body ||
    response.headers
      .get("Content-Type")
      ?.split(";", 1)[0]
      .trim()
      .toLowerCase() !== "text/event-stream"
  ) {
    await response.body?.cancel();
    throw new PlaygroundError(unsupportedPlaygroundResponse);
  }
  signal.throwIfAborted();
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true });
  const invalid = () =>
    new PlaygroundError(
      "The provider returned an unsupported or incomplete stream. No turn was saved.",
    );
  let bytes = 0,
    events = 0,
    line = "",
    name = "",
    data = "",
    hasData = false,
    pendingCR = false,
    done = false,
    timedOut = false;
  const cancel = () => {
    void reader.cancel().catch(() => {});
  };
  const timer = setTimeout(() => {
    timedOut = true;
    cancel();
  }, playgroundLimits.timeoutMS);
  signal.addEventListener("abort", cancel, { once: true });
  function dispatchLine() {
    if (line === "") {
      if (hasData) {
        if (++events > playgroundLimits.streamEvents) throw invalid();
        done = onEvent(name, data.slice(0, -1)) || done;
      }
      name = "";
      data = "";
      hasData = false;
    } else if (line.startsWith("data:")) {
      const value = line.slice(5).replace(/^ /, "");
      if (
        data.length + value.length + 1 >
        playgroundLimits.streamEventCharacters
      )
        throw invalid();
      data += `${value}\n`;
      hasData = true;
    } else if (line.startsWith("event:")) {
      name = line.slice(6).trim();
    }
    line = "";
  }
  function consume(text: string) {
    for (const character of text) {
      if (done) return;
      if (pendingCR) {
        pendingCR = false;
        if (character === "\n") continue;
      }
      if (character === "\r" || character === "\n") {
        dispatchLine();
        pendingCR = character === "\r";
      } else {
        if (
          character === "\0" ||
          line.length + 1 > playgroundLimits.streamLineCharacters
        )
          throw invalid();
        line += character;
      }
    }
  }
  try {
    for (;;) {
      signal.throwIfAborted();
      const part = await reader.read();
      signal.throwIfAborted();
      if (timedOut)
        throw new PlaygroundError("The stream timed out. No turn was saved.");
      if (part.done) {
        consume(decoder.decode());
        if (!done && !(allowCompleteEOF && events && !line && !hasData))
          throw invalid();
        return;
      }
      bytes += part.value.byteLength;
      if (bytes > playgroundLimits.responseBytes)
        throw new PlaygroundError(playgroundStreamTooLarge);
      consume(decoder.decode(part.value, { stream: true }));
      if (done) return;
    }
  } catch (failure) {
    if (signal.aborted) signal.throwIfAborted();
    if (failure instanceof PlaygroundError) throw failure;
    throw invalid();
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", cancel);
    cancel();
    reader.releaseLock();
  }
}
