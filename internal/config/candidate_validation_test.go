package config

import "testing"

func TestCandidateValidationDoesNotInstallCredentialPolicy(t *testing.T) {
	previousFiles, previousManager := secretFiles.Load(), activeSecretManager.Load()
	t.Cleanup(func() { secretFiles.Store(previousFiles); activeSecretManager.Store(previousManager) })
	// A process may already have a resolver owned by its boot configuration.
	// Even an invalid candidate must not clear or replace that installation.
	installed := &secretManager{}
	for _, enabled := range []bool{false, true} {
		secretFiles.Store(!enabled)
		activeSecretManager.Store(installed)
		candidate := &Config{Version: 0, Features: map[string]bool{"secret_files": enabled, "secret_manager": false}}
		if candidate.ValidateCandidate() == nil {
			t.Fatal("invalid candidate unexpectedly passed")
		}
		if secretFiles.Load() != !enabled || activeSecretManager.Load() != installed {
			t.Fatal("prospective validation installed credential policy")
		}
	}
}
