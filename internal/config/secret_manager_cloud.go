package config

import (
	"errors"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Cloud secret managers: AWS Secrets Manager, Google Secret
// Manager and Azure Key Vault, with the same name lookup, cache and failure
// rules as Vault and Conjur. The cloud credential comes from the gateway's
// workload identity (IRSA, Pod Identity, GKE/Azure workload identity, the
// metadata server) or the developer's CLI session, never from the store.
// This file keeps the validation of the block; the clients themselves are
// Enterprise code in ee/secretmanager.

var (
	awsRegionRE  = lazyregexp.New(`^[a-z]{2}(-[a-z]+)+-\d$`)
	gcpProjectRE = lazyregexp.New(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

func (s SecretManagerConfig) validateCloud() error {
	switch s.Kind {
	case "aws_secrets_manager":
		if !awsRegionRE.MatchString(s.Region) {
			return errors.New("secret_manager.region is required for aws_secrets_manager (for example us-east-1)")
		}
	case "gcp_secret_manager":
		if !gcpProjectRE.MatchString(s.Project) {
			return errors.New("secret_manager.project is required for gcp_secret_manager")
		}
		if s.PathPrefix != "" && strings.Contains(s.PathPrefix, "/") {
			return errors.New("secret_manager.path_prefix for gcp_secret_manager is one segment (secret IDs have no slashes)")
		}
	case "azure_key_vault":
		if s.Address == "" {
			return errors.New("secret_manager.address is the vault URL for azure_key_vault (https://<name>.vault.azure.net)")
		}
		if s.PathPrefix != "" && strings.Contains(s.PathPrefix, "/") {
			return errors.New("secret_manager.path_prefix for azure_key_vault is one segment (secret names have no slashes)")
		}
	}
	if s.Credential != "" && !map[string]bool{"auto": true, "env": true, "web_identity": true, "container": true, "cli": true, "client_secret": true, "workload_identity": true, "managed_identity": true}[s.Credential] {
		return errors.New("secret_manager.credential is not a known credential source")
	}
	return nil
}

func cloudKind(kind string) bool {
	return kind == "aws_secrets_manager" || kind == "gcp_secret_manager" || kind == "azure_key_vault"
}
