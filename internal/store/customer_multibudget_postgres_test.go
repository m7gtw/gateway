package store

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

// windowsAdmission is a customer admission with customer_budget_windows on.
func windowsAdmission(key, team, org, member string) QuotaAdmission {
	a := customerAdmission(key, team, org, "", member)
	a.CustomerBudgetWindowsEnabled = true
	return a
}

// secondReplica opens another store (its own pool) on the test's database.
func secondReplica(t *testing.T, s *Store) *Store {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(s.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := &Store{pool: pool}
	t.Cleanup(other.Close)
	return other
}

// nextDay moves the customer counters of the current UTC day back by ago
// days (a different one each call), which is exactly the ledger a day
// later: the day windows are new and every longer window keeps its spend.
// The ledger reads the database clock, which a test cannot move.
func nextDay(t *testing.T, s *Store, ago int) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), `UPDATE gateway_quota_counters SET window_start=window_start-make_interval(days=>$1) WHERE dimension='day' AND subject LIKE 'customer_%' AND window_start=date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, ago); err != nil {
		t.Fatal(err)
	}
}

// Acceptance: a member with 1 USD a day and 5 USD a month is refused
// on the day window, and after the days roll on the month window, under
// concurrent requests through two replicas, with zero overspend.
func TestMemberDayAndMonthWindowsTwoReplicasPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	// The scenario stands on one UTC day of the database clock.
	var left float64
	if err := s.pool.QueryRow(t.Context(), `SELECT extract(epoch FROM (date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC')+interval '1 day')-(clock_timestamp() AT TIME ZONE 'UTC'))`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left < 120 {
		t.Skip("within two minutes of UTC midnight: the day windows would change under the scenario")
	}
	replicas := []*Store{s, secondReplica(t, s)}
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-w", Kind: CustomerKindOrg, ID: "org-w"})
	member := putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-w", Kind: CustomerKindMember, ID: "alice", CustomerBudget: CustomerBudget{Budgets: []CustomerBudgetWindow{{BudgetUSD: "5", BudgetPeriod: "month"}, {BudgetUSD: "1", BudgetPeriod: "day"}}}})
	// Shortest period first; the single-budget fields mirror the first.
	if want := []CustomerBudgetWindow{{BudgetUSD: "1", BudgetPeriod: "day"}, {BudgetUSD: "5", BudgetPeriod: "month"}}; !reflect.DeepEqual(member.Budgets, want) || member.BudgetUSD != "1" || member.BudgetPeriod != "day" {
		t.Fatal(member.Budgets, member.BudgetUSD, member.BudgetPeriod)
	}
	q := hierarchyQuota()
	const usd = 1_000_000_000_000 // one USD in counter units
	// burst sends 16 concurrent 0.5 USD requests, alternating replicas.
	burst := func() (int, map[string]int) {
		var mu sync.Mutex
		admitted, refused := 0, map[string]int{}
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := replicas[i%2].ReserveQuota(t.Context(), q, windowsAdmission("k_backend", "acme", "org-w", "alice"))
				mu.Lock()
				defer mu.Unlock()
				var exceeded *QuotaExceeded
				switch {
				case err == nil && r != nil:
					admitted++
				case errors.As(err, &exceeded):
					refused[exceeded.PolicyID+"/"+exceeded.Dimension]++
				default:
					t.Errorf("unexpected %v %v", r, err)
				}
			}()
		}
		wg.Wait()
		return admitted, refused
	}
	total := 0
	// Days one to five: the day window admits two requests (1 USD) and
	// refuses the rest, naming itself.
	for day := 1; day <= 5; day++ {
		admitted, refused := burst()
		if admitted != 2 || refused["customer:member:day/day"] != 14 || len(refused) != 1 {
			t.Fatal("day", day, admitted, refused)
		}
		total += admitted
		if got := hierarchyCounter(t, s, config.QuotaCustomerMemberSubject, "acme/org-w/alice", "month"); got != int64(total)*usd/2 || got > 5*usd {
			t.Fatal("month counter on day", day, got)
		}
		nextDay(t, s, day)
	}
	// Day six: the day window is empty, the month window (5 USD) is full
	// and refuses every request, naming itself.
	admitted, refused := burst()
	if admitted != 0 || refused["customer:member:month/month"] != 16 || len(refused) != 1 {
		t.Fatal("day six", admitted, refused)
	}
	// Zero overspend: the month holds exactly its ceiling and no day
	// window ever held more than its own.
	if got := hierarchyCounter(t, s, config.QuotaCustomerMemberSubject, "acme/org-w/alice", "month"); got != 5*usd {
		t.Fatal("month", got)
	}
	var worstDay int64
	if err := s.pool.QueryRow(t.Context(), `SELECT max(used) FROM gateway_quota_counters WHERE subject=$1 AND subject_id='acme/org-w/alice' AND dimension='day'`, config.QuotaCustomerMemberSubject).Scan(&worstDay); err != nil || worstDay != usd {
		t.Fatal("day windows", worstDay, err)
	}
	// The status lists both windows with their own committed spend.
	detail, err := s.CustomerOrganization(t.Context(), "acme", "org-w")
	if err != nil || len(detail.Members) != 1 {
		t.Fatal(detail, err)
	}
	e := detail.Members[0].Effective
	if e == nil || len(e.Windows) != 2 || e.Windows[0].BudgetPeriod != "day" || e.Windows[0].CommittedUSD != "0" || e.Windows[1].BudgetPeriod != "month" || e.Windows[1].CommittedUSD != "5" || e.Windows[1].Source != "own" {
		t.Fatalf("%+v", e)
	}
}

