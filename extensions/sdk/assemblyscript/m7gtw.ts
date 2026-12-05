// AssemblyScript SDK for m7gtw extensions (ABI m7gtw-ext-v1).
//
// The plugin exports _start; the gateway runs it once per call in a fresh
// sandbox. Read the call's input with input(), write the answer with
// output(). Build without an abort import, so the module needs nothing but
// the m7gtw host functions:
//
//   asc assembly/index.ts -o plugin.wasm --runtime stub --use abort= -O3

@external("m7gtw", "input_len")
declare function input_len(): i32;

@external("m7gtw", "input_read")
declare function input_read(ptr: usize, len: i32): i32;

@external("m7gtw", "output_write")
declare function output_write(ptr: usize, len: i32): i32;

// input returns this call's input as UTF-8 text.
export function input(): string {
  const n = input_len();
  if (n <= 0) return "";
  const buf = new ArrayBuffer(n);
  input_read(changetype<usize>(buf), n);
  return String.UTF8.decode(buf);
}

// output appends s to the call's output; false means the output limit was
// reached and the call ends.
export function output(s: string): bool {
  const buf = String.UTF8.encode(s);
  return output_write(changetype<usize>(buf), buf.byteLength) == 0;
}
