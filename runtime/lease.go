package runtime

import (
	"context"
	stderrors "errors"
	"strconv"
	"sync"
	"time"

	"github.com/agentstation/starmap/pkg/errors"
	"github.com/agentstation/starmap/pkg/logging"
)

// Lease timing. One holder renews well inside the expiry, so a short pause
// never drops the lease and a stopped holder expires quickly.
const (
	// LeaseTTL bounds how long one lease stays valid without a renewal.
	LeaseTTL = 90 * time.Second

	// LeaseRenewInterval is the period between renewals.
	LeaseRenewInterval = 30 * time.Second
)

// Lease is the exclusive right to commit a durable catalog generation. The
// epoch increases on every fresh acquisition, so a commit that carries an older
// epoch is stale.
type Lease struct {
	// Holder names the instance that owns the lease.
	Holder string

	// Epoch increases on every fresh acquisition.
	Epoch uint64

	// SessionID identifies the process that acquired a fleet grant.
	// A restart uses a new session even when the configured holder name stays unchanged.
	SessionID string

	// Identity binds a fleet grant to the independently approved backend incarnation.
	// Legacy standalone lease adapters leave this identity empty.
	Identity FleetIdentity

	// ExpiresAt is when the lease lapses without a renewal.
	ExpiresAt time.Time
}

// LeaseStore is the shared-storage lease that fences durable commits. A
// deployment whose instances share no storage needs no lease store, and the
// runtime then commits without a fence.
type LeaseStore interface {
	// AcquireLease takes the lease for the named holder. A store that another
	// holder owns returns an *errors.ConflictError. That refusal names a
	// non-owner state, not a failure. The runtime keeps serving its retained
	// catalog and tries again at the next run. Every other error fails Open.
	AcquireLease(ctx context.Context, holder string, ttl time.Duration) (Lease, error)

	// Renew extends a held lease without changing its holder, epoch, session, or recovery identity.
	// It fails when that grant expired or another holder took the lease.
	Renew(ctx context.Context, lease Lease, ttl time.Duration) (Lease, error)

	// Release returns the lease early.
	Release(ctx context.Context, lease Lease) error
}

// leaseState names what the runtime knows about its lease.
type leaseState string

const (
	// leaseNotRequired means the deployment shares no storage.
	leaseNotRequired leaseState = "lease_not_required"

	// leaseHeld means this instance owns the lease.
	leaseHeld leaseState = "lease_held"

	// leaseLost means this instance does not hold the required lease.
	leaseLost leaseState = "lease_lost"
)

// leaseKeeper takes the runtime lease, renews it, and reports its loss. It
// fences every durable commit with the epoch of the acquisition that the
// commit started under.
type leaseKeeper struct {
	checkCapability func(context.Context) error
	store           LeaseStore
	holder          string
	now             func() time.Time

	// base is the runtime context. Renewal runs under it, so Close stops
	// renewal even when a later run took the lease again.
	base   context.Context
	work   *sync.WaitGroup
	onLost func()

	mu      sync.RWMutex
	lease   Lease
	state   leaseState
	stopped bool

	stopOnce sync.Once

	// lifetime ends with the held grant. Renewal runs under it. It ends when
	// the lease is lost, when a new grant replaces it, or when the runtime
	// closes. Source work that belongs to the lease holder, such as an event
	// stream, ends with it.
	lifetime    context.Context
	cancelRenew context.CancelFunc
}

// newLeaseKeeper returns the lease keeper for one runtime. A nil store selects
// the unfenced path, which suits a deployment with no shared storage.
func newLeaseKeeper(store LeaseStore, holder string, now func() time.Time) *leaseKeeper {
	state := leaseNotRequired
	if store != nil {
		state = leaseLost
	}
	return &leaseKeeper{store: store, holder: holder, now: now, state: state}
}

