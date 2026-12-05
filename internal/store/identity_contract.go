package store

import "github.com/m7gtw/gateway/internal/identityrepo"

var _ identityrepo.Repository = (*Store)(nil)