// Without customer_budget_windows a level that holds several windows is
// refused, never enforced on one of them; a level with one window keeps
// its policy ID; a profile's windows are followed by its members.
func TestWindowsFlagAndProfilePostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindOrg, ID: "org-p", CustomerBudget: CustomerBudget{BudgetUSD: "100", BudgetPeriod: "month"}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindProfile, ID: "starter", CustomerBudget: CustomerBudget{Budgets: []CustomerBudgetWindow{{BudgetUSD: "0.5", BudgetPeriod: "day"}, {BudgetUSD: "2", BudgetPeriod: "month"}}}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindMember, ID: "bob", ProfileID: "starter"})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindMember, ID: "single", CustomerBudget: CustomerBudget{BudgetUSD: "0.5", BudgetPeriod: "day"}})
	q := hierarchyQuota()
	off := customerAdmission("k", "acme", "org-p", "", "bob")
	if _, err := s.ReserveQuota(t.Context(), q, off); !errors.Is(err, ErrCustomerWindowsDisabled) {
		t.Fatal("several windows with the flag off must refuse", err)
	}
	if got := hierarchyCounter(t, s, config.QuotaCustomerMemberSubject, "acme/org-p/bob", "month"); got != 0 {
		t.Fatal("a refused request charged the member", got)
	}
	// The profile's windows apply to the member.
	if r, err := s.ReserveQuota(t.Context(), q, windowsAdmission("k", "acme", "org-p", "bob")); err != nil || r == nil {
		t.Fatal(r, err)
	}
	var exceeded *QuotaExceeded
	if _, err := s.ReserveQuota(t.Context(), q, windowsAdmission("k", "acme", "org-p", "bob")); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member:day" || exceeded.Dimension != "day" {
		t.Fatal(err)
	}
	// One window: the same policy ID as before, flag on or off.
	for _, a := range []QuotaAdmission{customerAdmission("k", "acme", "org-p", "", "single"), windowsAdmission("k", "acme", "org-p", "single")} {
		_, err := s.ReserveQuota(t.Context(), q, a)
		if a.CustomerBudgetWindowsEnabled {
			if !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member" || exceeded.Dimension != "day" {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	// A client written for one budget reads a record and writes it back
	// with another budget_usd: the stale one-entry list it read does not
	// undo the change. On a level with several windows the same write is
	// refused, never dropped.
	admin := WithAuditActor(t.Context(), "bootstrap_admin")
	single, _ := s.CustomerRecordByID(t.Context(), "acme", "org-p", CustomerKindMember, "single")
	single.BudgetUSD = "3"
	sv := single.Version
	if got, err := s.PutCustomerRecord(admin, single, &sv, "req-rw"); err != nil || got.BudgetUSD != "3" || len(got.Budgets) != 1 || got.Budgets[0].BudgetUSD != "3" {
		t.Fatal(got, err)
	}
	starter, _ := s.CustomerRecordByID(t.Context(), "acme", "org-p", CustomerKindProfile, "starter")
	stale := starter
	stale.BudgetUSD = "9"
	pv := starter.Version
	if _, err := s.PutCustomerRecord(admin, stale, &pv, "req-stale"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal("a single-budget write over several windows must be refused", err)
	}
	starter, err := s.PutCustomerRecord(admin, starter, &pv, "req-same")
	if err != nil || len(starter.Budgets) != 2 {
		t.Fatal("an unchanged read must write back", starter, err)
	}
	// Reducing several windows to one: the list is the change and the
	// budget_usd read with the record is the stale side (review).
	reduced := starter
	reduced.Budgets = []CustomerBudgetWindow{{BudgetUSD: "2", BudgetPeriod: "month"}}
	pv = starter.Version
	if got, err := s.PutCustomerRecord(admin, reduced, &pv, "req-reduce"); err != nil || len(got.Budgets) != 1 || got.BudgetUSD != "2" || got.BudgetPeriod != "month" {
		t.Fatal("reducing to the month window must keep the month window", got, err)
	}
	// Two different budgets where neither is what was read, and on a
	// create: refused, never guessed.
	single, _ = s.CustomerRecordByID(t.Context(), "acme", "org-p", CustomerKindMember, "single")
	both := single
	both.BudgetUSD, both.Budgets = "7", []CustomerBudgetWindow{{BudgetUSD: "8", BudgetPeriod: "day"}}
	sv = single.Version
	if _, err := s.PutCustomerRecord(admin, both, &sv, "req-both"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal("two new budgets in one write must be refused", err)
	}
	if _, err := s.PutCustomerRecord(admin, CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindMember, ID: "fresh", CustomerBudget: CustomerBudget{BudgetUSD: "100", Budgets: []CustomerBudgetWindow{{BudgetUSD: "1", BudgetPeriod: "day"}}}}, nil, "req-fresh"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal("a create with two different budgets must be refused", err)
	}
	// The same budget in both spellings is one window.
	if got, err := s.PutCustomerRecord(admin, CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindMember, ID: "fresh", CustomerBudget: CustomerBudget{BudgetUSD: "1.0", BudgetPeriod: "day", Budgets: []CustomerBudgetWindow{{BudgetUSD: "1", BudgetPeriod: "day"}}}}, nil, "req-fresh"); err != nil || len(got.Budgets) != 1 || got.BudgetUSD != "1" {
		t.Fatal(got, err)
	}
	// A stored list that cannot be read refuses the reservation: it is
	// never enforced as one window.
	if _, err := s.pool.Exec(t.Context(), `UPDATE gateway_customer_records SET budgets='[{"budget_usd":"x","budget_period":"day"},{"budget_usd":"1","budget_period":"month"}]' WHERE team_id='acme' AND org_id='org-p' AND id='fresh'`); err != nil {
		t.Fatal(err)
	}
	if r, err := s.ReserveQuota(t.Context(), q, windowsAdmission("k", "acme", "org-p", "fresh")); err == nil || r != nil || errors.As(err, &exceeded) {
		t.Fatal("an unreadable window list must refuse the request", r, err)
	}
	if _, err := s.pool.Exec(t.Context(), `DELETE FROM gateway_customer_records WHERE team_id='acme' AND org_id='org-p' AND id='fresh'`); err != nil {
		t.Fatal(err)
	}
	// Invalid lists are refused whole.
	for name, list := range map[string][]CustomerBudgetWindow{
		"duplicate period": {{BudgetUSD: "1", BudgetPeriod: "day"}, {BudgetUSD: "2", BudgetPeriod: "day"}},
		"five windows":     {{BudgetUSD: "1", BudgetPeriod: "day"}, {BudgetUSD: "2", BudgetPeriod: "week"}, {BudgetUSD: "3", BudgetPeriod: "month"}, {BudgetUSD: "4", BudgetPeriod: "quarter"}, {BudgetUSD: "5", BudgetPeriod: "year"}},
		"zero":             {{BudgetUSD: "0", BudgetPeriod: "day"}, {BudgetUSD: "2", BudgetPeriod: "month"}},
		"bad period":       {{BudgetUSD: "1", BudgetPeriod: "hour"}},
	} {
		if _, err := s.PutCustomerRecord(WithAuditActor(t.Context(), "bootstrap_admin"), CustomerRecord{TeamID: "acme", OrgID: "org-p", Kind: CustomerKindMember, ID: "bad", CustomerBudget: CustomerBudget{Budgets: list}}, nil, "req-bad"); !errors.Is(err, ErrCustomerInvalid) {
			t.Fatal(name, err)
		}
	}
}