// start prepares lease ownership and optionally takes the initial lease. Another holder
// makes this instance a consumer of accepted state, not a failure: the keeper
// records lease_lost and Open returns a usable runtime.
func (k *leaseKeeper) start(ctx context.Context, work *sync.WaitGroup, onLost func(), acquire bool) error {
	if k.store == nil {
		return nil
	}
	k.base = ctx
	k.work = work
	k.onLost = onLost
	if !acquire {
		return nil
	}
	err := k.take(ctx)
	if isLeaseRefusal(err) {
		logging.Info().
			Str("holder", k.holder).
			Msg("Another instance owns the refresh lease; this instance consumes accepted state")
		return nil
	}
	return err
}

// ensureHeld takes the lease again before one run starts. A non-owner that
// stays refused sends no upstream request and observes no provider.
func (k *leaseKeeper) ensureHeld(ctx context.Context) error {
	if k == nil || k.store == nil {
		return nil
	}
	k.mu.RLock()
	state := k.state
	stopped := k.stopped
	k.mu.RUnlock()
	if stopped {
		return &errors.ConflictError{
			Resource: "runtime lease",
			Expected: string(leaseHeld),
			Actual:   string(leaseLost),
			Message:  "the runtime closed and released the lease",
		}
	}
	if state == leaseHeld {
		return nil
	}
	return k.take(ctx)
}

// take takes the lease and restarts renewal. A refusal leaves the keeper in
// the lost state and returns the typed conflict.
func (k *leaseKeeper) take(ctx context.Context) error {
	if k.checkCapability != nil {
		if err := k.checkCapability(ctx); err != nil {
			return err
		}
	}
	lease, err := k.store.AcquireLease(ctx, k.holder, LeaseTTL)
	if err != nil {
		k.mu.Lock()
		k.state = leaseLost
		k.mu.Unlock()
		return errors.WrapResource("acquire", "runtime lease", k.holder, err)
	}

	k.mu.Lock()
	if k.stopped {
		k.mu.Unlock()
		// Close ran while the store answered. The keeper returns the lease it
		// just took, so another instance waits no full time to live for it.
		k.release(lease)
		return &errors.ConflictError{
			Resource: "runtime lease",
			Expected: string(leaseHeld),
			Actual:   string(leaseLost),
			Message:  "the runtime closed and released the lease",
		}
	}
	k.lease = lease
	k.state = leaseHeld
	previous := k.cancelRenew
	renewCtx, cancel := context.WithCancel(k.base)
	k.lifetime = renewCtx
	k.cancelRenew = cancel
	k.mu.Unlock()

	// One renewal loop runs at a time. The previous loop already returned
	// after it reported the loss, and this cancellation covers every other
	// order of events.
	if previous != nil {
		previous()
	}
	k.work.Go(func() {
		k.renewUntil(renewCtx, k.onLost)
	})
	return nil
}

// isLeaseRefusal reports whether another holder owns the lease. Every other
// failure is a store failure, and Open reports it.
func isLeaseRefusal(err error) bool {
	if err == nil {
		return false
	}
	var conflict *errors.ConflictError
	return stderrors.As(err, &conflict)
}

// renewUntil renews the lease on every interval. It reports one loss and
// returns, so the runtime cancels its active run within one renewal interval.
func (k *leaseKeeper) renewUntil(ctx context.Context, onLost func()) {
	timer := time.NewTimer(LeaseRenewInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if err := k.renewOnce(ctx); err != nil {
				if onLost != nil {
					onLost()
				}
				return
			}
			timer.Reset(LeaseRenewInterval)
		}
	}
}

// renewOnce extends the held lease. A failure marks the lease lost.
func (k *leaseKeeper) renewOnce(ctx context.Context) error {
	k.mu.RLock()
	current := k.lease
	k.mu.RUnlock()

	var renewed Lease
	var err error
	if k.checkCapability != nil {
		err = k.checkCapability(ctx)
	}
	capabilityLost := err != nil
	if err == nil {
		renewed, err = k.store.Renew(ctx, current, LeaseTTL)
	}
	k.mu.Lock()
	if k.stopped || k.state != leaseHeld || !sameLeaseGrant(k.lease, current) {
		k.mu.Unlock()
		return fleetConflict("renewal completed after its local grant ended")
	}
	if err == nil && !sameLeaseGrant(renewed, current) {
		err = fleetConflict("renewal returned different ownership evidence")
	}
	if err != nil {
		k.state = leaseLost
		// The lost grant ends its lifetime. Source work that belongs to the
		// lease holder stops with it, and renewal returns after this attempt.
		if k.cancelRenew != nil {
			k.cancelRenew()
		}
		k.mu.Unlock()
		if capabilityLost {
			k.release(current)
		}
		logging.Warn().
			Err(err).
			Str("holder", k.holder).
			Msg("Runtime lease renewal failed")
		return errors.WrapResource("renew", "runtime lease", k.holder, err)
	}
	k.lease = renewed
	k.state = leaseHeld
	k.mu.Unlock()
	return nil
}

