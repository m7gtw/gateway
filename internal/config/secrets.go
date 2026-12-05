package config

import (
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/securefile"
)

// secretFiles enables the <NAME>_FILE convention (Docker/Kubernetes secrets,
// Vault Agent and CSI drivers). It is a boot flag: Validate sets it from the
// configuration before any credential is read.
var secretFiles atomic.Bool

const secretFileTTL = 10 * time.Second

type cachedSecret struct {
	value  string
	readAt time.Time
}

var secretCache sync.Map // path -> cachedSecret

// Secret returns the credential named by an environment variable. When the
// variable is empty and secret_files is on, it reads the file named by
// <NAME>_FILE, re-checking it every few seconds so a rotated file is picked up
// without a restart. A file that cannot be read yields "", which every caller
// already treats as a missing credential (fail closed).
func Secret(name string) string {
	if name == "" {
		return ""
	}
	if v := os.Getenv(name); v != "" {
		return v
	}
	path := ""
	if secretFiles.Load() {
		path = os.Getenv(name + "_FILE")
	}
	if path == "" {
		// A declared file is the operator's choice; only an undeclared
		// credential falls to the secret manager.
		if m := activeSecretManager.Load(); m != nil {
			return m.get(name)
		}
		return ""
	}
	now := time.Now()
	if cached, ok := secretCache.Load(path); ok && now.Sub(cached.(cachedSecret).readAt) < secretFileTTL {
		return cached.(cachedSecret).value
	}
	value, err := readSecretFile(path)
	if err != nil {
		secretCache.Delete(path)
		return ""
	}
	secretCache.Store(path, cachedSecret{value: value, readAt: now})
	return value
}

// readSecretFile uses the same bounded regular-file reader as mounted
// certificates: a FIFO or device cannot block the caller, and on Windows the
// file must be protected from untrusted accounts.
func readSecretFile(path string) (string, error) {
	raw, err := securefile.Read(path, 64<<10)
	if err != nil {
		return "", err
	}
	// Tools commonly append one trailing newline; interior content is kept.
	return strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r"), nil
}
