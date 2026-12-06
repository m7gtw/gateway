package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

// StepClass is the kind of database step a context carries
// (WithStepClass). It decides which share of the application pool the
// step's connections come from: request admission may take any connection,
// every other step only the unreserved share, and console and background
// steps at most their own cap inside it
// (storage.database.admission_reserved_connections, admin_max_connections,
// background_max_connections). A request step (StepRequest) holds one
// unreserved slot and no cap. A context without a class is an ordinary
// step of the unreserved share, one slot per connection.
type StepClass uint8

const (
	// StepAdmission: an inference request's admission and the steps it
	// takes before its provider, the usage write, the control sync and the
	// emergency stop. It takes any connection, the reserved ones included.
	StepAdmission StepClass = iota + 1
	StepAdmin
	StepBackground
	// StepRequest: a step of a request that is neither admission nor the
	// console (key-authenticated span ingest and trace reads, a customer
	// backend's credential lookup, the sign-in page's provider list). It
	// takes one unreserved slot and no class cap, so it never starves the
	// console's share, and a query inside it reuses that slot.
	StepRequest
)

type stepKey struct{}

// stepShare is what one console, background or request step holds while it
// has connections: its class cap (a request step has none) and one
// unreserved slot, taken by its first connection and given back when its
// last one is released. Further connections of the same step (a query
// inside an open transaction, a fan-out, a step nested in it) share them,
// so a step can never wait on its own share. The price is that one step's
// fan-out counts once against the unreserved share.
type stepShare struct {
	class StepClass
	// lock is a mutex a waiter can leave when its context ends.
	lock chan struct{}
	held int
}

// admissionStep marks an admission context; it holds nothing.
var admissionStep = &stepShare{class: StepAdmission}

// WithStepClass marks ctx as one database step of class. Admission adds
// one context value and no share, and always applies: it is how a step
// inside another (the emergency stop's write) takes the reserved
// connections. Any other class gets a share of its own, unless ctx already
// is a step: a step inside a step (a console helper called inside an
// upload's transaction, or with a context the control sync bounded) stays
// in the outer step's share and class, so it never waits for a second
// slot while the outer one holds its connection. Call it once per step,
// not once per query.
func WithStepClass(ctx context.Context, class StepClass) context.Context {
	if class == StepAdmission {
		return context.WithValue(ctx, stepKey{}, admissionStep)
	}
	if _, nested := ctx.Value(stepKey{}).(*stepShare); nested {
		return ctx
	}
	return context.WithValue(ctx, stepKey{}, &stepShare{class: class, lock: make(chan struct{}, 1)})
}

// poolShares are the semaphores of the connection shares. A nil
// poolShares (the span and analytics-copy pools, which have their own
// connections) limits nothing.
type poolShares struct {
	shared, admin, background chan struct{}
}

func newPoolShares(c config.ConnectionShares) *poolShares {
	return &poolShares{shared: make(chan struct{}, c.Shared()), admin: make(chan struct{}, c.Admin), background: make(chan struct{}, c.Background)}
}

// acquisition is what one pool acquisition took, kept on the connection
// (pgconn custom data) until the connection is released.
type acquisition struct {
	cancel context.CancelFunc
	step   *stepShare
	shared bool
}

// connectionShareKey names the acquisition in the connection's custom data.
const connectionShareKey = "m7gtw.pool_share"

// take waits, within ctx (the acquisition's bound), for the shares the
// step's class needs and records them in a. When ctx ends first it takes
// nothing: the acquisition then fails with ctx's error.
func (p *poolShares) take(ctx context.Context, a *acquisition) {
	if p == nil {
		return
	}
	step, _ := ctx.Value(stepKey{}).(*stepShare)
	if step == admissionStep {
		return
	}
	if step == nil {
		a.shared = wait(ctx, p.shared)
		return
	}
	select {
	case step.lock <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-step.lock }()
	if step.held == 0 {
		class := p.classSemaphore(step.class)
		if class != nil && !wait(ctx, class) {
			return
		}
		if !wait(ctx, p.shared) {
			if class != nil {
				<-class
			}
			return
		}
	}
	step.held++
	a.step = step
}

// classSemaphore is class's cap; a request step has none.
func (p *poolShares) classSemaphore(class StepClass) chan struct{} {
	switch class {
	case StepBackground:
		return p.background
	case StepRequest:
		return nil
	}
	return p.admin
}

func wait(ctx context.Context, semaphore chan struct{}) bool {
	select {
	case semaphore <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// give returns what an acquisition took.
func (p *poolShares) give(a *acquisition) {
	if p == nil || a == nil {
		return
	}
	if a.shared {
		a.shared = false
		<-p.shared
	}
	step := a.step
	if step == nil {
		return
	}
	a.step = nil
	step.lock <- struct{}{}
	step.held--
	if step.held == 0 {
		if class := p.classSemaphore(step.class); class != nil {
			<-class
		}
		<-p.shared
	}
	<-step.lock
}

// TraceRelease gives back the shares the released connection held.
func (t *acquireDeadlineTracer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if data.Conn == nil {
		return
	}
	custom := data.Conn.PgConn().CustomData()
	if a, ok := custom[connectionShareKey].(*acquisition); ok && a != nil {
		custom[connectionShareKey] = nil
		t.shares.give(a)
	}
}

// sidePoolConfig is the configuration of a pool that has its own
// connections (span writes, the analytics-store copy): the shared pool's,
// with the acquisition bound kept and no connection share, since its
// connections are not the application pool's.
func sidePoolConfig(shared *pgxpool.Pool) *pgxpool.Config {
	cfg := shared.Config().Copy()
	if tracer, ok := cfg.ConnConfig.Tracer.(*acquireDeadlineTracer); ok && tracer != nil {
		cfg.ConnConfig.Tracer = &acquireDeadlineTracer{timeout: tracer.timeout}
	}
	return cfg
}
