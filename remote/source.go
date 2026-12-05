package remote

import (
	"context"
	stderrors "errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/agentstation/starmap/internal/lease"
	"github.com/agentstation/starmap/pkg/catalogs"
	protocol "github.com/agentstation/starmap/pkg/catalogs/remote"
	"github.com/agentstation/starmap/pkg/catalogs/storage"
	"github.com/agentstation/starmap/pkg/errors"
	"github.com/agentstation/starmap/runtime/source"
	"github.com/agentstation/starmap/runtime/status"
)

// DefaultSourceIdentity is the safe identity of a cascaded Starmap source. It
// matches the identity the runtime source policy reports, so status, layers,
// and the fleet phase all name one source.
const DefaultSourceIdentity = "starmap_cascade"

// SourceConfig builds one cascaded Starmap source. It carries the subscriber
// configuration plus the identity rules that keep a cascade acyclic.
type SourceConfig struct {
	// Subscriber configures the reactive upstream consumer.
	Subscriber Config

	// Identity is the safe identity this source reports. Empty selects
	// DefaultSourceIdentity. It names no URL and no credential.
	Identity string

	// MaxHops bounds the accepted chain length, counting the serving upstream
	// as the first hop. Zero selects the protocol maximum.
	MaxHops int

	// MaxAge is the propagated channel age at which this source reports a
	// degraded upstream. Zero disables the age grade.
	MaxAge time.Duration
}

// Source adapts the reactive subscriber onto the runtime source role. The
// subscriber streams upstream publications, and each Read reports the current
// verified generation, the sanitized upstream chain, and the propagated
// channel time of the origin.
//
// The source owns one background lifecycle. Read starts it, and Close stops
// it. A read context never bounds the stream, because one refresh run is far
// shorter than one subscription. A lease grant that the read carries does
// bound it, because the stream belongs to the lease holder. The first read
// under a later grant starts the lifecycle again.
type Source struct {
	subscriber *Subscriber
	store      storage.Store
	identity   string
	maxHops    int
	maxAge     time.Duration

	startMu sync.Mutex
	started bool
	// lifetime ends when the lease grant that the running lifecycle started
	// under ends. It never ends for a read that carries no grant.
	lifetime context.Context

	mu                sync.Mutex
	lastGenerationID  string
	lastChannelUpdate time.Time
}

// The cascaded source fills the reactive runtime source roles.
var (
	_ source.Source              = (*Source)(nil)
	_ source.ManualReader        = (*Source)(nil)
	_ source.PermissionReader    = (*Source)(nil)
	_ source.AuthorityObservable = (*Source)(nil)
	_ source.Watcher             = (*Source)(nil)
	_ source.IdentityAdopter     = (*Source)(nil)
)

// NewSource builds the cascaded Starmap source. It starts no goroutine and
// sends no request. The first Read starts the subscriber.
func NewSource(ctx context.Context, config SourceConfig) (*Source, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if config.Subscriber.CatalogStore == nil {
		config.Subscriber.CatalogStore = storage.NewMemory()
	}
	subscriber, err := NewContext(ctx, config.Subscriber)
	if err != nil {
		return nil, err
	}
	identity := strings.TrimSpace(config.Identity)
	if identity == "" {
		identity = DefaultSourceIdentity
	}
	maxHops := config.MaxHops
	if maxHops <= 0 || maxHops > protocol.MaxSourceChainHops {
		maxHops = protocol.MaxSourceChainHops
	}
	return &Source{
		subscriber: subscriber,
		store:      config.Subscriber.CatalogStore,
		identity:   identity,
		maxHops:    maxHops,
		maxAge:     config.MaxAge,
	}, nil
}

// Identity returns the safe identity of the cascaded source. It stays stable
// for the life of the source, because the retained layer identity depends on
// it.
func (s *Source) Identity() string { return s.identity }

// Health returns the subscriber's own transport health. It stays independent
// of the upstream-reported health that Read carries.
func (s *Source) Health() Health { return s.subscriber.Health() }

// Close stops the subscriber lifecycle. It is idempotent.
func (s *Source) Close() error {
	if s == nil {
		return nil
	}
	return s.subscriber.Close()
}

// Shutdown cancels the subscriber and waits until its worker exits or ctx ends.
// A runtime uses a live context to retain directory ownership after its close timeout.
// Close remains the bounded standalone shutdown operation.
func (s *Source) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.subscriber.shutdown(ctx)
}

// Changes reports each upstream publication the subscriber activated. The
// runtime refreshes on that wake, so a streamed delta crosses one hop in
// seconds instead of waiting for the next poll boundary.
func (s *Source) Changes() <-chan struct{} { return s.subscriber.Updates() }

// AdoptInstanceIdentity takes the fleet instance identity of the runtime that
// owns this source. The subscriber then spreads its reconnects and phases its
// fallback polls on the same identity the runtime schedules with.
func (s *Source) AdoptInstanceIdentity(instance string) {
	s.subscriber.AdoptInstanceIdentity(instance)
}

