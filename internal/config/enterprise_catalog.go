package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The vendor owns commercial classification; an empty catalog chooses no cutoff.
// This is a build input, never customer-editable runtime licensing authority.
//
//go:embed edition/enterprise.json
var enterpriseCatalogJSON []byte

type EnterpriseCatalog struct {
	Version  int                 `json:"version"`
	Features map[string][]string `json:"features"`
}

var enterprisePermission = lazyregexp.New(`^[a-z][a-z_]*:(manage|write|publish|rebuild)$`)

func ParseEnterpriseCatalog(raw []byte) (EnterpriseCatalog, error) {
	invalid := errors.New("invalid enterprise build catalog")
	if len(raw) > 65536 {
		return EnterpriseCatalog{}, invalid
	}
	// Reject duplicate members before decoding typed data.
	if err := rejectDuplicateEnterpriseMembers(raw); err != nil {
		return EnterpriseCatalog{}, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var c EnterpriseCatalog
	if d.Decode(&c) != nil || c.Version != 1 || c.Features == nil {
		return EnterpriseCatalog{}, invalid
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return EnterpriseCatalog{}, invalid
	}
	for feature, permissions := range c.Features {
		if renamed, ok := RetiredFeatureID(feature); ok {
			return EnterpriseCatalog{}, fmt.Errorf("invalid enterprise build catalog: feature %s was renamed to %s", feature, renamed)
		}
		if !KnownFeature(feature) || feature == "enterprise_license" || feature == "enterprise_trial" || feature == "license_management" || len(permissions) == 0 {
			return EnterpriseCatalog{}, invalid
		}
		seen := map[string]bool{}
		for _, permission := range permissions {
			if !enterprisePermission.MatchString(permission) || seen[permission] {
				return EnterpriseCatalog{}, invalid
			}
			seen[permission] = true
		}
	}
	return c, nil
}
func rejectDuplicateEnterpriseMembers(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func() error
	value = func() error {
		t, err := d.Token()
		if err != nil {
			return err
		}
		if t == json.Delim('{') {
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return e
				}
				key, ok := k.(string)
				if !ok || seen[key] {
					return errors.New("duplicate catalog member")
				}
				seen[key] = true
				if e = value(); e != nil {
					return e
				}
			}
			_, err = d.Token()
		} else if t == json.Delim('[') {
			for d.More() {
				if err = value(); err != nil {
					return err
				}
			}
			_, err = d.Token()
		}
		return err
	}
	return value()
}
func (c EnterpriseCatalog) Protects(permission string) bool {
	for _, permissions := range c.Features {
		if slices.Contains(permissions, permission) {
			return true
		}
	}
	return false
}
func CompiledEnterpriseCatalog() (EnterpriseCatalog, error) {
	return ParseEnterpriseCatalog(enterpriseCatalogJSON)
}
