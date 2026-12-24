package config

import (
	"fmt"
	"strings"
)

// Budget policies over an explicit subject list, and the membership
// subject (quota_subject_lists and membership_budgets).
//
// A list policy (subject "subjects") names up to QuotaMaxListSubjects
// subjects of the kinds key, team, user, project and membership. It is a
// reusable set of limits: each listed subject has its own counter, exactly
// as if the policy had been written once per subject, so a request is
// charged on the counter of every listed subject it belongs to. Mixing
// kinds stays unambiguous because a counter is identified by its kind and
// ID. A membership is one user within one team ("<user>/<team>"): its
// counter counts only that user's requests through keys of that team.

// QuotaSubjectListSubject is the subject of a policy over an explicit
// subject list.
const QuotaSubjectListSubject = "subjects"

// MembershipSubject is a user within one team.
const MembershipSubject = "membership"

// QuotaMaxListSubjects bounds one list policy.
const QuotaMaxListSubjects = 256

// QuotaSubjectRef is one listed subject.
type QuotaSubjectRef struct {
	Subject string `yaml:"subject" json:"subject"`
	ID      string `yaml:"id" json:"id"`
}

// quotaListKinds are the subject kinds a list may name.
var quotaListKinds = map[string]bool{"key": true, "team": true, "user": true, "project": true, MembershipSubject: true}

// MembershipCounterID is the counter of a user within one team.
func MembershipCounterID(user, team string) string {
	if user == "" || team == "" {
		return ""
	}
	return user + "/" + team
}

// SplitMembership is the user and team of a membership subject ID.
func SplitMembership(id string) (string, string, bool) {
	user, team, ok := strings.Cut(id, "/")
	return user, team, ok && quotaID.MatchString(user) && quotaID.MatchString(team)
}

// validQuotaListRef checks one listed subject.
func validQuotaListRef(r QuotaSubjectRef) bool {
	if !quotaListKinds[r.Subject] {
		return false
	}
	if r.Subject == MembershipSubject {
		_, _, ok := SplitMembership(r.ID)
		return ok
	}
	if r.Subject == "project" {
		_, _, ok := SplitProject(r.ID)
		return ok
	}
	return quotaID.MatchString(r.ID)
}

// validateQuotaSubjectList checks the list fields of one policy. It runs
// before the generic subject checks, which a list policy skips.
func validateQuotaSubjectList(p QuotaPolicy) error {
	if p.Subject != QuotaSubjectListSubject {
		if len(p.Subjects) > 0 {
			return fmt.Errorf("quota policy %q: subjects requires subject %q", p.ID, QuotaSubjectListSubject)
		}
		return nil
	}
	if p.SubjectID != "" || len(p.Subjects) < 1 || len(p.Subjects) > QuotaMaxListSubjects || p.Child != nil {
		return fmt.Errorf("quota policy %q: a subject list takes 1-%d subjects, no subject_id and no per-child template", p.ID, QuotaMaxListSubjects)
	}
	seen := map[string]bool{}
	for _, r := range p.Subjects {
		if !validQuotaListRef(r) || seen[r.Subject+"\x00"+r.ID] {
			return fmt.Errorf("quota policy %q: listed subjects must be unique key, team, user, project or membership (<user>/<team>) with canonical IDs", p.ID)
		}
		seen[r.Subject+"\x00"+r.ID] = true
	}
	return nil
}

// ExpandQuotaSubjects replaces each list policy by one policy per listed
// subject, with the same ID and limits: each subject then has its own
// counters. Other policies are returned unchanged.
func ExpandQuotaSubjects(policies []QuotaPolicy) []QuotaPolicy {
	expand := false
	for _, p := range policies {
		if p.Subject == QuotaSubjectListSubject {
			expand = true
			break
		}
	}
	if !expand {
		return policies
	}
	out := make([]QuotaPolicy, 0, len(policies))
	for _, p := range policies {
		if p.Subject != QuotaSubjectListSubject {
			out = append(out, p)
			continue
		}
		for _, r := range p.Subjects {
			one := p
			one.Subject, one.SubjectID, one.Subjects = r.Subject, r.ID, nil
			out = append(out, one)
		}
	}
	return out
}

// QuotaPolicySubjects is every subject a policy names: its listed subjects,
// or its one subject.
func QuotaPolicySubjects(p QuotaPolicy) []QuotaSubjectRef {
	if p.Subject == QuotaSubjectListSubject {
		return append([]QuotaSubjectRef(nil), p.Subjects...)
	}
	return []QuotaSubjectRef{{Subject: p.Subject, ID: p.SubjectID}}
}

// QuotaPolicyUsesSubject reports whether a policy names a subject kind,
// alone or in its list.
func QuotaPolicyUsesSubject(p QuotaPolicy, subject string) bool {
	for _, r := range QuotaPolicySubjects(p) {
		if r.Subject == subject {
			return true
		}
	}
	return false
}

// validateQuotaSubjectFeatures refuses list and membership policies while
// their flags are off.
func validateQuotaSubjectFeatures(policies []QuotaPolicy, features map[string]bool) error {
	for _, p := range policies {
		if p.Subject == QuotaSubjectListSubject && !features["quota_subject_lists"] {
			return fmt.Errorf("quota policy %q: subject lists require quota_subject_lists", p.ID)
		}
		if QuotaPolicyUsesSubject(p, MembershipSubject) && !features["membership_budgets"] {
			return fmt.Errorf("quota policy %q: membership subjects require membership_budgets", p.ID)
		}
		if len(p.Clients) > 0 && !features[AIToolBudgetsFlag] {
			return fmt.Errorf("quota policy %q: clients requires %s", p.ID, AIToolBudgetsFlag)
		}
	}
	return nil
}
