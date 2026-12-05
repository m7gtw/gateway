package identityrepo

import "github.com/m7gtw/gateway/internal/config"

type CustomRoleView struct {
	config.CustomRole
	Source   string `json:"source"`
	Declared bool   `json:"declared"`
}
type CustomRoleBindingView struct {
	UserID      string  `json:"user_id"`
	RoleID      *string `json:"role_id"`
	Source      string  `json:"source"`
	Declared    bool    `json:"declared"`
	UserVersion int64   `json:"user_version"`
}
type CustomRoleCatalog struct {
	Version               int64                         `json:"version"`
	BaseFingerprint       string                        `json:"base_fingerprint"`
	StoredBaseFingerprint string                        `json:"stored_base_fingerprint"`
	BaseMismatch          bool                          `json:"base_mismatch"`
	Roles                 []CustomRoleView              `json:"roles"`
	Bindings              []CustomRoleBindingView       `json:"bindings"`
	PermissionCatalog     []config.CustomRolePermission `json:"permission_catalog"`
}
