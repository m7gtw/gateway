package usagerepo

import (
	"errors"
	cr "github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/durability"
	"time"
)

var ErrConflict = cr.ErrConflict
var ErrUnavailable = durability.ErrUnavailable
var ErrReceiptNotFound = errors.New("durable usage receipt not found")

const DurableUsageLease = 5 * time.Minute