// An override replaces the window it names and leaves the others enforced.
func TestOverrideNamesWindowPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	admin := WithAuditActor(t.Context(), "bootstrap_admin")
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-o", Kind: CustomerKindOrg, ID: "org-o"})
	m := putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-o", Kind: CustomerKindMember, ID: "carol", CustomerBudget: CustomerBudget{Budgets: []CustomerBudgetWindow{{BudgetUSD: "0.5", BudgetPeriod: "day"}, {BudgetUSD: "1", BudgetPeriod: "month"}}}})
	q := hierarchyQuota()
	reserve := func() error {
		_, err := s.ReserveQuota(t.Context(), q, windowsAdmission("k", "acme", "org-o", "carol"))
		return err
	}
	var exceeded *QuotaExceeded
	if err := reserve(); err != nil {
		t.Fatal(err)
	}
	if err := reserve(); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member:day" {
		t.Fatal(err)
	}
	// Raising the day window admits one more; then the month refuses.
	m, err := s.SetCustomerOverride(admin, "acme", "org-o", "carol", &CustomerOverride{BudgetUSD: "3", BudgetPeriod: "day", ExpiresAt: time.Now().Add(time.Hour)}, m.Version, "req-o1")
	if err != nil || m.Override == nil || m.Override.BudgetPeriod != "day" {
		t.Fatal(m, err)
	}
	if err = reserve(); err != nil {
		t.Fatal(err)
	}
	if err = reserve(); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member:month" || exceeded.Dimension != "month" {
		t.Fatal("the month window must still hold", err)
	}
	detail, err := s.CustomerOrganization(t.Context(), "acme", "org-o")
	if err != nil {
		t.Fatal(err)
	}
	e := detail.Members[0].Effective
	if e.Source != "override" || len(e.Windows) != 2 || e.Windows[0].BudgetUSD != "3" || e.Windows[0].Source != "override" || e.Windows[1].BudgetUSD != "1" || e.Windows[1].Source != "own" {
		t.Fatalf("%+v", e)
	}
	// Raising the month window (the day's override is replaced) admits it.
	m, err = s.SetCustomerOverride(admin, "acme", "org-o", "carol", &CustomerOverride{BudgetUSD: "3", BudgetPeriod: "month", ExpiresAt: time.Now().Add(time.Hour)}, m.Version, "req-o2")
	if err != nil {
		t.Fatal(err)
	}
	if err = reserve(); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member:day" {
		t.Fatal("the day window is back to 0.5 USD", err)
	}
	// An override naming a period the member has no window in is refused
	// (it would read as applied and change nothing); so is an invalid one,
	// directly and as an approval request.
	for _, period := range []string{"lifetime", "hour"} {
		o := CustomerOverride{BudgetUSD: "50", BudgetPeriod: period, ExpiresAt: time.Now().Add(time.Hour)}
		if _, err = s.SetCustomerOverride(admin, "acme", "org-o", "carol", &o, m.Version, "req-o3"); !errors.Is(err, ErrCustomerInvalid) {
			t.Fatal(period, err)
		}
		if _, err = s.RequestCustomerOverride(admin, "acme", "org-o", "carol", o, time.Hour, "req-o3r"); !errors.Is(err, ErrCustomerInvalid) {
			t.Fatal("request", period, err)
		}
	}
	// An expired override on a member with several windows: both windows
	// are back to their own ceilings.
	if _, err = s.pool.Exec(t.Context(), `UPDATE gateway_customer_records SET override_expires_at=clock_timestamp()-interval '1 second' WHERE org_id='org-o' AND id='carol'`); err != nil {
		t.Fatal(err)
	}
	detail, err = s.CustomerOrganization(t.Context(), "acme", "org-o")
	if e := detail.Members[0].Effective; err != nil || e.Source != "own" || e.Windows[0].BudgetUSD != "0.5" || e.Windows[1].BudgetUSD != "1" {
		t.Fatalf("%+v %v", e, err)
	}
	if err = reserve(); !errors.As(err, &exceeded) {
		t.Fatal("after the override expired the member is over both windows", err)
	}
	// The window an override names is removed afterwards: the override
	// changes nothing and the remaining window keeps its own ceiling.
	m, _ = s.CustomerRecordByID(t.Context(), "acme", "org-o", CustomerKindMember, "carol")
	m, err = s.SetCustomerOverride(admin, "acme", "org-o", "carol", &CustomerOverride{BudgetUSD: "50", BudgetPeriod: "day", ExpiresAt: time.Now().Add(time.Hour)}, m.Version, "req-o5")
	if err != nil {
		t.Fatal(err)
	}
	m.Budgets, m.BudgetUSD, m.BudgetPeriod = []CustomerBudgetWindow{{BudgetUSD: "1", BudgetPeriod: "month"}, {BudgetUSD: "9", BudgetPeriod: "year"}}, "", ""
	mv := m.Version
	if _, err = s.PutCustomerRecord(admin, m, &mv, "req-o6"); err != nil {
		t.Fatal(err)
	}
	a := windowsAdmission("k", "acme", "org-o", "carol")
	a.CalendarBudgetsEnabled = true
	if _, err = s.ReserveQuota(t.Context(), q, a); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member:month" {
		t.Fatal("an override whose window is gone must change nothing", err)
	}
	// A member without a budget: an override with a period is its one
	// hard ceiling, counted in that period.
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-o", Kind: CustomerKindMember, ID: "free"})
	free, _ := s.CustomerRecordByID(t.Context(), "acme", "org-o", CustomerKindMember, "free")
	if _, err = s.SetCustomerOverride(admin, "acme", "org-o", "free", &CustomerOverride{BudgetUSD: "0.5", BudgetPeriod: "day", ExpiresAt: time.Now().Add(time.Hour)}, free.Version, "req-o7"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveQuota(t.Context(), q, windowsAdmission("k", "acme", "org-o", "free")); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveQuota(t.Context(), q, windowsAdmission("k", "acme", "org-o", "free")); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member" || exceeded.Dimension != "day" {
		t.Fatal("the override is a hard day ceiling", err)
	}
}

