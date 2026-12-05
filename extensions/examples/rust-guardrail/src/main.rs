//! Rust example guardrail for the m7gtw extension runtime
//! (ABI m7gtw-ext-v1). It denies a request that mentions a forbidden
//! project code name and allows everything else.
//!
//! Build (the test module in internal/extensions/testdata was built this way, rust:1.100.0):
//!
//!     rustup target add wasm32-wasip1
//!     # plugins run without the reference-types feature
//!     RUSTFLAGS="-C target-feature=-reference-types" cargo build --release --target wasm32-wasip1
//!     # target/wasm32-wasip1/release/m7gtw-rust-guardrail.wasm

#[link(wasm_import_module = "m7gtw")]
extern "C" {
    fn input_len() -> i32;
    fn input_read(ptr: *mut u8, len: i32) -> i32;
    fn output_write(ptr: *const u8, len: i32) -> i32;
}

/// Reads this call's input.
fn input() -> Vec<u8> {
    let n = unsafe { input_len() };
    if n <= 0 {
        return Vec::new();
    }
    let mut buf = vec![0u8; n as usize];
    unsafe { input_read(buf.as_mut_ptr(), n) };
    buf
}

/// Appends to the call's output; false means the output limit was reached.
fn output(b: &[u8]) -> bool {
    unsafe { output_write(b.as_ptr(), b.len() as i32) == 0 }
}

fn main() {
    let text = String::from_utf8_lossy(&input()).to_lowercase();
    if text.contains("project bluebird") {
        output(br#"{"action":"deny","reason":"codename"}"#);
    } else {
        output(br#"{"action":"allow"}"#);
    }
}