func sameLeaseGrant(left, right Lease) bool {
	return left.Holder == right.Holder && left.Epoch == right.Epoch &&
		left.SessionID == right.SessionID && left.Identity == right.Identity
}

// epoch returns the epoch a commit must carry. It returns zero when the
// deployment needs no lease.
func (k *leaseKeeper) epoch() uint64 {
	if k == nil || k.store == nil {
		return 0
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.lease.Epoch
}

// fence rejects a durable commit that started under an older lease epoch, or
// that runs after this instance lost the lease.
func (k *leaseKeeper) fence(epoch uint64) error {
	_, err := k.grant(epoch)
	return err
}

// grant captures the complete ownership evidence for the epoch that started a publication.
func (k *leaseKeeper) grant(epoch uint64) (Lease, error) {
	if k == nil || k.store == nil {
		return Lease{}, nil
	}
	k.mu.RLock()
	state := k.state
	current := k.lease
	stopped := k.stopped
	k.mu.RUnlock()

	if state != leaseHeld || stopped {
		return Lease{}, &errors.ConflictError{
			Resource: "runtime lease",
			Expected: string(leaseHeld),
			Actual:   string(state),
			Message:  "the instance no longer holds the runtime lease",
		}
	}
	if current.Epoch != epoch {
		return Lease{}, &errors.ConflictError{
			Resource: "runtime lease",
			Expected: strconv.FormatUint(epoch, 10),
			Actual:   strconv.FormatUint(current.Epoch, 10),
			Message:  "the commit started under an older lease epoch",
		}
	}
	if !current.ExpiresAt.IsZero() && !k.now().Before(current.ExpiresAt) {
		return Lease{}, &errors.ConflictError{
			Resource: "runtime lease",
			Expected: string(leaseHeld),
			Actual:   string(leaseLost),
			Message:  "the runtime lease expired before the commit",
		}
	}
	return current, nil
}

// grantLifetime returns the lifetime of the held grant with the given epoch.
// A grant that already ended returns an ended context, so a stale read starts
// no work. A deployment without a lease store returns nil, because no grant
// bounds its work.
func (k *leaseKeeper) grantLifetime(epoch uint64) context.Context {
	if k == nil || k.store == nil {
		return nil
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.state == leaseHeld && !k.stopped && k.lease.Epoch == epoch && k.lifetime != nil {
		return k.lifetime
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return ended
}

// status reports the current lease state.
func (k *leaseKeeper) status() leaseState {
	if k == nil || k.store == nil {
		return leaseNotRequired
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.state
}

// release returns one lease to the store. It is best effort, because the lease
// expires on its own when the store refuses the release.
func (k *leaseKeeper) release(lease Lease) {
	ctx, cancel := context.WithTimeout(context.Background(), LeaseRenewInterval)
	defer cancel()
	if err := k.store.Release(ctx, lease); err != nil {
		logging.Debug().
			Err(err).
			Str("holder", k.holder).
			Msg("Runtime lease release failed; the lease expires on its own")
	}
}

// stop ends renewal and releases the lease. It is idempotent.
func (k *leaseKeeper) stop() {
	if k == nil || k.store == nil {
		return
	}
	k.stopOnce.Do(func() {
		k.mu.Lock()
		k.stopped = true
		cancel := k.cancelRenew
		current := k.lease
		state := k.state
		k.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if state != leaseHeld {
			return
		}
		k.release(current)
	})
}