// Export and import round-trip several windows, into another team.
func TestImportExportWindowsPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	admin := WithAuditActor(t.Context(), "bootstrap_admin")
	windows := []CustomerBudgetWindow{{BudgetUSD: "1", BudgetPeriod: "day"}, {BudgetUSD: "5", BudgetPeriod: "month"}, {BudgetUSD: "50", BudgetPeriod: "lifetime"}}
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-x", Kind: CustomerKindOrg, ID: "org-x", CustomerBudget: CustomerBudget{Budgets: windows[:2]}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-x", Kind: CustomerKindProfile, ID: "starter", CustomerBudget: CustomerBudget{Budgets: windows}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-x", Kind: CustomerKindTeam, ID: "eng", CustomerBudget: CustomerBudget{BudgetUSD: "9", BudgetPeriod: "month"}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-x", Kind: CustomerKindMember, ID: "alice", CustomerTeam: "eng", CustomerBudget: CustomerBudget{Budgets: windows[1:]}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-x", Kind: CustomerKindMember, ID: "bob", ProfileID: "starter"})
	doc, err := s.ExportCustomerOrganization(t.Context(), "acme", "org-x")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(doc.Profiles[0].Budgets, windows) || !reflect.DeepEqual(doc.Organization.Budgets, windows[:2]) || len(doc.Teams[0].Budgets) != 1 {
		t.Fatalf("%+v", doc)
	}
	res, err := s.ImportCustomerOrganization(admin, "beta", *doc, "create", "req-import")
	if err != nil || res.Created != 5 {
		t.Fatal(res, err)
	}
	again, err := s.ExportCustomerOrganization(t.Context(), "beta", "org-x")
	if err != nil {
		t.Fatal(err)
	}
	doc.Team, again.Team, doc.ExportedAt, again.ExportedAt = "", "", time.Time{}, time.Time{}
	for _, d := range []*CustomerExport{doc, again} {
		d.Organization.TeamID = ""
		for _, list := range [][]CustomerRecord{d.Profiles, d.Teams, d.Members} {
			for i := range list {
				list[i].TeamID = ""
			}
		}
	}
	if !reflect.DeepEqual(doc, again) {
		t.Fatalf("round trip differs:\n%+v\n%+v", doc, again)
	}
	// The imported windows are enforced in the destination team.
	q := hierarchyQuota()
	var exceeded *QuotaExceeded
	for i := 0; i < 2; i++ {
		if _, err = s.ReserveQuota(t.Context(), q, windowsAdmission("k", "beta", "org-x", "bob")); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err = s.ReserveQuota(t.Context(), q, windowsAdmission("k", "beta", "org-x", "bob")); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member:day" {
		t.Fatal(err)
	}
	// A document with an invalid window list writes nothing.
	bad := *doc
	bad.Organization.ID = "org-y"
	bad.Members = []CustomerRecord{{ID: "zed", CustomerBudget: CustomerBudget{Budgets: []CustomerBudgetWindow{{BudgetUSD: "1", BudgetPeriod: "day"}, {BudgetUSD: "1", BudgetPeriod: "day"}}}}}
	if _, err = s.ImportCustomerOrganization(admin, "beta", bad, "create", "req-bad"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal(err)
	}
	if _, err = s.CustomerRecordByID(t.Context(), "beta", "org-y", CustomerKindOrg, "org-y"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatal("a refused import wrote the organization", err)
	}
}

