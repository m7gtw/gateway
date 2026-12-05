package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"testing"
)

func TestControlContractAliasesPreserveActorAndDenialIdentity(t *testing.T) {
	nativeContext := controlrepo.WithAuditActor(context.Background(), "named-native-admin")
	if auditActor(nativeContext) != "named-native-admin" {
		t.Fatal("PostgreSQL lost a neutral audit principal")
	}
	legacyContext := WithAuditActor(context.Background(), "named-existing-admin")
	if controlrepo.AuditActor(legacyContext) != "named-existing-admin" {
		t.Fatal("native storage lost the existing principal")
	}
	if controlrepo.AuditActor(WithAuditActor(context.Background(), "")) != "bootstrap_admin" {
		t.Fatal("bootstrap principal changed")
	}
	for _, pair := range [][2]error{{ErrConflict, controlrepo.ErrConflict}, {ErrTeamForbidden, controlrepo.ErrTeamForbidden}, {ErrModelInUse, controlrepo.ErrModelInUse}, {ErrProviderNotFound, controlrepo.ErrProviderNotFound}} {
		if !errors.Is(pair[0], pair[1]) || !errors.Is(pair[1], pair[0]) {
			t.Fatal("engine-neutral alias changed errors.Is")
		}
	}
	if !errors.Is(ErrActionNotDelegated, controlrepo.ErrTeamForbidden) {
		t.Fatal("existing delegated-access denial lost its wrapped identity")
	}
}
