package bundledconfig

import _ "embed"

// The source profile contains only references to operator inputs. The build's
// edition transform is applied by the caller, never to an explicit runtime file.
//
//go:embed gateway.yaml
var profile []byte

func YAML() []byte { return append([]byte(nil), profile...) }
