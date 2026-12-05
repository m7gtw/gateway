package store

import "testing"

// V-401: folded overruns never mix policy subjects: the fold key names the
// set of subjects a reservation was charged to, in any order.
func TestQuotaOverrunSubjects(t *testing.T) {
	team := quotaCharge{Subject: "team", SubjectID: "a", Dimension: "tokens"}
	key := quotaCharge{Subject: "key", SubjectID: "k1", Dimension: "tokens"}
	money := quotaCharge{Subject: "team", SubjectID: "a", Dimension: "usd_month"}
	if quotaOverrunSubjects([]quotaCharge{team, key}) != quotaOverrunSubjects([]quotaCharge{key, team, money}) {
		t.Fatal("the same subjects in another order or dimension folded apart")
	}
	other := quotaCharge{Subject: "team", SubjectID: "b", Dimension: "tokens"}
	if quotaOverrunSubjects([]quotaCharge{team, key}) == quotaOverrunSubjects([]quotaCharge{other, key}) {
		t.Fatal("two teams folded together")
	}
	if quotaOverrunSubjects([]quotaCharge{team}) == quotaOverrunSubjects([]quotaCharge{team, key}) {
		t.Fatal("a key's overrun folded with its team's alone")
	}
}
