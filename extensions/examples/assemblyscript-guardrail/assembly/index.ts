// AssemblyScript example guardrail: denies a request that mentions a
// forbidden project code name, allows everything else. The guardrail input
// is JSON; the code name is plain ASCII, so a search over the lower-cased
// document is enough for this example.
import { input, output } from "../../../sdk/assemblyscript/m7gtw";

export function _start(): void {
  const text = input().toLowerCase();
  if (text.includes("project bluebird")) {
    output('{"action":"deny","reason":"codename"}');
  } else {
    output('{"action":"allow"}');
  }
}
