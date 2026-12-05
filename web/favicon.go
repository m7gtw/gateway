package web

import _ "embed"

// Favicon is the static m7 (docs/images/brand/logo.svg) as an ICO with PNG
// images at 16, 32, 48 and 64 px. Browsers ask for /favicon.ico on pages that
// declare no icon, such as llms.txt; the Swagger UI points at it too. The
// brand-identity skill says how to regenerate it when the mark changes.
//
//go:embed favicon.ico
var Favicon []byte