// ReadPermission verifies one receipt without starting catalog synchronization or the event stream.
// The runtime must validate and retain the required revision before attempting catalog activation.
func (s *Source) ReadPermission(ctx context.Context) (catalogs.CatalogPermissionEnvelope, error) {
	return s.subscriber.protocol.FetchPermissionEnvelope(ctx)
}

// Read reports the current upstream generation, the sanitized chain, and the
// propagated channel time. It bounds the chain before it reports a generation.
// The runtime owns the self, alias, and cycle rules, because only the runtime
// knows its own identity.
func (s *Source) Read(ctx context.Context) (source.Read, error) {
	if err := s.start(ctx); err != nil {
		return source.Read{}, err
	}
	return s.readCurrent(ctx)
}

// ReadOnce verifies one upstream generation and its source chain without an event stream.
// Close cancels the complete read. Each later call fetches the current generation again.
func (s *Source) ReadOnce(ctx context.Context) (source.Read, error) {
	readCtx, finish, err := s.subscriber.startManualRead(ctx)
	if err != nil {
		return source.Read{}, err
	}
	defer finish()
	if err := s.subscriber.catchUp(readCtx); err != nil {
		return source.Read{}, err
	}
	return s.readCurrent(readCtx)
}

func (s *Source) readCurrent(ctx context.Context) (source.Read, error) {
	chain, chainErr := s.subscriber.protocol.FetchSourceChain(ctx)
	// An upstream that serves no chain answers with a not-found status, so the
	// read continues without a disclosure. Every other failure fails the read:
	// a transport failure, a malformed document, a refused credential, and an
	// unavailable upstream. The runtime then keeps its last verified
	// generation and reports the source as unavailable.
	if chainErr != nil && !chainUndisclosed(chainErr) {
		return source.Read{}, chainErr
	}
	disclosed := chainErr == nil
	if disclosed {
		if err := s.acceptChain(chain); err != nil {
			return source.Read{}, err
		}
	}

	now := s.subscriber.currentTime()
	read := source.Read{
		Health:           s.gradeUpstream(chain, disclosed, now),
		Chain:            chainHops(chain, disclosed),
		ChannelUpdatedAt: chain.ChannelUpdatedAt,
	}
	if disclosed {
		s.subscriber.recordUpstream(UpstreamReport{
			Identity:         chain.Identity,
			Health:           chain.Health,
			UpstreamHealth:   chain.UpstreamHealth,
			GenerationID:     chain.GenerationID,
			ChannelUpdatedAt: chain.ChannelUpdatedAt,
			Hops:             len(chain.Hops),
			ObservedAt:       now,
		})
	}

	state := s.subscriber.State()
	if state.GenerationID == "" {
		return read, nil
	}
	s.mu.Lock()
	unchanged := state.GenerationID == s.lastGenerationID &&
		chain.ChannelUpdatedAt.Equal(s.lastChannelUpdate)
	s.mu.Unlock()
	if unchanged {
		return read, nil
	}

	generation, err := s.store.Current(ctx)
	if err != nil {
		return source.Read{}, errors.WrapResource(
			"load", "cascaded catalog generation", state.GenerationID, err)
	}
	read.Changed = true
	read.Generation = generation
	read.PublishedAt = generation.Manifest.GeneratedAt
	if read.ChannelUpdatedAt.IsZero() {
		read.ChannelUpdatedAt = generation.Manifest.GeneratedAt
	}
	s.mu.Lock()
	s.lastGenerationID = state.GenerationID
	s.lastChannelUpdate = chain.ChannelUpdatedAt
	s.mu.Unlock()
	return read, nil
}

