package identityrepo

import "context"

type membershipRolesKey struct{}

func WithMembershipRoles(ctx context.Context) context.Context {
	return context.WithValue(ctx, membershipRolesKey{}, true)
}
func MembershipRolesEnabled(ctx context.Context) bool {
	v, _ := ctx.Value(membershipRolesKey{}).(bool)
	return v
}
