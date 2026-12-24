package identityrepo

import (
	"strings"
	"unicode/utf8"
)

func ValidateInventoryFilter(kind string, f InventoryFilter) error {
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || f.Offset > 10000 || len(f.Search) > 128 || !utf8.ValidString(f.Search) || strings.ContainsRune(f.Search, 0) || len(f.TeamID) > 128 || !utf8.ValidString(f.TeamID) || strings.ContainsRune(f.TeamID, 0) {
		return ErrInventoryFilter
	}
	validSort := f.Sort == "" || f.Sort == "created_at" || f.Sort == "name" || f.Sort == "id" ||
		(kind == "keys" && f.Sort == "updated_at")
	if !validSort || (f.Order != "" && f.Order != "asc" && f.Order != "desc") {
		return ErrInventoryFilter
	}
	if f.OrganizationID != "" && (kind == "users" || !validInventoryID(f.OrganizationID)) {
		return ErrInventoryFilter
	}
	for _, id := range []string{f.ProjectID, f.OwnerID, f.CreatedBy} {
		if id != "" && (kind != "keys" || !validInventoryID(id)) {
			return ErrInventoryFilter
		}
	}
	var statuses string
	switch kind {
	case "keys":
		statuses = "|active|revoked|expired|deleted|all|"
		if (f.Kind != "" && f.Kind != "virtual" && f.Kind != "service_account") || f.Source != "" || f.Role != "" {
			return ErrInventoryFilter
		}
	case "teams":
		statuses = "|active|deleted|all|"
		if (f.Source != "" && f.Source != "yaml" && f.Source != "console") || f.Kind != "" || f.Role != "" {
			return ErrInventoryFilter
		}
	case "users":
		statuses = "|active|disabled|all|"
		if (f.Role != "" && !inventoryEnum(f.Role, "|admin|viewer|operator|user|team_admin|team_viewer|")) || f.Kind != "" || f.Source != "" {
			return ErrInventoryFilter
		}
	default:
		return ErrInventoryFilter
	}
	if f.Status != "" && !inventoryEnum(f.Status, statuses) {
		return ErrInventoryFilter
	}
	return nil
}

func validInventoryID(id string) bool {
	return len(id) <= 128 && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

func inventoryEnum(value, choices string) bool {
	for _, choice := range strings.Split(choices, "|") {
		if value == choice {
			return true
		}
	}
	return false
}

func ValidateWorkloadFilter(f WorkloadFilter) error {
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || f.Offset > 10000 || len(f.Search) > 128 || strings.ContainsRune(f.Search, 0) || (f.Team != "" && !safeTeamFilter(f.Team)) {
		return ErrInventoryFilter
	}
	if f.Status != "active" && f.Status != "disabled" && f.Status != "all" {
		return ErrInventoryFilter
	}
	return nil
}

func safeTeamFilter(team string) bool {
	return len(team) <= 64 && !strings.ContainsAny(team, " \t\r\n\x00")
}
