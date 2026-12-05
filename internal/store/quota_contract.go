package store

import "github.com/m7gtw/gateway/internal/quotarepo"

var _ quotarepo.Repository = (*Store)(nil)
