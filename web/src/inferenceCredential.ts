// Syntactic browser bound only; issuer, signature, scope and identity are always
// verified by the gateway. Opaque API keys and compact JWT access tokens differ.
export function validInferenceCredential(value: string): boolean {
  const limit = value.split(".").length === 3 ? 16384 : 512;
  return value.length >= 16 && value.length <= limit && !/[\r\n]/.test(value);
}
