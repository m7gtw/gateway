package store

import (
	"github.com/m7gtw/gateway/internal/usagerepo"
	"strings"
)

var _ usagerepo.Repository = (*Store)(nil)

func nonfiniteValuation(v *UsageValuation) bool {
	if v == nil {
		return false
	}
	amounts := []*string{v.AmountUSD, v.InputAmountUSD, v.OutputAmountUSD}
	for _, l := range v.Lines {
		amounts = append(amounts, l.AmountUSD)
	}
	for _, p := range amounts {
		if p == nil {
			continue
		}
		s := strings.TrimSpace(*p)
		s = strings.TrimLeft(s, "+-")
		switch strings.ToLower(s) {
		case "nan", "inf", "infinity":
			return true
		}
	}
	return false
}
