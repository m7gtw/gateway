package eehooks

import (
	"context"
	"time"
)

type Host interface {
	Store() Store
}

type Store interface {
	ListThings(ctx context.Context) error
	DeleteThing(ctx context.Context, id string) error
}

// AdminHost has the admin helper through an embedded interface of its own.
type AdminHost interface {
	adminSteps
}

type adminSteps interface {
	Host
	AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
}