// start opens the subscriber lifecycle. The lifetime outlives one refresh run,
// so the source detaches the read context from its cancel signal and keeps its
// values. A lease grant that the read carries still ends the lifecycle. After
// that grant ends, the next read starts the lifecycle again under its own
// grant.
//
// A failed start is never sticky. An upstream that refuses the first
// credential must not disable this source for the life of the process. The
// next read opens the lifecycle again. The runtime poll recovers on its own
// after an operator rotates the key, and it recovers when the upstream returns.
func (s *Source) start(ctx context.Context) error {
	if ctx == nil {
		return &errors.ValidationError{Field: "remote.context", Message: "is required"}
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.started {
		if s.lifetime.Err() == nil {
			s.subscriber.mu.Lock()
			state := s.subscriber.state
			s.subscriber.mu.Unlock()
			if state != stateRunning {
				return &errors.ConflictError{Resource: "remote catalog source", Expected: "running", Actual: state.String(), Message: "the source lifecycle has ended"}
			}
			return nil
		}
		// The grant that bounded the running lifecycle ended, so its stream
		// ended too. This read starts the lifecycle again under its own grant.
		if err := s.subscriber.restart(ctx); err != nil {
			return err
		}
		s.started = false
	}
	lifetime, run, release := lifecycleContext(ctx)
	if lifetime.Err() != nil {
		release()
		return &errors.ConflictError{
			Resource: "remote catalog source", Expected: "held lease", Actual: "lease ended",
			Message: "the lease grant of this read ended before the source lifecycle started",
		}
	}
	if err := s.subscriber.start(ctx, run); err != nil {
		release()
		return err
	}
	s.started = true
	s.lifetime = lifetime
	return nil
}

// lifecycleContext returns the lifetime that ends the subscriber lifecycle and
// the context that the lifecycle runs under. The run context keeps the values
// of the read context and drops its cancel signal. When the read carries a
// lease grant, both end with that grant. The release function ends the run
// context early for a lifecycle that did not start.
func lifecycleContext(ctx context.Context) (lifetime, run context.Context, release func()) {
	detached := context.WithoutCancel(ctx)
	grant, bound := lease.Lifetime(ctx)
	if !bound {
		return detached, detached, func() {}
	}
	run, cancel := context.WithCancelCause(detached)
	stop := context.AfterFunc(grant, func() { cancel(context.Cause(grant)) })
	return grant, run, func() {
		stop()
		cancel(nil)
	}
}

// chainUndisclosed reports whether the upstream answered that it serves no
// source chain. Only a not-found status means that.
func chainUndisclosed(err error) bool {
	var apiErr *errors.APIError
	return stderrors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// acceptChain bounds the disclosed cascade. A chain longer than the hop budget
// multiplies the origin latency, so the source refuses it here and never
// reports the generation behind it.
func (s *Source) acceptChain(chain protocol.SourceChain) error {
	if identities := chain.Identities(); len(identities) > s.maxHops {
		return &errors.ValidationError{
			Field:   "catalog_source.chain.hops",
			Value:   len(identities),
			Message: "exceeds the configured maximum hop count",
		}
	}
	return nil
}

// gradeUpstream returns the health the upstream reported about itself. A
// missing disclosure and an excessive propagated channel age both reduce the
// grade, because the downstream then works with less evidence.
func (s *Source) gradeUpstream(
	chain protocol.SourceChain,
	disclosed bool,
	now time.Time,
) status.Health {
	if !disclosed {
		return status.HealthDegraded
	}
	health := chainHealth(worstChainHealth(chain))
	if s.maxAge <= 0 || chain.ChannelUpdatedAt.IsZero() {
		return health
	}
	// Every hop evaluates the propagated origin time, not its own last check,
	// so a stale origin degrades the whole cascade instead of one hop.
	if now.Sub(chain.ChannelUpdatedAt) > s.maxAge {
		return worseChainHealth(health, status.HealthDegraded)
	}
	return health
}

// chainHops returns the sanitized chain the runtime records, nearest hop
// first. The serving upstream is the first hop.
func chainHops(chain protocol.SourceChain, disclosed bool) []status.SourceHop {
	if !disclosed {
		return nil
	}
	hops := make([]status.SourceHop, 0, len(chain.Hops)+1)
	hops = append(hops, status.SourceHop{
		Identity:    chain.Identity,
		Health:      chainHealth(chain.Health),
		PublishedAt: chain.ChannelUpdatedAt,
		ObservedAt:  chain.ObservedAt,
	})
	for _, hop := range chain.Hops {
		hops = append(hops, status.SourceHop{
			Identity:    hop.Identity,
			Health:      chainHealth(hop.Health),
			PublishedAt: hop.PublishedAt,
			ObservedAt:  hop.ObservedAt,
		})
	}
	return hops
}

// worstChainHealth returns the most serious grade the document disclosed.
func worstChainHealth(chain protocol.SourceChain) string {
	worst := chain.Health
	for _, code := range append([]string{chain.UpstreamHealth}, hopHealth(chain)...) {
		if chainRank(code) > chainRank(worst) {
			worst = code
		}
	}
	return worst
}

func hopHealth(chain protocol.SourceChain) []string {
	codes := make([]string, 0, len(chain.Hops))
	for _, hop := range chain.Hops {
		codes = append(codes, hop.Health)
	}
	return codes
}

// chainHealth converts one closed-set chain code onto the runtime health.
func chainHealth(code string) status.Health {
	switch code {
	case protocol.SourceChainHealthOK:
		return status.HealthOK
	case protocol.SourceChainHealthDegraded:
		return status.HealthDegraded
	case protocol.SourceChainHealthUnavailable:
		return status.HealthUnavailable
	default:
		return status.HealthUnknown
	}
}

// ChainHealthCode converts one runtime health onto the closed chain code. A
// server uses it while it builds the document it serves.
func ChainHealthCode(health status.Health) string {
	switch health {
	case status.HealthOK:
		return protocol.SourceChainHealthOK
	case status.HealthDegraded:
		return protocol.SourceChainHealthDegraded
	case status.HealthUnavailable:
		return protocol.SourceChainHealthUnavailable
	default:
		return protocol.SourceChainHealthUnknown
	}
}

func chainRank(code string) int {
	switch code {
	case protocol.SourceChainHealthOK:
		return 0
	case protocol.SourceChainHealthDegraded:
		return 2
	case protocol.SourceChainHealthUnavailable:
		return 3
	default:
		return 1
	}
}

func worseChainHealth(left, right status.Health) status.Health {
	if chainRank(ChainHealthCode(right)) > chainRank(ChainHealthCode(left)) {
		return right
	}
	return left
}
