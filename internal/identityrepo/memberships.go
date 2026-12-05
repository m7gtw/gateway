package identityrepo

func (u *ConsoleUser) FillMemberships(role string, roles map[string]string) {
	u.AdminTeamIDs, u.Memberships = []string{}, []Membership{}
	for _, teamID := range u.TeamIDs {
		r := MembershipRole(role, roles, teamID)
		u.Memberships = append(u.Memberships, Membership{TeamID: teamID, Role: r})
		if r == "admin" {
			u.AdminTeamIDs = append(u.AdminTeamIDs, teamID)
		}
	}
}

func MembershipRole(role string, roles map[string]string, teamID string) string {
	if r, ok := roles[teamID]; ok {
		return r
	}
	if role == "team_admin" {
		return "admin"
	}
	return "member"
}
