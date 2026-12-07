package gateway

// Contract check: exercise real HTTP/SQL responses and compare
// their declared status/body against OpenAPI rather than a copied fixture.
import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"os"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestQuotaContractReviewTPMOnlyIsNotFreeMeasuredUSDWithPostgres(t *testing.T) {
	for _, budget := range []bool{false, true} {
		t.Run(strconv.FormatBool(budget), func(t *testing.T) {
			db, _ := isolatedPostgresStore(t)
			base := reviewQuotaBase()
			base.Policies = base.Policies[:1]
			base.Policies[0].TPM = 1000
			base.Policies[0].BudgetUSD = "1"
			base.Rates[0].InputUSDPerMillion = "0"
			base.Rates[0].OutputUSDPerMillion = "0"
			a := reviewQuotaAdmission(1)
			a.EnforceBudget = budget
			r, err := db.ReserveQuota(context.Background(), base, a)
			if err != nil || r == nil || r.BudgetApplied != budget || (r.Rate != nil) != budget {
				t.Fatalf("admission lost monetary coverage: %+v %v", r, err)
			}
			one := int64(1)
			if err := db.SettleQuota(context.Background(), r.ID, &one, &one, true, false); err != nil {
				t.Fatal(err)
			}
			ledger, err := db.QuotaLedger(context.Background(), 50, 0)
			if err != nil || len(ledger) != 1 {
				t.Fatalf("ledger: %+v %v", ledger, err)
			}
			row := ledger[0]
			if row.BudgetApplied != budget || (row.ActualUSD != nil) != budget {
				t.Fatalf("TPM-only zero became measured USD: %+v", row)
			}
			if budget && (row.ActualUSD == nil || *row.ActualUSD != "0") {
				t.Fatal("approved explicit zero rate was lost")
			}
			body, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]json.RawMessage
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatal(err)
			}
			if string(out["budget_applied"]) != strconv.FormatBool(budget) {
				t.Fatalf("coverage absent from HTTP DTO: %s", body)
			}
			if _, exists := out["actual_usd"]; exists != budget {
				t.Fatalf("unmeasured money escaped DTO: %s", body)
			}
			if row.ReservedUSD != config.QuotaUSD(0) {
				t.Fatal("zero reservation profile changed")
			}
		})
	}
}

func TestQuotaContractReviewRatesRevertResponseWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["quota_management"] = true
	f.server.config.Store(f.server.base)
	view := adminGet(f.server, "/api/v1/admin/quota-policies", f.cookie)
	var catalog struct {
		Version int64  `json:"version"`
		Base    string `json:"base_fingerprint"`
	}
	if view.Code != 200 || json.Unmarshal(view.Body.Bytes(), &catalog) != nil {
		t.Fatalf("catalog unavailable: %d %s", view.Code, view.Body.String())
	}
	write := fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"rates":[]}`, catalog.Version, catalog.Base)
	result := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-rates", f.cookie, f.csrf, write)
	var revision struct {
		Version int64 `json:"version"`
	}
	if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &revision) != nil {
		t.Fatalf("explicit empty override failed: %d %s", result.Code, result.Body.String())
	}
	write = fmt.Sprintf(`{"version":%d,"base_fingerprint":%q}`, revision.Version, catalog.Base)
	result = adminProviderRequest(f.server, "DELETE", "/api/v1/admin/quota-rates", f.cookie, f.csrf, write)
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	operation := spec.Paths["/api/v1/admin/quota-rates"]["delete"]
	var contract struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema struct {
					Required []string `yaml:"required"`
				} `yaml:"schema"`
			} `yaml:"content"`
		} `yaml:"responses"`
	}
	if err := operation.Decode(&contract); err != nil {
		t.Fatal(err)
	}
	response, ok := contract.Responses[strconv.Itoa(result.Code)]
	if !ok {
		t.Fatalf("actual DELETE response %d absent from OpenAPI", result.Code)
	}
	if result.Code != 200 || !strings.Contains(result.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("revert success must preserve version/no-store: %d %v", result.Code, result.Header())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	required := response.Content["application/json"].Schema.Required
	if len(required) != 1 || required[0] != "version" {
		t.Fatalf("schema does not require new version: %v", required)
	}
	for _, key := range required {
		if _, exists := body[key]; !exists {
			t.Fatalf("declared required property %s missing", key)
		}
	}
	var next int64
	if json.Unmarshal(body["version"], &next) != nil || next <= revision.Version {
		t.Fatalf("revert lost concurrency cursor: %s", result.Body.String())
	}
}
