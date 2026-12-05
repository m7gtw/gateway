package store

import (
	"errors"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A per-model allowance is reserved atomically with the other
// customer levels: concurrent requests of two members never pass the
// organization's allowance for the model, every refusal names the
// allowance's fallback alias, other models are not charged to it, and the
// member's profile allowance and token ceiling are followed live.
func TestCustomerModelAllowancesConcurrentPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-1", Kind: CustomerKindOrg, ID: "org-1", ModelAllowances: []CustomerModelAllowance{{Model: "public", BudgetUSD: "1.5", BudgetPeriod: "day", FallbackModel: "cheap"}}})
	for _, m := range []string{"alice", "bob"} {
		putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-1", Kind: CustomerKindMember, ID: m})
	}
	q := hierarchyQuota()
	var mu sync.Mutex
	admitted, refused := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		member := []string{"alice", "bob"}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.ReserveQuota(t.Context(), q, customerAdmission("k", "acme", "org-1", "", member))
			mu.Lock()
			defer mu.Unlock()
			var exceeded *QuotaExceeded
			switch {
			case err == nil && r != nil:
				admitted++
			case errors.As(err, &exceeded) && exceeded.PolicyID == "customer:model:org" && exceeded.Fallback == "cheap":
				refused++
			default:
				t.Errorf("unexpected %v %v", r, err)
			}
		}()
	}
	wg.Wait()
	// 0.5 USD each: the 1.5 USD allowance admits exactly three.
	if admitted != 3 || refused != 9 {
		t.Fatal(admitted, refused)
	}
	if got := hierarchyCounter(t, s, config.QuotaCustomerModelSubject, "acme/org-1#org#public", "day"); got != 1_500_000_000_000 {
		t.Fatal("allowance counter", got)
	}
	// Another model is not charged to the allowance.
	other := customerAdmission("k", "acme", "org-1", "", "alice")
	other.Model = "cheap"
	if r, err := s.ReserveQuota(t.Context(), q, other); err != nil || r == nil {
		t.Fatal("another model must pass", err)
	}
	// A profile's allowance and token ceiling apply to its members live.
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindOrg, ID: "org-2"})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindProfile, ID: "starter", CustomerBudget: CustomerBudget{BudgetUSD: "100"}, TPM: 400_000})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindMember, ID: "carol", ProfileID: "starter"})
	_, err := s.ReserveQuota(t.Context(), q, customerAdmission("k", "acme", "org-2", "", "carol"))
	var exceeded *QuotaExceeded
	if !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member" || exceeded.Dimension != "tokens" || exceeded.Fallback != "" {
		t.Fatal("profile TPM must refuse 500,000 tokens", err)
	}
	if _, err := s.PutCustomerRecord(WithAuditActor(t.Context(), "bootstrap_admin"), CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindMember, ID: "dup", ModelAllowances: []CustomerModelAllowance{{Model: "a", BudgetUSD: "1"}, {Model: "a", BudgetUSD: "2"}}}, nil, "r"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal("duplicate model allowance accepted", err)
	}
	if _, err := s.PutCustomerRecord(WithAuditActor(t.Context(), "bootstrap_admin"), CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindMember, ID: "self", ModelAllowances: []CustomerModelAllowance{{Model: "a", BudgetUSD: "1", FallbackModel: "a"}}}, nil, "r"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal("self fallback accepted", err)
	}
}