// by=model and by=day,model match the structured usage query on the same
// events, and never count another operator team's customers.
func TestUsageByModelMatchesUsageQueryPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC().Add(-2 * time.Hour)
	tokens := func(n int64) *int64 { return &n }
	n := 0
	event := func(team, org, member, model string, when time.Time, in, out int64) {
		n++
		e := UsageEvent{At: when, RequestID: fmt.Sprintf("multi-budget-r%d", n), TraceID: fmt.Sprintf("multi-budget-t%d", n), Principal: "p", KeyID: "k", Team: team, Operation: "chat", Model: model, Status: 200, InputTokens: tokens(in), OutputTokens: tokens(out), CustomerOrg: org, CustomerMember: member}
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	yesterday := at.Add(-24 * time.Hour)
	event("acme", "org-1", "alice", "fast-chat", at, 10, 5)
	event("acme", "org-1", "bob", "fast-chat", at, 20, 7)
	event("acme", "org-1", "alice", "smart-chat", at, 100, 50)
	event("acme", "org-1", "alice", "smart-chat", yesterday, 1, 1)
	event("acme", "org-2", "zed", "fast-chat", at, 3, 3)
	// Another operator team with the same customer IDs, and a request
	// that names no customer: neither is the team's customer usage.
	event("beta", "org-1", "alice", "fast-chat", at, 1000, 1000)
	event("acme", "", "", "fast-chat", at, 500, 500)
	from, to := yesterday.Add(-time.Hour), at.Add(time.Hour)
	report, err := s.CustomerUsage(ctx, CustomerUsageFilter{From: from, To: to, Team: "acme", By: "model"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][3]int64{}
	for _, r := range report.Rows {
		if r.Day != nil || r.Member != "" {
			t.Fatal("by=model groups by organization and model only", r)
		}
		got[r.Org+"/"+r.Model] = [3]int64{r.Requests, r.InputTokens, r.OutputTokens}
	}
	want := map[string][3]int64{"org-1/fast-chat": {2, 30, 12}, "org-1/smart-chat": {2, 101, 51}, "org-2/fast-chat": {1, 3, 3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	res, err := s.UsageQuery(ctx, UsageQuery{From: from, To: to, GroupBy: []string{"customer_org", "model"}, Metrics: []string{"calls", "input_tokens", "output_tokens"}, Filters: map[string][]string{"team": {"acme"}}, NonEmpty: []string{"customer_org"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	structured := map[string][3]int64{}
	for _, row := range res.Rows {
		structured[fmt.Sprint(row[0])+"/"+fmt.Sprint(row[1])] = [3]int64{row[2].(int64), row[3].(int64), row[4].(int64)}
	}
	if !reflect.DeepEqual(structured, got) {
		t.Fatalf("customer usage by model %v differs from the structured usage query %v", got, structured)
	}
	// by=day,model of one organization: one row per UTC day and model.
	daily, err := s.CustomerUsage(ctx, CustomerUsageFilter{From: from, To: to, Team: "acme", Org: "org-1", By: "day,model"})
	if err != nil || len(daily.Rows) != 3 {
		t.Fatal(daily, err)
	}
	var sum int64
	for _, r := range daily.Rows {
		if r.Day == nil || r.Model == "" || r.Org != "org-1" {
			t.Fatal(r)
		}
		sum += r.InputTokens
	}
	// Newest day first, then model: a report cut at the row bound keeps
	// the recent days.
	if sum != 131 || daily.Rows[0].Model != "fast-chat" || daily.Rows[0].InputTokens != 30 || daily.Rows[2].Model != "smart-chat" || daily.Rows[2].InputTokens != 1 || !daily.Rows[2].Day.Before(*daily.Rows[0].Day) {
		t.Fatal("newest day first, then model", daily.Rows, sum)
	}
	if _, err = s.CustomerUsage(ctx, CustomerUsageFilter{From: from, To: to, Team: "acme", By: "model,day"}); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal(err)
	}
}

// Organization auto-registration: once under concurrency, with the default
// profile, capped per team, audited, and never across operator teams.
func TestAutoRegisterOrganizationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	auto := CustomerAutoOrganization{Budget: CustomerBudget{BudgetUSD: "1", BudgetPeriod: "day"}, Profile: CustomerRecord{ID: "default", CustomerBudget: CustomerBudget{BudgetUSD: "0.5", BudgetPeriod: "day"}}, Max: 2}
	// An organization is never registered without a hard ceiling of its
	// own, whatever the caller validated.
	for name, b := range map[string]CustomerBudget{"none": {}, "zero": {BudgetUSD: "0"}, "soft": {BudgetUSD: "1", SoftBudget: true}} {
		bad := auto
		bad.Budget = b
		if ok, err := s.AutoRegisterCustomerOrganization(ctx, "acme", "uncapped", bad, "req-uncapped"); !errors.Is(err, ErrCustomerInvalid) || ok {
			t.Fatal(name, ok, err)
		}
	}
	if _, err := s.CustomerRecordByID(ctx, "acme", "uncapped", CustomerKindOrg, "uncapped"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatal("an organization without a ceiling was registered", err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.AutoRegisterCustomerOrganization(ctx, "acme", "new-co", auto, "req-auto")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if ok {
				created++
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatal("registered", created)
	}
	org, err := s.CustomerRecordByID(ctx, "acme", "new-co", CustomerKindOrg, "new-co")
	if err != nil || !org.AutoRegistered || org.ProfileID != "default" || org.BudgetUSD != "1" || org.BudgetPeriod != "day" || org.SoftBudget {
		t.Fatal(org, err)
	}
	profile, err := s.CustomerRecordByID(ctx, "acme", "new-co", CustomerKindProfile, "default")
	if err != nil || profile.BudgetUSD != "0.5" || profile.BudgetPeriod != "day" {
		t.Fatal(profile, err)
	}
	// A member auto-registered into it follows the default profile.
	if ok, err := s.AutoRegisterCustomerMember(ctx, "acme", "new-co", "", "dora", "req-m"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	q := hierarchyQuota()
	if _, err = s.ReserveQuota(ctx, q, customerAdmission("k", "acme", "new-co", "", "dora")); err != nil {
		t.Fatal(err)
	}
	var exceeded *QuotaExceeded
	if _, err = s.ReserveQuota(ctx, q, customerAdmission("k", "acme", "new-co", "", "dora")); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member" {
		t.Fatal(err)
	}
	// The organization's own ceiling (1 USD a day) holds over its members
	// together: a second member spends its 0.5 USD, a third is refused by
	// the organization.
	for _, m := range []string{"eve", "fay"} {
		if ok, err := s.AutoRegisterCustomerMember(ctx, "acme", "new-co", "", m, "req-"+m); err != nil || !ok {
			t.Fatal(m, ok, err)
		}
	}
	if _, err = s.ReserveQuota(ctx, q, customerAdmission("k", "acme", "new-co", "", "eve")); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveQuota(ctx, q, customerAdmission("k", "acme", "new-co", "", "fay")); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:org" {
		t.Fatal("the organization ceiling must refuse", err)
	}
	if got := hierarchyCounter(t, s, config.QuotaCustomerOrgSubject, "acme/new-co", "day"); got != 1_000_000_000_000 {
		t.Fatal("organization counter", got)
	}
	// Organizations registered by hand do not count toward the cap.
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "manual", Kind: CustomerKindOrg, ID: "manual"})
	if ok, err := s.AutoRegisterCustomerOrganization(ctx, "acme", "second", auto, "req-2"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.AutoRegisterCustomerOrganization(ctx, "acme", "third", auto, "req-3"); !errors.Is(err, ErrCustomerAutoCap) || ok {
		t.Fatal("the cap of two must hold", ok, err)
	}
	if _, err = s.CustomerRecordByID(ctx, "acme", "third", CustomerKindOrg, "third"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatal(err)
	}
	// An existing organization (also a manual one) is left untouched.
	if ok, err := s.AutoRegisterCustomerOrganization(ctx, "acme", "manual", auto, "req-4"); err != nil || ok {
		t.Fatal(ok, err)
	}
	// Another operator team has its own cap and its own organization of
	// the same ID; acme's stays as it was.
	if ok, err := s.AutoRegisterCustomerOrganization(ctx, "beta", "new-co", auto, "req-b"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err = s.ResolveCustomer(ctx, "beta", CustomerIdentity{Org: "new-co", Member: "dora"}); !errors.Is(err, ErrCustomerUnknown) {
		t.Fatal("acme's member must not exist under beta", err)
	}
	if _, err = s.ResolveCustomer(ctx, "gamma", CustomerIdentity{Org: "new-co"}); !errors.Is(err, ErrCustomerUnknown) {
		t.Fatal(err)
	}
	var audits int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='customer.org.auto_register' AND actor='system:customer-auto-register' AND target_id NOT LIKE 'gamma/%'`).Scan(&audits); err != nil || audits != 3 {
		t.Fatal("each registration is audited once", audits, err)
	}
	// The cap under concurrent first requests of different organizations:
	// gamma may hold three, twelve arrive at once, exactly three register.
	three := auto
	three.Max = 3
	var capped, raced int
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.AutoRegisterCustomerOrganization(ctx, "gamma", fmt.Sprintf("org-%d", i), three, "req-race")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case ok && err == nil:
				raced++
			case errors.Is(err, ErrCustomerAutoCap):
				capped++
			default:
				t.Error(ok, err)
			}
		}()
	}
	wg.Wait()
	var stored int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_customer_records WHERE team_id='gamma' AND kind='org'`).Scan(&stored); err != nil || raced != 3 || capped != 9 || stored != 3 {
		t.Fatal("the cap must hold under concurrency", raced, capped, stored, err)
	}
	// Invalid input registers nothing.
	if ok, err := s.AutoRegisterCustomerOrganization(ctx, "acme", "bad/id", auto, "req-5"); err == nil || ok {
		t.Fatal(ok, err)
	}
}
