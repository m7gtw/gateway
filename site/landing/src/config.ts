// Public configuration of the m7gtw.com pages. The Turnstile site key
// is public by design (it is in every page that shows the widget); the
// secret lives only in the Pages project's secret store.
// Cloudflare's documented test key, which always passes, is used on
// localhost so local runs never touch the real widget.
export const TURNSTILE_SITE_KEY = "0x4AAAAAAGWfg3w-SeWT4BnP";
export const TURNSTILE_TEST_SITE_KEY = "1x00000000000000000000AA";
