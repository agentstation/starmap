# Starmap Architecture

> Technical deep dive into Starmap's system design, components, and patterns

**Last Updated:** 2026-07-09
**Status:** Production-ready architecture following idiomatic Go patterns

## Table of Contents

- [Overview](#overview)
- [Design Principles](#design-principles)
- [System Components](#system-components)
- [Application Layer](#application-layer)
- [CLI Architecture](#cli-architecture)
- [Core Package Layer](#core-package-layer)
- [Connected Catalog Runtime](#connected-catalog-runtime)
- [Root Package (starmap.Client)](#root-package-starmapclient)
- [Data Sources](#data-sources)
- [Sync Pipeline](#sync-pipeline)
- [Reconciliation System](#reconciliation-system)
- [Real-Time Event Delivery](#real-time-event-delivery)
- [Thread Safety](#thread-safety)
- [Package Organization](#package-organization)
- [Testing Strategy](#testing-strategy)
- [References](#references)

## Overview

Starmap is a unified AI model catalog system that combines data from multiple sources into a single authoritative catalog. The architecture follows idiomatic Go patterns with a focus on:

- **Layer boundaries**: Each layer owns a distinct responsibility
- **Dependency injection**: Interface-based design for testability
- **Thread safety**: Value semantics and proper synchronization
- **Extensibility**: Plugin patterns for sources, strategies, and storage backends

### High-Level Architecture

```mermaid
graph TB
    subgraph UI["User Interfaces"]
        CLI[CLI Tool<br/>cmd/starmap]
        GO[Go Package API]
        HTTP[HTTP Server<br/>REST API + SSE]
    end

    subgraph APP["Application Composition"]
        APPIF[Consumer-local Roles<br/>cmd/* + internal/server]
        APPIMPL[App Implementation<br/>internal/cli/app/]
    end

    subgraph ROOT["Root Package - starmap.Client"]
        READ[Immutable Catalog<br/>Client.Catalog]
        PUBLISH[Atomic Publication<br/>Client.Update]
        HOOKS[Event Hooks<br/>Callbacks]
    end

    subgraph ACQ["Opt-in Acquisition Package"]
        SYNC[Source Orchestration<br/>acquisition.Syncer]
    end

    subgraph CORE["Core Packages - pkg/"]
        CAT[Catalogs<br/>Storage Abstraction]
        REC[Reconciler<br/>Multi-Source Merging]
        AUTH[Authority<br/>Field-Level Priorities]
        SOURCES[Sources<br/>Data Interfaces]
    end

    subgraph IMPL["Internal Implementations"]
        PIPE[Sync Pipeline<br/>internal/catalog/pipeline]
        EMBED[Embedded Data<br/>go:embed]
        PROVS[Provider Clients<br/>OpenAI, Anthropic, etc.]
        MODELS[models.dev<br/>Git & HTTP]
        LOCAL[Local Files<br/>User Overrides]
    end

    CLI --> APPIF
    GO --> ROOT
    HTTP --> APPIF
    APPIF -.implemented by.-> APPIMPL
    APPIMPL --> ROOT
    APPIMPL --> ACQ
    ACQ --> PIPE
    ACQ --> ROOT
    ROOT --> CAT
    PIPE --> CORE
    PROVS & MODELS & LOCAL & EMBED -.implement.-> SOURCES

    style UI fill:#e3f2fd
    style APP fill:#fff3e0
    style ROOT fill:#f3e5f5
    style CORE fill:#e8f5e9
    style IMPL fill:#fce4ec
```

**Architecture Layers:**
1. **User Interfaces**: Multiple entry points (CLI, Go package, HTTP API)
2. **Application Composition**: Concrete CLI app injected through consumer-local roles
3. **Root Package**: Small provider-independent API for immutable reads and atomic publication
4. **Acquisition Package**: Explicit opt-in composition for provider/source synchronization
5. **Core Packages**: Reusable business logic for catalog management and reconciliation
6. **Internal Implementations**: Provider-specific code and data sources

### Provider authentication planes

Starmap owns catalog-acquisition authentication. Each provider record declares
credential fields, ordered profiles, and the permitted profiles for each
authentication plane. Each profile declares placement, scopes, and endpoint
bindings. Compiled primitives implement API keys, bearer tokens, and three
cloud default chains. The cloud chains support Google, Azure, and AWS. The
primitives do not contain provider membership rules.

The process-owned acquisition resolver checks an operator-selected reference
before ambient discovery. References support environment variables, files, AWS
Secrets Manager, GCP Secret Manager, Azure Key Vault, Vault, and OpenBao.
Ambient discovery checks the derived `STARMAP_<PROVIDER_ID>_<FIELD_ID>` name
before catalog-declared conventional names. An explicit source can fall back only
after a typed `not_configured` result and only when operator configuration
permits it. Invalid, denied, unavailable, timeout, and cancellation failures
are terminal.

Persistent installations compare complete legacy and current selections before
accepting a changed policy. Different material blocks the affected provider.
The [credential reference](ACQUISITION_CREDENTIALS.md) defines migration, policy
storage, and the public acquisition composition.

Resolved material contains named values, one opaque version, and optional
expiry and lease metadata. The material type keeps values private and preserves
exact source bytes. Its generic formatter omits secret values.

The resolver owns cache and single-flight state. It rereads static files and
detects rotation without depending on modification time. The resolver reuses
renewable cloud material only until its refresh time. Starmap resolves material
during explicit provider observations or credential checks. Credential values never enter a
catalog payload or generation.

The catalog also records provider inference service facts. These facts include
the provider base URL, operation paths, offering capabilities, and status-page
metadata. They do not include inference credentials or gateway policy.

An LLM gateway such as Starport owns inference authentication. It stores and
validates tenant or operator credentials and applies them to inference calls.
This split prevents a catalog-acquisition credential from becoming an
inference credential by accident.

## Design Principles

### 1. Interface Segregation
- **Define interfaces where callers use them** (Go proverb)
- Command and server interfaces live in their consuming packages
- Implementation in `internal/cli/app/` (concrete types)
- Commands depend only on what they need

### 2. Dependency Injection
- Constructor injection via functional options
- Interface-based contracts
- Easy mocking for tests
- Example: `NewCommand(app application)` where `application` is local to that command package

### 3. Thread Safety
- Value semantics for collections
- Deep copy once at immutable catalog publication
- Atomic generation reads. Caller-owned copies at collection boundaries
- Double-checked locking for singletons
- RWMutex for concurrent access
- See [Thread Safety](#thread-safety) section for details

### 4. Single Responsibility
- Each package has one clear purpose
- Catalog: storage abstraction
- Internal reconciler: multi-source merging
- Authority: field-level priorities
- Sources: data fetching

### 5. Explicit Error Handling
- Typed errors in `pkg/errors`
- No panics in library code
- Errors wrap context
- Examples: `NotFoundError`, `SyncError`, `APIError`

## System Components

### Layer Responsibilities

1. **Application Composition** (`internal/cli/app/`, command packages, `internal/server/`)
   - Dependency injection
   - Configuration management
   - Lifecycle control (startup/shutdown)
   - Singleton management

2. **Root Package** (`starmap.Client`)
   - Public API surface
   - Sync adapter into `internal/catalog/pipeline`
   - Event hooks
   - Atomic immutable generation publication

3. **Public Contracts**
   - Catalog domain and immutable reads (`pkg/catalogs/`)
   - Transactional generation storage (`pkg/catalogs/storage/`)
   - Deterministic portable generations (`pkg/catalogs/artifact/`)
   - Versioned remote catalog protocol (`pkg/catalogs/remote/`)
   - Data source abstractions (`pkg/sources/`)

4. **Internal Implementations** (`internal/`)
   - Multi-source reconciliation
   - Field-level authority policy
   - CLI composition, commands, and presentation conversion
   - Tolerant source-payload decoding
   - Embedded catalog data
   - Provider API clients
   - models.dev integration
   - Transport utilities
   - Shared catalog query behavior for CLI and HTTP adapters

## Application Composition

### Consumer-local application roles

Locations: `internal/cli/commands/*/application.go`, `internal/server/application.go`

**Design Philosophy:**
- "Accept interfaces, return structs" (Go proverb)
- "Define interfaces where they're used" (idiomatic Go)
- Each consumer declares only the methods it calls
- Zero import cycles (unidirectional dependency flow)

**Interface Definition:**

```go
type application interface {
    Catalog() (*catalogs.Catalog, error)
    Logger() *zerolog.Logger
}
```

Commands that format output add `OutputFormat`. Update commands request
`Starmap` instead of `Catalog`. The HTTP server owns its wider role because it
consumes catalog state, readiness, logging, and client construction. Build
metadata remains concrete on `*app.App` and is not forced onto unrelated
command tests.

### Interface boundary inventory

Starmap applies the deletion test to interfaces. Retain them at algorithm,
transport, or application input boundaries only with multiple real adapters.
An executable alternate adapter can also prove an extension boundary.
Constructors return concrete types when a package owns one implementation.

| Interface seam | Count | Adapters exercised by the repository | Disposition |
|---|---:|---|---|
| `catalogs.Reader` | 2 | `*catalogs.Builder`, `*catalogs.Catalog` | Retained algorithm input; `TestSeamConformanceReaderHasBuilderAndCatalogAdapters` executes both |
| Catalog collection readers | 2 each | Mutable `Providers`/`Authors`/`Endpoints`/`Models`/`Provenance` and immutable reader wrappers | Retained read-only collection boundaries with two implementations each |
| `storage.Store` | 3+ | Starmap memory, filesystem, and conditional object storage; caller-owned injected adapters | Retained generation-storage boundary; the Starmap adapters run the same behavioral contract and external applications own database-specific implementations |
| `storage.ObjectBackend` | 3 | memory reference backend, S3-compatible production backend, recording alternate backend | Retained cloud-object input; the production S3 protocol matrix and `TestSeamConformanceObjectStoreAcceptsAlternateBackend` execute both replacement implementations |
| `authority.Reader` | 2 | immutable default table, custom `seamAuthority` | Retained policy input; `TestSeamConformanceAuthorityAcceptsCustomAdapter` proves replacement policy |
| Enhancer/reconciler provenance inputs | 2 | concrete `*provenance.Tracker`, custom `seamTracker` | Retained as consumer-local `Track` roles; the provenance package returns its concrete tracker |
| `enhancer.Enhancer` | 4 | `ModelsDevEnhancer`, `MetadataEnhancer`, `ChainEnhancer`, test enhancer | Retained plugin boundary; compile assertions cover all built-ins and pipeline tests execute alternates |
| `reconciler.Strategy` and internal `resourceConflictResolver` | 2 each | authority and source-order strategies | Retained policy boundaries with two production algorithms |
| `sources.Source` | 5+ | local, provider, models.dev HTTP, models.dev Git, test sources | Retained source/plugin boundary with four production adapters |
| Public and internal provider-client seams | 4+ each | OpenAI-compatible, Anthropic, Google, injected fakes | Retained provider transport boundaries with three production families |
| Command/server application roles | 2+ each | CLI `*app.App`, consumer-local test stubs | Retained at each use site with only the capabilities that consumer invokes |
| Pipeline `Store` | 2 | root `pipelineStore`, `pipelineTestStore` | Retained consumer-owned persistence boundary |
| Pipeline `providerSetter` | 2 | `*catalogs.Builder`, failing test adapter | Retained failure-injection boundary exercised by pipeline tests |
| Update `syncClient` | 2 | `*starmap.Client`, `recordingSyncClient` | Retained command boundary exercised without network calls |
| Attribution `Matcher` | 2 | compiled matcher, custom `seamMatcher` | Retained composite-algorithm input; `TestSeamConformanceMultiMatcherAcceptsCustomAdapter` proves injection |
| CLI hints `Provider` | 2 | `ProviderFunc`, named provider | Retained registry/plugin boundary with two adapters |
| CLI `Formatter` | 4 | JSON, YAML, table, function adapter | Retained output boundary with four adapters |
| CLI alerts `Writer` | 2 | function and structured format writers | Retained output boundary with two adapters |
| Transport `Authenticator` | 5 | no-auth, bearer, header, query, provider auth | Retained transport policy boundary with five adapters |

The project deleted one-adapter or unused abstractions. These include exported
`Snapshot` and the catalog `Builder`, `Writer`, `Merger`, `Copier`, and
`Persistence` interfaces. The deletion also included the root capability
interfaces, reconciler interfaces, differ `Differ`, and provenance `Auditor`.
`Builder`, `Client`, `Reconciler`,
and `Differ` are now concrete product types. Mutation and publication remain
separate.

The root client exposes explicit `Update` and `Activate` publication operations
and owns no provider SDK, source pipeline, ticker, cadence lifecycle, retry
loop, or constructor-started goroutine. Provider synchronization is the opt-in
`acquisition.Syncer` composition. Starport and deployment composition own
scheduling, startup policy, jitter, leases, and HA coordination. Custom
candidate construction uses the context-aware callback passed directly to
`Client.Update`. It does not imply cadence.

### Application dependency flow

```mermaid
flowchart BT
    APP[internal/cli/app/<br/>Concrete App]
    CMD[internal/cli/commands/*<br/>Consumer-local roles]
    SERVER[internal/server/<br/>Server role]

    APP -.structurally satisfies.-> CMD
    APP -.structurally satisfies.-> SERVER

    style CMD fill:#fff3e0
    style SERVER fill:#e3f2fd
    style APP fill:#f3e5f5
```

**Key Points:**
- Commands and the server depend only on their local roles, not the implementation
- Commands receive App at runtime
- Zero import cycles (unidirectional dependencies)
- Easy to test with mock implementations

### App Implementation

Location: `internal/cli/app/app.go`

**Responsibilities:**
- Implements `Application` interface
- Manages configuration, logger, starmap singleton
- Thread-safe lazy initialization
- Graceful lifecycle management

**Key Components:**

```go
type App struct {
    version string
    commit  string
    date    string
    builtBy string

    config  *Config
    logger  *zerolog.Logger

    mu      sync.RWMutex
    starmap starmap.Client  // Lazy-initialized singleton
}
```

**Thread-Safe Singleton Pattern:**

The App uses double-checked locking for optimal performance:

```go
func (a *App) Starmap(opts ...starmap.Option) (starmap.Client, error) {
    // Fast path: read lock check
    a.mu.RLock()
    if a.starmap != nil && len(opts) == 0 {
        sm := a.starmap
        a.mu.RUnlock()
        return sm, nil
    }
    a.mu.RUnlock()

    // Slow path: write lock initialization
    a.mu.Lock()
    defer a.mu.Unlock()

    // Double-check after acquiring write lock
    if a.starmap != nil && len(opts) == 0 {
        return a.starmap, nil
    }

    // Create instance (new if opts provided)
    sm, err := starmap.New(...)
    if err != nil {
        return nil, err
    }

    // Cache only if no custom options
    if len(opts) == 0 {
        a.starmap = sm
    }

    return sm, nil
}
```

**Double-Checked Locking Diagram:**

```mermaid
sequenceDiagram
    participant G1 as Goroutine 1
    participant G2 as Goroutine 2
    participant Lock as RWMutex
    participant SM as Starmap Singleton

    Note over G1,G2: Scenario 1: First Call (Uninitialized)
    G1->>Lock: RLock()
    G1->>SM: Check if nil
    SM-->>G1: Yes, is nil
    G1->>Lock: RUnlock()

    G1->>Lock: Lock() [write lock]
    G1->>SM: Double-check if nil
    SM-->>G1: Still nil
    Note over G1: Initialize starmap<br/>(only once)
    G1->>SM: Set instance
    G1->>Lock: Unlock()

    Note over G1,G2: Scenario 2: Subsequent Calls (Initialized)
    G2->>Lock: RLock()
    G2->>SM: Check if nil
    SM-->>G2: No, exists!
    Note over G2: Fast path<br/>(no allocation)
    G2->>Lock: RUnlock()
    G2-->>G2: Return existing instance
```

**Why This Pattern?**
- **First Check (Read Lock)**: Fast path for the common case (already initialized)
- **Write Lock Acquisition**: Only when initialization needed
- **Second Check (Write Lock)**: Prevent race condition between locks
- **Result**: Thread-safe singleton with minimal overhead

## CLI Architecture

### Design Philosophy

Starmap's CLI follows these core principles:

1. **POSIX Compliance**: Standard Unix flag conventions (`-o`, `--output`)
2. **Discoverability**: Clear help text, intuitive command names
3. **Consistency**: Same patterns across all commands
4. **Ergonomics**: Short flags for common operations, sensible defaults

### Command Structure

Commands follow the **VERB-NOUN pattern** borrowed from kubectl and other modern CLIs:

```
starmap <verb> <noun> [arguments] [flags]
        ↓      ↓         ↓           ↓
     action  resource  identity   modifiers
```

**Examples:**
```bash
starmap models list                    # resource=models, subcommand=list
starmap providers fetch anthropic      # resource=providers, subcommand=fetch, arg=anthropic
starmap update openai                  # verb=update, arg=openai
```

**Command Groups:**
- **Setup Commands**: Getting started (auth, deps)
- **Catalog Commands**: Working with catalog resources (authors, models, providers, update)
- **Server Commands**: Running the API (serve)
- **Development Commands**: Debugging and exploration (embed, validate)
- **Additional Commands**: Utilities (completion, version, help)

### Flag Architecture

#### Global Flags (Reserved)

These flags are **always available** and must not be overridden by commands:

| Short | Long | Purpose | Notes |
|-------|------|---------|-------|
| `-v` | `--verbose` | Verbose output | Sets log level to debug |
| `-q` | `--quiet` | Minimal output | Sets log level to warn |
| `-o` | `--output` | Output format | table, json, yaml, wide |
| `-h` | `--help` | Show help | Built-in Cobra flag |

**Why `-o` for output?**
- Avoids conflict with embed cat's `--filename` (`-f`)
- Matches common tools like `gcc -o output`
- Frees up `-f` for `--force` in commands that need it

#### Resource Filter Flags

Added programmatically via `globals.AddResourceFlags()`:

| Short | Long | Purpose |
|-------|------|---------|
| `-p` | `--provider` | Filter by provider |
| | `--author` | Filter by author |
| | `--search` | Search term |
| `-l` | `--limit` | Limit results |

#### Command-Specific Flags

Commands define their own flags that do not conflict with global flags:

**Update Command:**
- `-f` / `--force` - Force fresh update
- `-y` / `--yes` - Auto-approve changes
- `--dry-run` - Preview changes without publishing

**Embed Commands:**
- Custom help flag (`-?`) frees up `-h` and `-f`
- `ls -h` - Human-readable sizes (like Unix ls)
- `cat -f` - Show filename before content

### Architectural Decisions

#### 1. Positional Arguments vs Flags

**Decision**: Use positional arguments for **identity/resource**, flags for **options/modifiers**

**Rationale:**
```bash
# ✅ Good: Resource is positional, options are flags
starmap update openai --dry-run

# ❌ Avoided: Resource as flag feels less natural
starmap update --provider openai --dry-run
```

**Pattern:**
- Positional = "What to act on" (which provider, which model)
- Flags = "How to act" (dry run, force, output format)

#### 2. Breaking Changes Strategy

**Decision**: Clean breaks acceptable for young projects (<1.0)

**Rationale:**
- Project is pre-1.0, rapid iteration beneficial
- Clear communication via commit messages
- Deprecation periods add complexity without benefit at this stage
- Post-1.0: Will use proper deprecation (6-12 months)

**Example from Phase 2:**
```bash
# Before (v0.x)
starmap update --provider openai

# After (v0.x+1) - Clean break
starmap update openai

# Commit message included migration guide
```

#### 3. Custom Help Flags

**Decision**: Allow command groups to override `-h` with custom patterns

**Rationale:**
- Embed commands need Unix-like flags (`ls -h` for human-readable)
- Solution: Parent command defines `-?` for help
- All subcommands inherit this, freeing `-h` and `-f`

**Implementation:**
```go
// Parent: internal/cli/app/commands.go
cmd.PersistentFlags().BoolP("help", "?", false, "help for embed commands")

// Now subcommands can use -h
LsCmd.Flags().BoolVarP(&lsHuman, "human-readable", "h", false, "...")
```

#### 4. One Canonical Flag Spelling

Before launch, each option has one long name and at most one conventional short
name. Starmap does not retain hidden aliases or deprecated flag spellings that
would become permanent compatibility surface. For example, structured output
uses `--output`/`-o`, and update previews use `--dry-run`.

### Implementation Details

**Framework**: [Cobra](https://github.com/spf13/cobra) - Industry-standard Go CLI library

**Key Files:**
- `internal/cli/app/execute.go` - Root command and global flags
- `internal/cli/app/commands.go` - Command registration
- `internal/cli/globals/` - Shared flag utilities
- `internal/cli/commands/*/` - Individual command implementations

**For the CLI reference and implementation guidelines**, see **[CLI.md](CLI.md)**.

## Core Package Layer

### Catalogs Package

Location: `pkg/catalogs/`

**Purpose:** Immutable catalog product plus a separate advanced construction type

**Key Types:**
- `Catalog` - Concrete immutable catalog returned to consumers
- `Builder` - Concrete mutable construction type for sources/plugins and update pipelines
- `Reader` - Narrow algorithm-input interface implemented by both types
- `Model`, `Provider`, `Author`, `Endpoint` - Core data types
- Collections: `Providers`, `Authors`, `Models`, `Endpoints`

**Storage Backends:**
- Memory (testing)
- Filesystem (development)
- Embedded (production)
- Custom FS (S3, GCS, etc.)

**Thread Safety:** Value semantics, all List() methods return slices of values (not pointers)

See [pkg/catalogs/README.md](../pkg/catalogs/README.md) for details.

### Generation manifest contract

`catalogs.GenerationManifest` is the transport-neutral identity and audit record
for one immutable catalog payload. P3.1 defines the contract. P3.2 and later
store work is responsible for committing and activating it atomically.

| Manifest field | Meaning |
|---|---|
| `manifest_version` | Version of the manifest envelope itself |
| `schema_version` | Version of the canonical catalog payload schema |
| `generation_id`, `generated_at` | Immutable generation identity and UTC creation time |
| `payload` | SHA-256 checksum, exact byte size, and canonical media type |
| `validation` | Validator version/time, overall status, counts, and named check results |
| `sync_run_id` | Correlation ID for the synchronization attempt that built the candidate |
| `source_observations` | Source/observation IDs and evidence checksums needed for audit and replay |
| `review_candidates` | Ordered excluded offerings with a linked source observation |
| `completeness`, `degraded`, `degradation_reasons` | Separate record-coverage and quality/fallback state |
| `consumer_compatibility` | Inclusive catalog-schema range, independent of binary versions |

Publication requires a passed validation report, no failed checks, and valid
checksums. It also requires a non-empty observation set and consistent quality
state. Review candidates must use canonical order and match their source
observations. The schema version must be in the declared consumer range.

The JSON Schema, example manifest, and exact payload fixture are in
`pkg/catalogs/testdata/generation/`.

### Catalog distribution artifact

`pkg/catalogs/artifact` packages one validated `catalogs.Generation` as a
deterministic archive plus detached in-toto statement. The archive contains a
strict descriptor, the complete generation manifest, and the exact canonical
payload. Rebuilds of identical inputs produce the same bytes. Opening revalidates
the manifest/payload binding, member descriptors, compatibility identity, and
all statement subjects before returning a generation. See
[Catalog Artifact Format](CATALOG_ARTIFACT_FORMAT.md).

Generation IDs are immutable logical IDs. SHA-256 independently content-addresses
the payload and archive. Schema compatibility is not coupled to binary versions.

Release staging writes archive, statement, and checksum as one fsynced atomic
directory. Exact retries are idempotent. Starmap reports same-generation byte
changes as typed conflicts. The GitHub tag workflow uploads these assets without an
overwrite flag.

Portable import is explicit and opt-in. `artifact.VerifyRelease`
strictly verifies the checksum asset, archive, detached statement, schema
compatibility, and a caller-owned `PublisherVerifier`. No Starmap constructor
accesses release data. `acquisition.Syncer.ImportRelease` then reconciles the
verified generation as a `release_artifact` observation with the human
workspace and last-known-good baseline. Release facts rank above the embedded
fallback and below human evidence. Only the resulting validated candidate
enters generation-store CAS and atomic publication, so failure retains current
state and rollback can reactivate the exact prior retained generation.

`pkg/catalogs/remote` owns the online Starmap-to-Starmap wire protocol. It reads
the current strict manifest or a retained generation-addressed manifest, then
fetches the exact generation-addressed canonical payload. Strict media type,
body bounds, catalog-schema compatibility, size, and checksum validation all
precede decode and compare-and-swap publication. The same module owns the sole
`catalog.published` SSE event shape: generation ID plus matching positive
event-ID/sequence, with comment heartbeats carrying no publication identity.
The parser bounds individual lines to 64 KiB and cumulative frames to 256 KiB.
The client sends a request only with a positive integer resumption ID.

The opt-in public `remote` package composes that protocol into a reactive
consumer. The configured origin is its publisher identity. Production origins
require HTTPS, and TLS must verify the certificate chain. The client rejects
cross-origin redirects. It permits plain HTTP only for loopback addresses.

The subscriber requires a `storage.Store` that the caller owns.
`remote.NewContext` loads its verified current generation under the caller
context. It starts no goroutine or remote request.

An optional pinned bootstrap
commits only into an empty store. A durable current generation wins. Corrupt or
unavailable durable state causes construction to fail. `State` returns one
atomic catalog, generation identity, payload checksum, timestamp, and sequence.

`Start(ctx)` verifies and activates current state. It subscribes to SSE and
closes the fetch-to-subscribe race with another verified current fetch. The
caller context owns reconnection. Each reconnect uses `Last-Event-ID` when it is
available. It then fetches and verifies current state. Correctness does not
depend on replay.

A digest-equal new identity advances the durable and atomic identity. It emits
one generation event. It does not replace the immutable catalog pointer or emit
model changes. Duplicate generation IDs and stale retained events do not
republish or regress the catalog. A nonterminal initial remote failure keeps the
verified local state and starts streaming recovery.

The subscriber closes and joins each stream reader. The validated 20-second
heartbeat and 60-second liveness defaults reconnect a silent or half-open
stream. Caller cancellation and bounded `Close` own termination during the
initial fetch. Normally, the subscriber does not poll.

An optional `PollingFallbackPolicy` activates after its configured stream
failure threshold. It serializes conditional current-manifest requests in the
reconnect loop at the configured rate. It does not create a parallel scheduler.
A successful stream catch-up stops fallback before event consumption resumes.
`PollingFallbackStatus` reports the mode, entries, polls, and modified
responses. It does not treat stream liveness as catalog freshness.

HTTP 401 and 403 are terminal for stream open, addressed fetch, catch-up, and
conditional fallback polling. The one-shot lifecycle does not retry invalid
credentials or access policy.

Production health keeps publisher delivery, subscriber transport, and catalog
freshness distinct. `server.Health()` reports the active generation timestamp
and post-commit hook counters. It also reports connected SSE state, successful
delivery times, and each backpressure or write termination.

`remote.Subscriber.Health()` reports stream, retry, and polling state. It also
reports received events, catch-up, generation age, retry count, and a
secret-free error. Heartbeats update
only transport liveness. Catalog age is always derived from the atomic active
generation timestamp. See
[Remote Catalog Protocol](REMOTE_CATALOG_PROTOCOL.md).

### OpenRouter catalog compatibility adapter

`internal/server/openrouter` is one concrete server-owned adapter over the
immutable catalog interface. It implements the exact
`GET /api/v1/model/{author}/{slug}` and
`GET /api/v1/models/{author}/{slug}/endpoints` discovery routes without adding
OpenRouter transport types to `pkg/catalogs` or changing the human YAML model.
The adapter reads definitions and `DefinitionOfferings` directly. Generated
`endpoints.yaml` remains an inspectable digest-bound projection and is never a
runtime authority. The transport shape follows OpenRouter's current
[model-by-slug](https://openrouter.ai/docs/api/api-reference/models/get-a-model-by-its-slug)
and
[model-endpoints](https://openrouter.ai/docs/api/api-reference/endpoints/list-all-endpoints-for-a-model)
contracts.

Resolution first canonicalizes an author alias, then checks the canonical
author/slug identity and the catalog's precomputed model-alias index. A resolved
alias must still belong to the requested author. Ambiguous aliases remain typed
conflicts. The adapter returns them as deterministic not-found responses instead
of selecting a map entry.

The adapter accepts a suffix such as `:free` only when at least
one eligible offering defines that exact mode. The response contains only those
offerings and applies the mode's provider price. Unknown suffixes return 404.
Generated detail links honor the configured server path prefix. Authentication
failures use OpenRouter's numeric `401` envelope only on the two compatibility
route shapes. Native Starmap routes retain their existing error contract.

Model identity, description, dates, architecture, modalities, reasoning
controls, and supported parameters come from the authored definition.
Provider names, exact opaque provider model IDs, USD pricing, limits, cache
pricing, and serving eligibility come from provider offerings. Cache price
presence is not misreported as implicit caching. That field remains false until
an explicit provider fact exists. Endpoint order is the catalog's stable
provider/model-ID order.

The adapter excludes unavailable and retired offerings. Every included row
uses status `0` to mean catalog eligibility, not observed runtime health. The
model summary selects the least expensive eligible USD offering. It retains the
maximum eligible context as the aggregate model context. Starmap omits non-USD prices because this compatibility shape has no
currency field and Starmap does not invent exchange rates.

Latency, throughput, and uptime fields are optional transport fields and remain
absent without real provider-performance samples. Publisher health, SSE
liveness, and catalog generation age cannot populate them. If a deployment
adds a telemetry producer later, that producer must join samples inside this server adapter at
response time. Telemetry must not enter catalog YAML, generation identity, or
catalog freshness.

The online server and offline artifact are the only distribution
representations. A deployment at `starmap.agentstation.ai` uses the same
manifest, immutable generation, and SSE contract rather than a second mutable
channel/promotion protocol. The
[Catalog Distribution Trust Model](CATALOG_DISTRIBUTION_TRUST.md) defines
channel-specific trust roots and availability and freshness tradeoffs.

The external pinned-artifact composition makes air-gap startup executable. It
uses a compile-time archive digest as its trust root and blanks provider
credentials. It sends no HTTP request. It verifies the checksum, statement, and
pin before activating the compatible generation in a caller-selected store. It
imports neither acquisition nor online server/remote
implementations. Embedded-only startup exercises the same no-network property
without requiring any artifact.

The embedded fallback has a separate checked-in budget gate for generation age,
canonical uncompressed payload size, deterministic compressed archive size, and
minimum provider/model coverage. Runtime readiness and hosted CI report distinct
evidence. See [Embedded Catalog Budgets](EMBEDDED_CATALOG_BUDGETS.md).

Repository-owned [Scheduled Catalog Generation](SCHEDULED_CATALOG_GENERATION.md)
runs daily or manually above the idempotent sync/generation boundary. It derives
new release identity only when catalog facts change, while retaining the exact
evidence-bearing payload checksum for integrity and audit. It validates and
attests before immutable semantic-digest release publication and never uses
Actions artifacts as runtime distribution.

The core library owns no scheduler, retry loop, lease, or startup goroutine.
Deployments invoke the explicit acquisition operation under their own
supervision and coordination policy.

### CatalogStore contract

`pkg/catalogs/storage.Store` persists a `Generation` (manifest plus exact payload)
and exposes `Current`, `Get`, and `Commit`. Every commit is compare-and-swap:
the caller supplies the expected current generation ID, with an empty ID meaning
the store must still be empty. Implementations validate the manifest and payload
before storage, retain old immutable generations, return caller-owned bytes, and
make an identical retry idempotent.

The normative caller and adapter obligations live in
[CATALOG_STORE_CONTRACT.md](CATALOG_STORE_CONTRACT.md).

| Adapter | Baseline P3.2 mechanism | Later hardening owner |
|---|---|---|
| Memory | Locked immutable map and current ID | Reference semantics/conformance |
| Filesystem | Cross-instance advisory commit lock plus fsynced immutable directory/current rename | P3.3/P3.5 durability and same-base CAS complete |
| Object | Immutable manifest/payload objects plus version-conditional current object | P3.9 in-memory protocol faults plus P8.11 production S3-compatible ETag/CAS, corruption, rollback, concurrency, and reopen matrix |

The shared conformance suite covers empty reads, commit/current/get, immutable
ownership, durable reopen, retained history, idempotent retries, stale CAS,
checksum rejection, generation-ID collisions, and cancellation. Passing the
baseline suite does not substitute for the later adapter-specific fault gates.

The concurrent same-base matrix opens independent adapters over one backend and
requires exactly one success and one typed conflict. Filesystem writers
coordinate through a context-aware advisory lock shared across processes.

The filesystem adapter rejects symbolic-link substitutions for its owned root,
generation tree, lock/current entries, manifests, and payloads before reading
or mutation. The release staging boundary applies the same rule to lifecycle
roots, generation directories, and immutable assets. These checks assume the
deployment protects the parent path from a hostile same-UID concurrent actor.

Starmap owns no relational adapter. An embedding application may implement
`storage.Store` with SQLite, MySQL, PostgreSQL, or another database. The
application owns its driver, schema, migrations, credentials, pool, backups,
lifecycle, and transaction behavior. It injects the store through
`starmap.WithCatalogStore`.

For deployments without a persistent filesystem,
`pkg/catalogs/storage/s3.Backend` adapts a caller-owned AWS SDK v2 S3 client to
`storage.ObjectBackend`. The caller owns endpoint selection, region,
credentials, retry policy, HTTP transport, observability, and client lifecycle.
The constructor is inert. The adapter requires a non-empty ETag on every
successful read and write, translates immutable creation to
`If-None-Match: *`, translates pointer promotion to `If-Match: <ETag>`, and
rejects unconditional writes. An S3-compatible endpoint that rejects
conditional writes fails explicitly. Starmap never falls back to
last-writer-wins.

The protocol-level test server exercises the store contract
through the real AWS SDK HTTP stack. It tests same-base CAS, restart, reopen,
retained rollback, digest corruption, and failure preservation.

Storage selection belongs to the server deployment, before `server.New`:

- standalone `starmap serve` uses the CLI's filesystem store by default.
- an embedding application selects filesystem or object mode. It validates the
  path or client, bucket, and prefix inputs. It constructs the store and injects
  it through `starmap.WithCatalogStore`.
- `server.New` consumes the constructed `*starmap.Client`. The server package
  never discovers credentials, opens a database, creates an S3 client, or owns
  storage lifecycle.

The isolated `testdata/consumers/server-storage` module makes both production
compositions executable. For each mode, it constructs the store without I/O
and seeds a validated immutable generation. It starts the public server and a
reactive SSE subscriber. It then publishes, pushes, shuts down, reopens the
store, and verifies the generation and catalog. The
ordinary read-only, server, and remote consumer closures explicitly exclude
AWS/Smithy. Only the opt-in storage module imports the S3 adapter.

`Builder.Save` and `Builder.SaveTo` materialize the human YAML workspace using
replacement semantics for its managed author-model and provider-model trees,
so deleted records cannot survive a save/reload. Authored records live under
`authors/{author}/models` and own canonical identity plus intrinsic facts.

Provider records live under `providers/{provider}/models`, retain their exact
opaque provider ID and serving facts, and link explicitly to one authored
record through `model: author/slug`. Every model record exposes the same
complete Boolean feature matrix for hand editing. `false` is the conservative
projection default and `null` remains explicit uncertainty. Numeric limits are
never fabricated as zero merely to complete the visual schema. It deliberately
preserves unmanaged neighboring files such as logos and operator notes. Direct
builder saves are construction tools.

Normal Starmap publication commits the immutable generation first. It then
atomically projects YAML plus a deterministic digest-bound `endpoints.yaml` join.
`endpoints.yaml` is inspectable generated output, never an independent
authority. Production readers consume the immutable catalog generation, while
explicit updates treat semantic human source-record changes as local
observations.

There is no implicit filesystem watcher. A caller explicitly constructs an
`acquisition.Syncer` and reloads the human catalog workspace with
`syncer.Sync(ctx, sync.WithSources(sources.LocalCatalogID))`. The CLI uses
`starmap update --source local`. A semantic change publishes exactly one
immutable generation and event, while unchanged or formatting-only input
publishes none.

`Client.Rollback` validates and decodes a retained generation before mutation.
It binds the pre-rollback workspace semantic digest. It then reactivates the
target through the catalog store's compare-and-swap. That store transition is
the sole durable commit point. In-memory reads and one publication event then
move to the exact target payload.

YAML projection deterministically restores
the target's prior workspace semantic digest and provenance. If a human edits
the workspace between rollback preparation and projection, the committed
generation remains active. Projection preserves the human edit, and the result reports
pending repair. Repeating rollback to the current durable generation is
idempotent and emits no second event.

The root client makes that dependency explicit. Each non-dry manual, remote,
server-triggered, or scheduled mutation requires `WithCatalogStore`. The
preflight runs before source fetch, custom callbacks, remote HTTP, or scheduler
startup and returns a typed `errors.ConfigError` when the store is absent.

Callers do not need a store for read-only construction or `Catalog`. Dry-run
synchronization also works without a store. `NewContext` carries the caller's cancellation and deadline
through durable-current loading and projection repair. `New` is the
background-context convenience wrapper.

The CLI's `catalog_path` names the one
human catalog workspace and defaults to `~/.starmap/catalog`. Its passive machine-owned
catalog store defaults separately to `~/.starmap/state/catalog`. Constructing
either composition creates no directory. Workspace and state roots must not
contain one another. The same pre-read validation rejects an active models.dev
cache or source-checkout root that contains, equals, or sits beneath the
workspace.

A selected workspace containing `current`, `generations/`, or `.commit.lock`
causes `errors.LegacyCatalogLayoutError` before any mutation. The operator must
run `starmap migrate catalog`. That command takes both catalog locks. It
validates the current and each retained generation against the running schema.
It then relocates the store, verifies current, and projects canonical human YAML.

A process-visible failure rolls the relocation back. If another actor recreates
the vacated path, rollback preserves both paths. It returns a typed conflict
instead of deleting concurrent data. Operators must
stop every older Starmap process before migration and must not restart it,
because those binaries do not understand the path's new human-workspace
meaning.

An exit after the atomic move is recoverable because startup activates
the relocated durable current and repairs the still-missing projection without
another generation commit. An older binary rejects a newer manifest schema
before moving the store.

Generation
locks, current pointers, retained generations, and their temporary candidates
remain under the catalog-store root. Atomic YAML projection alone stages beside
the workspace so same-filesystem rename remains possible. Projection cleans its
hidden staging. The provider-YAML loader never traverses the sibling digest
marker.

Projection and repair share a nonblocking OS advisory writer lock in
another sibling file. A competing process receives a typed conflict. Readers
take no lock and observe the complete directory before or after atomic
promotion. OS process exit releases ownership even though the empty lock file
remains. Cache, source evidence, logs, configuration, YAML, and immutable
generations remain separate lifecycle domains.

An explicit catalog workspace is optional only when its path does not exist.
Construction loads an existing workspace exactly as human YAML. It
does not pre-merge the running binary's embedded revision. A missing workspace
uses the verified embedded bootstrap in memory. Only an explicit update seeds
the workspace.

Malformed provider, author, and provenance structure plus filesystem
failures remain typed fatal errors. Individual malformed provider-model YAML
files enter a typed `LoadReport` quarantine. Valid siblings can still form a
degraded local observation. Embedded bootstrap and atomic projection validation
require an empty report and remain fail-closed.

When a configured CatalogStore has a current generation, that durable generation is
authoritative during construction. Only an explicit reload or update reconciles
the workspace. Construction does not silently replace the active generation.

The embedded bootstrap manifest binds these fields:

- generation ID and time
- catalog schema version
- semantic SHA-256
- exact payload SHA-256 and byte size

The `New` constructor verifies both identities offline before publication.

Runtime bootstrap reads `generation-payload.json.gz`, a generated copy of the
canonical JSON bytes. Decompression enforces the manifest size and the catalog
payload limit. Startup rejects missing files, corrupt gzip data, trailing data,
invalid records, and mismatched catalog identities.

The YAML catalog remains the authoring source. The manifest generator and
release promotion write deterministic compressed payloads. The catalog generation
gate compares the payload with the authored YAML. An unchanged generation keeps
its identity, timestamps, and payload bytes.

Completed publication retries retain their accepted receipt, checkpoint, and
source commit. Historical verification permits a missing compiled payload at
that source commit. It still verifies the YAML catalog, manifest, endpoint
projection, and publication evidence. A compiled payload, when present, must
pass all integrity checks. New publication staging always requires the payload.

`Client.Readiness` reports the generation metadata and age.
`WithEmbeddedBootstrapMaxAge` and `WithEmbeddedBootstrapMaxSizeBytes` make the
HTTP readiness endpoint fail with stable reason codes while an out-of-budget
bootstrap remains active. A committed generation supersedes bootstrap budgets.
The CLI/server composition root accepts the same policies through
`embedded_bootstrap_max_age` and `embedded_bootstrap_max_size_bytes` (or their
uppercase environment-variable forms).

`starmap migrate catalog` safely reassigns the on-disk path that briefly held
the current generation-store format before the single human-workspace contract
was chosen. This storage-layout migration remains necessary for development
installations and is distinct from catalog payload compatibility, which is not
retained before launch.

### Internal Reconciler

Location: `internal/catalog/reconciler/`

**Purpose:** Multi-source data reconciliation with conflict resolution

**Key Components:**
- `Reconciler` concrete engine
- `Strategy` - Resolves conflicts
- `authority.Table` - The one executable field inventory and source order
- `Result` - Reconciliation outcome with changeset and metadata

**Strategies:**
1. **AuthorityStrategy** - Field-level authority priorities
2. **SourceOrderStrategy** - Fixed source precedence order

**Pipeline:**
1. Fetch catalogs from all sources
2. Merge using configured strategy
3. Detect changes vs baseline
4. Generate changeset with provenance
5. Return result

**Field Policies:**
`pkg/catalogs/authority/authority.go` is the sole executable inventory for reconciled
model, provider, and author fields. The merger iterates its immutable policies
directly. Focused executors for structured fields accept the selected policy
and contain no source-order table of their own. Tests verify schema coverage,
real reflection paths, complete policy metadata, defensive copies, and
deterministic selection.

Presence is part of field evidence, not inferred from a Go zero value.
Description, feature, limit, and open-weights records distinguish omitted,
explicitly unknown, and known values. Normal readers keep scalar fields.

Algorithms and source adapters use `DescriptionValue`,
`ModelFeatures.Support`, `ModelLimits.Value`, and `OpenWeightsValue` when the
distinction matters. Human model YAML renders every Boolean capability as an
editable checklist. An unobserved capability projects as the conservative
`false` default. An explicitly unknown capability remains `null`.

Reconciliation recognizes untouched generated defaults as projection state,
not synthetic local evidence. A later real source claim can replace them.
For non-Boolean fields, omission still means no claim. `null` means unknown.
Starmap treats an explicit `0` or `""` as known. Provider and models.dev decoders retain
the wire-level distinction, and immutable JSON payloads, deep copies,
reconciliation, and change detection preserve it.

See [the internal reconciler documentation](../internal/catalog/reconciler/README.md)
for implementation details. Consumers use `acquisition.Syncer`, not this
package directly.

### Catalog Authority Policy

Location: `pkg/catalogs/authority/`

**Purpose:** Shared field-level source authority policy for immutable catalog
read views and reconciliation

**How It Works:**
- Each field family has one `Policy`
- `SourceOrder` is highest to lowest
- Merge and empty-value behavior are explicit
- Pattern matching supports nested field families
- Source order determines provenance authority instead of arbitrary scores

**Example Authorities:**

```go
// Pricing - a valid provider observation wins atomically.
{
    Resource:    sources.ResourceTypeModel,
    Path:        "Pricing",
    SourceOrder: []sources.ID{
        sources.ProvidersID,
        sources.ModelsDevHTTPID,
        sources.ModelsDevGitID,
        sources.LocalCatalogID,
        sources.EmbeddedCatalogID,
    },
    Merge: authority.MergeReplace,
    Empty: authority.EmptyAbsent,
}
```

[CATALOG_AUTHORITY_POLICY.md](CATALOG_AUTHORITY_POLICY.md) documents the complete
table and its semantics.

Source decoding uses scoped strictness rather than a global permissive or
strict mode. Identity and container type drift rejects its source/record scope.
Decoders preserve unknown additive members inside extensions or classify them as
reviewable evidence before promotion. The executable inventory and rationale
appear in [SCHEMA_DRIFT_POLICY.md](SCHEMA_DRIFT_POLICY.md).
`pkg/sources.SchemaDriftPolicies` exposes that inventory.

### Catalog Dependency Direction

The `pkg/catalogs` tree does not import a package from the repository-wide
`internal` tree. Stable policy contracts live in public concept packages.
Catalog-only implementation policy lives below `pkg/catalogs/internal`.

- `pkg/catalogs/authority` owns the one field-authority table.
- `pkg/sources/payload` owns bounded source decoding and partial-result errors.
- `pkg/catalogs/internal/resourcepolicy` owns catalog limits, file modes, the
  store lock delay, and the remote client timeout.
- `internal/bootstrap` verifies the generated payload in `embedded.FS` for runtime startup.
  Its authoring builder reads YAML through `catalogs.WithFS`.
  The catalog package does not select a repository-owned filesystem or write path.

`scripts/verify-catalog-dependency-direction.sh` enforces conditions `SM-D01`
through `SM-D08`. Its mutation test proves that each prohibited edge fails
independently. Both commands run in the standard repository verification gate.

### Sources Package

Location: `pkg/sources/`

**Purpose:** Reentrant observation boundary for external catalog data

**Source Interface:**

```go
type Source interface {
    ID() ID
    Observe(ctx context.Context, opts ...Option) (Observation, error)
    Cleanup() error
    Dependencies() []Dependency
    IsOptional() bool
}

type Observation struct {
    ID               string
    SourceID         ID
    ObservedAt       time.Time
    Revision         Revision
    Completeness     ObservationCompleteness
    Status           ObservationStatus
    Records          ObservationRecordCounts
    Issues           []ObservationIssue
    EvidenceChecksum string
    Catalog          *catalogs.Catalog
}
```

`Observe` returns one immutable result directly. Implementations are safe for
repeated and concurrent calls and never require stateful `Fetch` then `Catalog`
ordering. Each call builds its mutable candidate off to the side and publishes
only the resulting immutable catalog.

Observation construction encodes the normalized catalog and binds its SHA-256
evidence checksum. It derives an event ID from source, time, revision,
completeness, status, and checksum. Adapters prefer HTTP ETags and exact Git
commits when available. Until transports expose those revisions, adapters use
the normalized content digest rather than inventing an upstream revision.

models.dev transport loaders execute per observation and honor that source
instance's configured directory. No package-level `sync.Once` or cached parsed
API survives between scheduled/manual calls. The HTTP transport may still reuse
a validated on-disk response under its explicit cache policy, while parsing it
again for every observation. A versioned sidecar binds cache origin,

A versioned sidecar binds cache origin,
validation time, ETag/Last-Modified, and the raw response checksum to the exact
`api.json` bytes. Only a checksum-matching sidecar can supply conditional
headers or establish freshness. After TTL, the client prefers ETag and uses
Last-Modified as the fallback validator. A valid `304 Not Modified` refreshes
the sidecar without transferring or rewriting the catalog body, and its exact
validator becomes the observation revision. A missing/mismatched sidecar forces
an unconditional fetch and can only degrade to unverified stale fallback.

The cache retains embedded origin across reuse. It therefore never becomes a
successful fresh HTTP observation. Git verification checks/builds its
configured checkout for every observation. Because Git is an explicit
verification transport, callers must supply an exact 40- or 64-character commit
through `sync.WithModelsDevGitCommit` (or the corresponding CLI flag). Branch
names and empty revisions fail validation before clone/fetch. The Git client

The Git client
fetches that object, uses a forced detached checkout, verifies `HEAD`, hashes
`bun.lock`, runs `bun install --frozen-lockfile`, and rejects any lockfile
mutation. Its observation revision records the exact Git commit. It also
records the lockfile path and SHA-256. This record lets a consumer reproduce the build input after
the remote branch moves.

The pipeline validates every observation before reconciliation. Durable
generation manifests preserve the exact observation ID, UTC time, revision,
completeness, typed status, and evidence checksum. They never substitute the
final reconciled catalog checksum for source evidence. A partial observation
forces partial/degraded generation state.

Observation outcomes use one explicit policy:

- the pipeline retains a non-nil source error as a partial or degraded attempt.
  It uses a bounded empty candidate when the adapter returned no usable catalog.
  Non-strict synchronization may reconcile other valid sources against the
  last-known-good baseline. `RequireAllSources` fails, and cancellation stops.
- `RequireAllSources` is a pre-publication health contract, not only a
  dependency preflight. Each configured source must return one
  `Complete`/`Succeeded` observation with at least one model. Skipped
  dependencies, missing credentials, quarantine, stale/bootstrap fallback,
  volume collapse, missing observations, and unexplained empty results fail
  before reconciliation.
- a usable incomplete result returns nil error with `partial`/`degraded` state
  and typed issues, so valid sibling providers/records remain reconcilable.
- issue scope is exactly `record`, `provider`, `source`, or `stale_fallback`.
  record/provider issues name their subject and every issue carries a stable
  code and message.
- missing provider credentials/configuration and provider fetch failures are
  provider-scoped partial degradation, not successful empty live fetches.
- stale last-known-good fallback is explicitly degraded (and can remain
  structurally complete), never mislabeled as a fresh success.
- valid fields from partial observations remain eligible at their normal
  authority position. Their durable provenance records status, completeness,
  accepted and rejected counts, and stable issue codes.
- a stale cache or bootstrap fallback may fill an absent fact but cannot
  regress a known baseline fact.
- source absence is never lifecycle evidence. Complete omission, record
  quarantine, source failure, and model-count regression retain the baseline
  model and provenance.
- an offering without a reviewed canonical model link stays unpublished. A
  durable review candidate identifies its exact source observation.
- a source-attributed count regression adds a provider-scoped
  `volume_collapse` issue and makes the observation partial/degraded. And
- `Fresh` rejects an empty-baseline publication if any observation reports
  degraded or partial state.

**Source Types:**
- **Provider APIs** (`sources.ProvidersID`) - Real-time model availability
- **models.dev HTTP** (`sources.ModelsDevHTTPID`) - Default production input,
  with validated disk-cache and embedded last-known-good fallback
- **models.dev Git** (`sources.ModelsDevGitID`) - Explicit build/verification
  transport. Never runs alongside HTTP in one sync
- **Local Catalog** (`sources.LocalCatalogID`) - Semantic values read from an
  existing human catalog workspace
- **Release Artifact** (`sources.ReleaseArtifactID`) - Explicitly imported,
  checksum/statement/compatibility/publisher-verified facts. Reconciled above
  embedded fallback and below semantic human evidence
- **Embedded** (`sources.EmbeddedCatalogID`) - Verified lowest-authority
  revision in the binary. It forms a separate observation without external
  dependencies. It seeds an absent workspace and fills gaps without replacing
  semantic human edits

See [pkg/sources/README.md](../pkg/sources/README.md) for details.

## Connected Catalog Runtime

Location: `runtime/runtime.go`, `runtime/options.go`, `runtime/policy.go`,
`runtime/layers.go`, `runtime/status.go`, `runtime/vocabulary.go`,
`runtime/status/`, `runtime/source/`, `internal/catalog/settings`

**Purpose:** Serve one effective catalog from a verified embedded baseline, a
configured catalog source, and retained provider observations

`starmap.New` stays offline. The connected constructor is `runtime.Open` in
`github.com/agentstation/starmap/runtime`. It serves the verified embedded
catalog before the first upstream reply. The
`Catalog` and `State` methods therefore never wait for the network.

The `Open`
call starts the source schedule and the acquisition schedule, then returns. The
`Status` call reads retained state only and reaches no external system. The
`Close` call is idempotent. It joins runtime-owned work within thirty seconds.

### Vocabulary and contract leaves

The runtime package carries the attested source machinery. Two leaf packages
carry the public names that a reader of the runtime needs. A package that uses
one of those names therefore pays for no source machinery.

| Package | Owns | Depends on |
| --- | --- | --- |
| `runtime/status` | `Status`, `Health`, `Freshness`, `SourceKind`, and `SourceHop` | `pkg/sources` and the standard library |
| `runtime/source` | `Source`, `Watcher`, `IdentityAdopter`, and `Read` | `pkg/catalogs`, `runtime/status`, and the standard library |

The `runtime` package keeps every published name as a type alias, and it keeps
the `Source` prefix that each contract name had. A caller selects the import
path that matches its own dependency budget. The `server`
package renders the status vocabulary, and the `remote` package implements the
source contract. Neither package imports `runtime`.

### Layers

The runtime keeps four layers and rebuilds the effective catalog from them.

| Layer | Content | Retained at |
| --- | --- | --- |
| Embedded baseline | The verified catalog that the binary compiles in | The binary |
| Catalog source | The last verified upstream generation and its payload | `<state>/catalog-runtime/source.json` |
| Provider observations | One retained record for each acquired provider | `<state>/catalog-runtime/providers/` |
| Effective catalog | The immutable result that `Catalog` returns | Memory |

A restart reloads the retained layers, so the runtime serves the last upstream
catalog with no network reply. One retained layer record is at most 64 MiB.

### Passive recovery permission

`InspectRetainedDirectory` verifies private runtime structure. It does not
establish current admission permission.

`InspectRetainedCatalogPermission` checks a stopped consumer against its
configured source policy and selected authority head. The host separately
verifies the selected catalog payload and fences writers. The inspector reads
existing owner, seed, and permission records. It starts no connected runtime
or source acquisition.

The returned capability retains the original native identities and record
digests. Its `Check` method rereads those records and checks current expiry.
The host seals `Record` and `Digest` with the complete recovery decision before
releasing components. After restart, fresh inspection must match that sealed
record. Inspection never creates or repairs evidence, clears uncertainty, or
extends receipt expiry.

Ordinary catalogs need no qualified UTC sample. Internal authority catalogs
require their original configured authority and a qualified current sample.
Missing, uncertain, expired, changed, or withdrawn permission refuses the
affected activation. An uncertain checkpoint needs separate source-owner
verification. A cache lifetime cannot replace the authority receipt contract.

### Source kinds

`STARMAP_CATALOG_SOURCE` selects exactly one source kind.

| Kind | Reads | Safe identity |
| --- | --- | --- |
| `public` | The public `agentstation/starmap` catalog channel on GitHub | `public_github` |
| `github` | A configured GitHub repository and channel | `github:<repository>#<channel>` |
| `starmap` | Another Starmap server over the versioned HTTP protocol | `starmap_cascade` |
| `file` | A local catalog artifact path | `local_file` |
| `embedded` | The compiled baseline only, with no request | `embedded` |

Source selection is terminal. A custom kind never falls back to the public
GitHub channel, because a silent fallback would replace a chosen publisher.

### Startup policies

`STARMAP_CATALOG_SOURCE_STARTUP_POLICY` decides what the runtime serves before
the first upstream reply.

| Policy | Behavior |
| --- | --- |
| `prefer_source` | Serve the embedded baseline, then replace it with the first verified upstream generation. This is the default. |
| `require_source` | Stay unusable until one verified upstream generation is active. `Open` reads the source one time and fails when that read fails. |
| `prefer_local` | Keep the retained local generation active and apply an upstream generation only on an explicit refresh. |

`require_source` names the evidence the runtime needs, not the lease. A replica
that another instance owns opens without a read and consumes the state that the
owner publishes.

### Catalog settings

`internal/catalog/settings` maps every canonical name onto exactly one runtime
option. No other catalog setting name exists. Each name also has a kebab-case
command flag that carries the same grammar and the same value.

| Environment name | Flag | Default |
| --- | --- | --- |
| `STARMAP_CATALOG_SOURCE` | `--catalog-source` | `public` |
| `STARMAP_CATALOG_SOURCE_URL` | `--catalog-source-url` | empty |
| `STARMAP_CATALOG_SOURCE_API_KEY` | `--catalog-source-api-key` | empty |
| `STARMAP_CATALOG_SOURCE_REPOSITORY` | `--catalog-source-repository` | `agentstation/starmap` |
| `STARMAP_CATALOG_SOURCE_CHANNEL` | `--catalog-source-channel` | `catalog/v2` |
| `STARMAP_CATALOG_SOURCE_SIGNER_WORKFLOW` | `--catalog-source-signer-workflow` | `.github/workflows/catalog-generation.yaml` |
| `STARMAP_CATALOG_SOURCE_TOKEN` | `--catalog-source-token` | empty |
| `STARMAP_CATALOG_SOURCE_POLL_INTERVAL` | `--catalog-source-poll-interval` | `1h` |
| `STARMAP_CATALOG_SOURCE_STARTUP_POLICY` | `--catalog-source-startup-policy` | `prefer_source` |
| `STARMAP_CATALOG_SOURCE_MAX_AGE` | `--catalog-source-max-age` | `6h` |
| `STARMAP_CATALOG_SOURCE_MAX_HOPS` | `--catalog-source-max-hops` | `8` |
| `STARMAP_CATALOG_SOURCE_ALIASES` | `--catalog-source-aliases` | empty |
| `STARMAP_CATALOG_ACQUISITION_ENABLED` | `--catalog-acquisition-enabled` | `true` |
| `STARMAP_CATALOG_ACQUISITION_INTERVAL` | `--catalog-acquisition-interval` | `4h` |
| `STARMAP_CATALOG_COALESCE_WINDOW` | `--catalog-coalesce-window` | `30s` |
| `STARMAP_CATALOG_WORKSPACE_PATH` | `--catalog-workspace-path` | `~/.starmap/catalog` |
| `STARMAP_CATALOG_STARTUP_SPREAD` | `--catalog-startup-spread` | `15m` |
| `STARMAP_CATALOG_TRANSFER_IDLE_TIMEOUT` | `--catalog-transfer-idle-timeout` | `2m` |
| `STARMAP_CATALOG_TRANSFER_MAX_DURATION` | `--catalog-transfer-max-duration` | `60m` |
| `STARMAP_CATALOG_REFRESH_TIMEOUT` | `--catalog-refresh-timeout` | `0`, which adds no cap |
| `STARMAP_STATE_DIR` | `--state-dir` | `~/.starmap/state/runtime` in the command-line application |
| `STARMAP_SCHEDULER_IDENTITY` | `--scheduler-identity` | a derived stable identity |

Starport reads the same suffixes under the `STARPORT_` prefix with the same
defaults. The aliases value is a comma-separated list. It accepts at most 16
entries of at most 128 bytes each.

The channel value names a branch, not a release. The source reads the channel
document from the repository contents endpoint at that ref with the media type
`application/vnd.github.raw+json`, so one request returns the file bytes. GitHub
freezes an immutable release at creation, so a mutable pointer cannot live on
one.

GitHub serves an anonymous client 60 REST requests per hour per address. One
changed cycle spends seven requests, and one unchanged cycle spends one.
Several runtimes on one address can exhaust that budget between polls. A
`STARMAP_CATALOG_SOURCE_TOKEN` value raises the budget to the authenticated
GitHub limit. The runtime keeps the token out of status, logs, and errors.

The source sends the stored entity tag on every poll, and an unchanged channel
answers `304 Not Modified` with no body. GitHub exempts a `304` from the primary
rate limit only when the request carries an `Authorization` header. With
`STARMAP_CATALOG_SOURCE_TOKEN` a `304` poll therefore costs nothing. Without a
token the same poll still spends one request of the anonymous 60 per hour, which
is the count above. The conditional request stays worthwhile in both cases,
because it saves the document body.

An acquisition interval of zero means one startup pass and no periodic work. A
false `STARMAP_CATALOG_ACQUISITION_ENABLED` value disables every automatic
acquisition. Explicit `Runtime.Sync` calls still run the configured acquirers.
A runtime without an injected acquirer runs upstream source refresh only.

The CLI and server compose provider acquisition with local and models.dev HTTP
observations. Both source groups use one refresh lease and publish independently.
A slow metadata request does not delay a completed provider publication window.
The runtime retains original source receipts with each accepted generation.
Failed or partial sources retain accepted facts and report degraded acquisition.

`STARMAP_CATALOG_ACQUISITION_SOURCES` selects permitted local acquisition inputs.
Use a comma-separated list of registered IDs: `providers`, `local_catalog`, `models_dev_http`, or `models_dev_git`.
Select only one models.dev form. An explicit empty value excludes every acquisition input.
Omission keeps the host collector defaults and existing retained source evidence.
The CLI flag is `--catalog-acquisition-sources`, and the YAML key is `catalog_acquisition_sources`.

This selection applies to scheduled acquisition, manual refresh, and retained inputs after restart.
Manual refresh rejects an explicitly requested excluded source before preparation.
Excluded observations cannot enter a published generation.
A restart rebuilds the accepted catalog without excluded local inputs before the client serves it.
The source set contributes to generation identity. Re-enabling an unchanged set can restore its prior accepted generation.

Source selection preserves the embedded or selected upstream baseline.
It does not turn GitHub pulls off. Use the separate catalog source policy for upstream access.
`STARMAP_CATALOG_ACQUISITION_ENABLED=false` stops automatic work but preserves explicit manual refresh and retained evidence.
Use the source list when the operator also intends to exclude an acquisition input.

For `models_dev_git`, set `STARMAP_CATALOG_MODELS_DEV_GIT_COMMIT` to an exact 40- or 64-character hexadecimal commit.
The CLI flag is `--catalog-models-dev-git-commit`, and the YAML key is `catalog_models_dev_git_commit`.
The pin applies to scheduled acquisition and manual refresh when no explicit manual pin replaces it.
The manual `--models-dev-git-commit` flag takes precedence when nonempty.
A missing or empty pin prevents Git acquisition before dependencies or source reads.

Go callers use `runtime.WithModelsDevGitCommit` to supply the same pin.
Omission preserves a pin on the supplied collector. Explicit empty clears that pin.
Changing the pin requires restart and leaves accepted observations until acquisition supplies a valid replacement.
A pin does not enable Git or permit an excluded source.

Go callers use `runtime.WithAcquisitionSources` for the same policy.
The runtime passes its explicit metadata selection to `SourceAcquirer`.
That request replaces the collector's constructor source defaults without changing its path, timeout, or dependency options.

Go callers add `runtime.WithSourceAcquirer` to select non-provider acquisition.
`acquisition.NewSourceAcquirer` accepts `sync.WithSources` for local input or one
models.dev transport. Git selection requires an exact commit and its configured
dependencies. Missing selected dependencies report an error. The constructor
reads no sources and installs no dependencies.

A source acquirer rechecks after the configured startup delay on every restart.
Provider timestamps cannot prove freshness for local or metadata sources.
Periodic work then follows the existing stable schedule. Scheduled metadata
uses the bounded input journal. If that journal reaches its limit, publication
returns an error and keeps the accepted generation.

`STARMAP_SCHEDULER_IDENTITY` replaces the derived identity. The derived value
is the first 16 hex characters of a SHA-256 over a process-local seed, the host
name, and the listen address. The seed lives at
`<state>/catalog-runtime/instance-seed` and never enters the catalog store, so
cloned replicas keep distinct scheduler phases.

### Timestamps

The runtime publishes five times and grades four of them.

| Value | What it measures | Graded as |
| --- | --- | --- |
| `generated_at` | When the served generation was built | `freshness` and `catalog_age_seconds` |
| `channel_updated_at` | When the origin published the channel. Every hop carries the same value. | `channel_freshness` and `channel_age_seconds` |
| the source check time | When this runtime last checked its own source | `source_check_freshness` |
| the acquisition success time | When the configured acquisition run last completed without an error | `acquisition_freshness` |
| `started_at` | When `Open` returned | not graded |
| `observed_at` | When the runtime built the report | not graded |

A zero time grades as `unknown` and never as `critical`, because no observation
supports a judgment yet. Each grade is `unknown`, `current`, `warn`, or
`critical`.

| Graded value | Warn at | Critical at |
| --- | --- | --- |
| Channel and served generation | 6 hours | 10 hours |
| Source check | 90 minutes | 2 hours |
| Acquisition | 5 hours | 8 hours |

### Freshness objective and the hop budget

The publisher runs every four hours at minute 17 and each consumer polls every
hour. The end-to-end objective is six hours. The objective applies to a direct
consumer and to an SSE-push chain. Each polling hop adds one poll interval, so
two polling hops exceed the objective. `STARMAP_CATALOG_SOURCE_MAX_HOPS`
bounds an accepted chain at 8 hops. One served source-chain document discloses
at most 16 hops.

A direct consumer of the public GitHub channel takes its request budget from
the `x-ratelimit-limit`, `x-ratelimit-used`, `x-ratelimit-remaining`, and
`x-ratelimit-reset` reply headers. The budget subtracts a reserved headroom and
divides by the measured requests for each cycle. Status warns at 80 percent of
the reported limit. A fleet above its budget uses authenticated conditional
polling or one central Starmap source.

### Egress

An offline `starmap.New` client makes no request. A connected runtime contacts
only the hosts its selected source names.

| Source kind | Contacted host | When |
| --- | --- | --- |
| `public` and `github` | The configured API root, `https://api.github.com` by default, plus the redirect target of the release asset download | At the startup pass and at each poll interval |
| `starmap` | The configured `STARMAP_CATALOG_SOURCE_URL` origin | At the startup pass, for each stream event, and on the conditional polling fallback |
| `file` and `embedded` | none | never |

Scheduled acquisition adds the configured provider APIs and non-provider sources.
The CLI and server default to models.dev HTTP for metadata acquisition.
Sigstore verification adds no request, because the binary compiles in its
trusted root. To stop every catalog request, set
`STARMAP_CATALOG_SOURCE` to `embedded` and set
`STARMAP_CATALOG_ACQUISITION_ENABLED` to `false`.

### Refresh lease

A shared store lets several replicas retain one generation record. The refresh
lease has a 90-second lifetime, a 30-second renewal interval, and an epoch. A
holder that loses the lease cancels its run within one renewal interval,
discards the results, reports `lease_lost`, and retries at its next phase. A
replicated deployment fences its durable commit with the epoch.

Active-active replicas require a store that supports the lease and a
conditional compare-and-swap on the generation record. A plain shared
filesystem volume serves one writer at a time.

## Root Package (starmap.Client)

Location: `client.go`, `update.go`

**Purpose:** Small provider-independent API for immutable catalog access,
serialized publication, rollback, and event hooks

### Concrete Client API

```go
type Client struct {
    // unexported state
}

func New(opts ...Option) (*Client, error)
func (c *Client) Catalog() *catalogs.Catalog
func (c *Client) Update(ctx context.Context, update UpdateFunc) (Publication, error)
func (c *Client) Activate(ctx context.Context, generation catalogs.Generation) (Publication, error)
```

The root package returns concrete `*Client`. Consumers that need substitution
define the smallest interface at their own use site. After `New` succeeds,
`Catalog` is non-failing, non-nil, O(1), and returns a retained immutable
generation. A nil `*Client` has a defined zero-value read: `Catalog` returns
nil. Storage-backed callers use `NewContext` so cancellation and deadlines
bound constructor I/O. `New` uses a background context for convenience.

The supported library, store, server, remote, and CLI compositions are pure Go
and execute with `CGO_ENABLED=0`. Repository-authored source has no
`import "C"`. Release archives and the container use the same cgo-disabled
contract. Reliability verification keeps the race suite explicitly
cgo-enabled because the Go race detector normally requires it. The
non-standard dependency budget is therefore independent of the optional
standard-library `runtime/cgo` implementation package.

## Embeddable Server Package

Location: `server/`

The public server constructor accepts a Starmap client. It returns a concrete
server.

The constructor opens no listener. It starts no goroutine.

`Serve(net.Listener)` starts the
server-owned services and blocks. `Shutdown(ctx)` first drains that `net/http`
server and then stops those services. `Handler` plus explicit `Start` support
programs that already own an `http.Server`. Those programs drain their own
server before calling Starmap `Shutdown`.

Catalog acquisition is an optional capability rather than a transitive
dependency of read-only serving. `server.Syncer` is the narrow input boundary.
`server.WithSyncer(acquisitionSyncer)` enables the update route. Without that
option, the route is absent. The public server dependency closure contains no
provider clients, acquisition pipeline, Google GenAI, gRPC, or cloud SDK
packages. The CLI explicitly composes the acquisition implementation and
uses this same public server package.

A connected runtime is optional in the same way. The narrow input boundary is
`server.ConnectedRuntime`, an interface with two methods. One method reports
the runtime status, and the other joins the runtime shutdown. The option
`server.WithRuntime(connected)` joins the server to one runtime, and
`*runtime.Runtime` satisfies that contract.

The server imports `runtime/status` for the vocabulary that it renders. It
imports no runtime implementation. A consumer that embeds the server around an
offline client therefore pays for no attested source machinery.

### Functional Options Pattern

Used throughout for configuration:

```go
// Creating with options
store, err := storage.NewFilesystem("./state/catalog")
if err != nil {
    return err
}
sm, err := starmap.NewContext(ctx,
    starmap.WithCatalogStore(store),
    starmap.WithCatalogPath("./catalog"),
)

syncer, err := acquisition.New(sm)
if err != nil {
    return err
}

// Provider/source synchronization is an explicit opt-in composition.
result, err := syncer.Sync(ctx,
    sync.WithProvider("openai"),
    sync.WithDryRun(true),
    sync.WithTimeout(5 * time.Minute),
)
```

### Catalog Query Adapters

Location: `internal/catalog/query/`

CLI commands and HTTP handlers share catalog list behavior through `internal/catalog/query`. That package owns reusable filtering, stable ID sorting, limiting, and pagination for models, providers, and authors. Command and server packages still own input parsing, authentication, cache keys, transport responses, table formatting, and JSON/YAML output.

The HTTP model query contract validates every declared sort, order, range,
modality, feature, date, and pagination value before execution. Supported model
sorts are `id`, `name`, `release_date`, `context_window`, `created_at`, and
`updated_at`. Missing date/numeric values sort last in either direction and ID
is the deterministic tie-breaker. Unsupported or malformed values return a
typed client error rather than silently changing semantics.

Each catalog publication also advances a monotonic process-local sequence tied
to the durable `generation_id`. Request handlers atomically read the immutable
catalog, generation ID, and sequence together, set `X-Starmap-Generation-ID`,
and use that pair as the cache namespace. Advancing a sequence flushes the old
namespace. An in-flight request from an older sequence cannot reactivate or
populate that namespace.

Only a successful durable commit changes atomic generation state.
A changed payload swaps the catalog and emits the asynchronous
`catalog.published` event with the same generation, sync-run, and sequence
identities. A digest-equal new identity advances the identity and sequence
without replacing the catalog or emitting a change event. Failed commits change
neither state nor events, and an identical remote-generation retry is not
republished.

This keeps adapters thin without rebuilding a lossy cross-provider model map:

```go
definitions := cat.Definitions()
offerings, err := cat.ProviderOfferings(providerID)
if err != nil {
    return err
}

page := query.Paginate(offerings, limit, offset)
```

## Data Sources

### Source Hierarchy and Authority

Data flows from multiple sources into the reconciliation engine, with each source having specific authority for different types of data:

```mermaid
graph TD
    LOCAL["Local Catalog<br/><b>Priority: 100</b> (API Config)<br/>• API keys & endpoints<br/>• Provider configurations<br/>• User overrides"]
    API["Provider APIs<br/><b>Priority: 110</b> (Valid Offering Price)<br/><b>Priority: 95</b> (Model Existence)<br/>• Real-time availability<br/>• Offering-specific pricing<br/>• Concurrent fetching"]
    MD["models.dev<br/><b>Priority: 100</b> (Price Fallback / Metadata)<br/>• Community pricing fallback<br/>• Provider logos (SVG)<br/>• HTTP default; Git verification"]
    EMB["Embedded Catalog<br/><b>Priority: 80</b> (Baseline)<br/>• Ships with binary (go:embed)<br/>• Fallback data<br/>• Manual corrections"]

    REC{Reconciliation<br/>Engine<br/>Authority-Based}
    CAT["Unified Catalog<br/>✓ Complete<br/>✓ Accurate<br/>✓ Provenance Tracked"]

    LOCAL --> REC
    API --> REC
    MD --> REC
    EMB --> REC
    REC --> CAT

    style LOCAL fill:#fff3e0
    style API fill:#e8f5e9
    style MD fill:#e3f2fd
    style EMB fill:#f3e5f5
    style REC fill:#fff9c4
    style CAT fill:#c8e6c9
```

**Authority Resolution:**
- **Pricing**: A semantically valid, currently effective provider observation
  wins for that provider offering. Models.dev and local data are fallbacks
- **Limits**: provider observations lead. Models.dev and local evidence fill
  dimensions the provider omits
- **Model Existence**: Provider APIs determine what models actually exist
- **API Configuration**: Local catalog takes precedence (user's environment)
- **Baseline Data**: Embedded catalog provides lowest-authority defaults when other sources are unavailable

**Provider Fetching Boundary:**
The public `pkg/sources.ProviderFetcher` owns provider API acquisition. It owns
context timeouts, credential preflight, client construction, and `ListModels`
execution. Model and raw fetches share the same credential preflight. They also
share the same process-owned resolver.

`internal/sources/providers` composes that concrete fetcher. It adds bounded
provider concurrency. It translates typed fetch errors into observation
issues. It also associates models with provider catalog entries. It does not
own a second credential, client, or fetch policy.

Provider clients receive resolved material for one invocation. They do not
cache credential values. Public and internal conformance tests cover missing
credentials, source precedence, rotation, cancellation, concurrent refresh,
configuration errors, fetch failures, and adapter call suppression.

The provider configuration is data-driven inside compiled typed primitives.
Provider YAML selects the endpoint, credential metadata, field mappings,
author mappings, capability mappings, exact offering IDs, and explicit model
links. A provider needs no Go change when an existing transport and
authentication primitive can represent these facts. A new transport,
authentication primitive, or unsupported wire field requires Go.

Each transport owns its typed wire schema, supported mapping sources,
canonical target writers, and validation. OpenAI-compatible field mappings use
the first present source for each destination in YAML order. Provider-specific
extension meanings do not run as unconditional transport defaults.

Capability mappings accept only typed provider predicates and documented
semantic entailment. They preserve true, false, and unknown states. Explicit
combination rules resolve multiple predicates without map-order behavior.
Model IDs, author names, family names, and free text never create capability
facts.

The provider source retains a valid unknown offering with no canonical model
link. Reconciliation excludes it from the catalog and emits a durable review
candidate with the exact provider model ID and observation evidence. It never
infers authorship from the provider or model name. A known offering publishes
only through an explicit `model: author/slug` link to an authored model.

Provider configuration and provider evidence are deliberately separated. The
configuration catalog may contain embedded or last-known-good models needed by
the baseline source, but `internal/sources/providers` removes those models from
its copied configuration before fetching. Its observation therefore contains
only models returned by that invocation. Missing credentials yield a
provider-scoped partial/degraded observation with zero live models, while a
successful fetch replaces bootstrap models instead of blending them into
current evidence. Reconciliation may still use the separately identified local
baseline observation according to authority policy.

Source and provider libraries never write directly to process stdout/stderr.
They emit context-bound zerolog events through `pkg/logging`. The pipeline adds
one `run_id` before source work, every source adds its stable `source`, and
provider-scoped work adds `provider_id`. Direct library callers can supply the
same correlation with `logging.WithRunID`. The operation `run_id` correlates
pre-publication logs and is intentionally distinct from the durable
`sync_run_id` assigned to a committed generation. AST and captured-output tests
prevent regressions to `fmt.Print*`, standard-log printing, or direct
`os.Stdout`/`os.Stderr` access in source/provider packages.

### Source Completeness Policy

Starmap treats source fields as an explicit contract. Every attribute from models.dev, provider APIs, local catalogs, and embedded catalogs must have one of three outcomes:

- mapped into canonical catalog schema when the field is broadly meaningful.
- preserved in a controlled `extensions` bucket when the field is source-specific but still useful.
- ignored with a stated reason and regression test when it has no catalog
  meaning or contains operational noise.

Canonical fields cover lifecycle status, lineage, context/input/output limits, generation controls, reasoning controls, tiered pricing, mode-specific pricing/request overrides, and provider/model metadata. Controlled extensions preserve source-specific details without letting them participate in field-authority decisions. Reconciliation merges extension buckets additively by source while the field-rule catalog continues to own canonical precedence.

Source-shape tests in `internal/sources/modelsdev` and the compiled provider
transport packages classify representative response paths so upstream schema
drift fails deterministically. Exploratory live captures are opt-in and must
write raw payloads outside the repository, print only normalized path
summaries, and never persist secrets. A separate reviewed workflow can refresh
governed replay fixtures when a full response proves a current transport or
mapping contract.

The OpenAI-compatible transport owns provider captures under
`internal/providers/openai/testdata/providers/{provider}`. One contract test
discovers and loads each provider's embedded YAML record. It verifies endpoint,
credential metadata, field mappings, author mapping, and opaque model IDs. No
provider-specific Go test package repeats those facts.

Each checked-in provider response fixture has an adjacent versioned metadata
record. It contains provider identity, capture time, source revision, payload
path and SHA-256, and a reviewed maximum age.
`internal/test/providerfixture` rejects missing, future, stale,
provider-mismatched, or checksum-mismatched metadata. The opt-in refresh helper
selects one discovered provider, fetches through the catalog-driven acquisition
composition, and writes payload and metadata together. It propagates fetch
failures, rejects no-op refreshes, and does not change sibling fixtures.

### Concurrent Fetching

A bounded worker gate fetches provider APIs concurrently:

```go
// internal/sources/providers/providers.go
resultChan := make(chan providerModels, len(providerConfigs))
semaphore := make(chan struct{}, s.effectiveMaxConcurrency(len(providerConfigs)))

for _, provider := range providerConfigs {
    wg.Add(1)
    go func(p *catalogs.Provider) {
        defer wg.Done()
        semaphore <- struct{}{}
        defer func() { <-semaphore }()

        client, err := s.clientFactory(p)
        // Fetch, classify errors, and send provider result...
    }(provider)
}
```

## Sync Pipeline

Location: `acquisition/` and `internal/catalog/pipeline/`

The source pipeline is a deep internal module behind the opt-in
`acquisition.Syncer.Sync` method. The acquisition layer prepares a candidate.
It delegates durable compare-and-swap to the root client. That client publishes atomically.
`internal/catalog/pipeline` owns execution
ordering, source construction, dependency filtering, observation/cleanup
fan-out, reconciliation, dry-run behavior, no-change behavior, and forced-save
policy.

The pipeline executes 13 stages with defined error handling and decision points:

### Pipeline Flowchart

```mermaid
flowchart TD
    Start([Sync Called]) --> S1{Context<br/>nil?}
    S1 -->|Yes| S1B[Set Background Context]
    S1 -->|No| S2
    S1B --> S2[Parse Options<br/>with Defaults]

    S2 --> S3{Timeout<br/>configured?}
    S3 -->|Yes| S3B[Setup WithTimeout]
    S3 -->|No| S4
    S3B --> S4[Load Local<br/>Catalog]

    S4 --> S5[Validate<br/>Options]
    S5 --> E1{Valid?}
    E1 -->|No| Error1[❌ Return Error]
    E1 -->|Yes| S6[Filter Sources<br/>by Options]

    S6 --> S7[Resolve Dependencies<br/>Check & Install]
    S7 --> S8[Setup Cleanup<br/>defer]
    S8 --> S9[Observe Sources<br/>⚡ Concurrent]

    S9 --> E2{Observation<br/>Success?}
    E2 -->|No| Error2[❌ Return Error]
    E2 -->|Yes| S10[Get Existing<br/>Catalog Baseline]

    S10 --> S11[Reconcile<br/>All Sources]
    S11 --> S12[Log Change<br/>Summary]

    S12 --> D1{Has<br/>Changes?}
    D1 -->|No| D1B{Force<br/>Save?}
    D1B -->|No| End1[✓ Return Result<br/>No Changes]
    D1B -->|Yes| D2
    D1 -->|Yes| D2{Dry<br/>Run?}
    D2 -->|Yes| End2[✓ Return Result<br/>Preview Only]
    D2 -->|No| S13[Persist, Publish &<br/>Trigger Hooks]

    S13 --> End3([✅ Return Result<br/>Changes Applied])

    style Start fill:#e3f2fd
    style Error1 fill:#ffcdd2
    style Error2 fill:#ffcdd2
    style S9 fill:#fff9c4
    style S11 fill:#e1bee7
    style End1 fill:#c8e6c9
    style End2 fill:#c8e6c9
    style End3 fill:#c8e6c9
```

**Stage Groups:**
- **Stages 1-5** (Setup): Context, options, validation
- **Stages 6-9** (Preparation): Source filtering, dependency resolution, cleanup, concurrent observation
- **Stages 10-11** (Processing): Baseline comparison, reconciliation
- **Stages 12-13** (Finalization): Change detection, persistence, hooks

### Stage-by-Stage Code

```go
syncer, err := acquisition.New(client)
if err != nil {
    return err
}
result, err := syncer.Sync(ctx,
    sync.WithProvider("openai"),
    sync.WithDryRun(true),
)
if err != nil {
    return err
}
```

### Key Pipeline Features

- **Deep module boundary**: `internal/catalog/pipeline.Pipeline` owns
  orchestration behind the explicit public `acquisition.Syncer`
- **Staged execution**: Each stage has clear purpose
- **Error handling**: Fail fast with context
- **Concurrent observation**: Reentrant sources return immutable observations in parallel
- **Change detection**: Diff against baseline
- **Dry-run support**: Preview without applying
- **Force-save support**: CLI `--force` selects a fresh baseline and
  `--reformat` can project even when there are no detected fact changes
- **Safe publication**: A validated generation commits through `CatalogStore`
  before publication. The immutable catalog, generation ID, and monotonic
  sequence then become visible as one atomic state. Failed commits emit no callback
- **Restart recovery**: `New` reads, validates, decodes, and publishes the exact
  durable current generation before consulting the human YAML workspace. An
  empty store alone falls back to the verified bootstrap/local baseline, while
  corrupt or unavailable store state fails initialization
- **Ordered isolated hooks**: Post-commit generations start callback delivery
  in sequence order. Observers for one generation run independently. One slow
  callback cannot block another observer. The next generation waits for the
  complete callback boundary
- **Bounded hook overload**: The dispatcher retains the running generation and
  newest pending generation. Sequence gaps and `Client.HookStats().Coalesced`
  expose overload. Hook failures cannot delay the durable commit path

The tested publication order is generation-store CAS, atomic in-memory
catalog/generation/sequence activation, ordered callback dispatch, server cache
activation, then publication-event enqueue. The store, catalog state, cache
namespace, and event identity therefore agree for every delivered generation.
The dispatcher may coalesce intermediate callback delivery. A later generation
cannot overtake the generation under delivery.

The HTTP logging middleware preserves `http.Flusher`, error-returning flushes,
`http.Pusher`, and `http.ResponseController` unwrapping from the underlying
response writer. Flushed, write-deadline-aware SSE needs these interfaces.
Middleware must not turn a supported stream into an HTTP 500.

## Reconciliation System

The [Catalog Identity Contract](CATALOG_IDENTITY.md) defines model, offering,
alias, and Starport routing identities. Offering identity is the `(provider ID,
provider model ID)` tuple. Route aliases are policy-layer objects. They are not
source ingestion aliases.

`catalogs.ProviderOffering` is the provider-specific read schema. Its comparable
key is `(ProviderID, ProviderModelID)`. It owns pricing, limits, availability,
regions, endpoint behavior, lifecycle, modes, and typed request overrides.

`catalogs.ModelDefinition` is the complementary provider-independent record.
Reflection and round-trip tests keep its authorship, lineage, weights, and
capabilities surface disjoint from every offering-owned field.

Authored model YAML owns canonical `author/slug` identity and intrinsic model
facts. Provider model YAML owns provider-serving facts and an explicit link to
the authored model. Provider identity is never used as authorship evidence.
Published catalogs validate every link and lifecycle value. They then precompute
definition, offering, membership, alias, and offering indexes.

Provider-independent conflicts use the reconciliation authority table. They
also use value-matched provenance.
Indistinguishable conflicting facts remain unknown instead of using map
iteration or alphabetical order. The required definition name falls back to
its stable definition ID. Only the authored record retains multi-author
declarations. Starmap never infers them from serving providers.

Canonical reads
use `Definition`, `Offering`, `ProviderOfferings`, `DefinitionOfferings`,
`AuthorModel`, and `AuthorModels`. They return deep copies of nested mutable
values.

Callers supply route aliases as policy identities. The `MaterializeRouteAlias`
method resolves exact offering keys against a retained
catalog generation and reports ineligible targets without storing routing
weights or fallback policy in ingestion.

Canonical `Catalog.FindModel` returns `ModelDefinition`. Provider facts come
from `Offering` or `DefinitionOfferings`. The method accepts canonical
`author/slug` identities. It also accepts unambiguous bare slugs and provider
ID aliases. Ambiguity returns a typed conflict.

Schema version 3 replaced provider-only schema version 2. Schema version 4
added provider credential profiles and plane references. Schema version 5
removes provider feature rules. Acquisition adapters use only direct response
fields and catalog-declared author mappings. Starmap has no compatibility
reader for an earlier schema because it has not launched.

### Authority-Based Strategy

The default reconciliation strategy uses field-level authorities:

**How it works:**
1. Iterate the immutable authority policies for each resource type
2. Select or compose the field according to its source order and merge policy
3. Track provenance using the policy's stable evidence path and the exact
   provider/model identity
4. Generate changeset by comparing with baseline

Model provenance is provider-scoped durably. Consumers use
`Catalog.Provenance().FindModel(providerID, modelID)`. This prevents two
providers that expose the same opaque model ID from combining price, limit, or
lifecycle evidence.

When Starmap reads a projected YAML workspace as a local observation,
reconciliation compares each parsed value with its projected evidence.
Unchanged generated values retain their original source and immutable
observation evidence. A changed value becomes a local claim.

A
current observation from the original source replaces its unchanged projected
copy at the original authority position. Formatting and comments never create
local evidence. Removing a YAML key withdraws its claim. Writing `false`, `0`,
`""`, or `null` is a distinct semantic edit.

**Example:**

```
Model "gpt-4o" exists in 3 sources:
  - Provider API: { Name: "GPT-4o", Features: {...}, Pricing: {...} }
  - models.dev:   { Pricing: {fallback...}, Limits: {...} }
  - Local:        { Description: "Custom description" }

Reconciled result:
  - Name:        "GPT-4o"         (Provider API)
  - Features:    {...}             (Provider API)
  - Pricing:     {...}             (Provider API, validated and atomic)
  - Limits:      {...}             (Provider API, models.dev fills gaps)
  - Description: "Upstream desc"   (models.dev, local fills absence)
```

### Reconciliation Flow Visualization

```mermaid
sequenceDiagram
    participant Sync as Sync Pipeline
    participant Rec as Reconciler
    participant Auth as Authority System
    participant P as Provider API
    participant M as models.dev
    participant L as Local

    Sync->>Rec: Reconcile(sources)

    par Concurrent observation from selected sources
        Rec->>P: Fetch()
        P-->>Rec: {Name, Features, Pricing}
        Rec->>M: Fetch()
        M-->>Rec: {Pricing fallback, Limits}
        Rec->>L: Fetch()
        L-->>Rec: {Description}
    end

    Note over Rec: Process the executable field policies

    Rec->>Auth: ResolveConflict("Name", values)
    Auth-->>Rec: Provider API

    Rec->>Auth: ResolveConflict("Features", values)
    Auth-->>Rec: Provider API

    Rec->>Auth: SelectValidOfferingPricing(values, effectiveAt)
    Auth-->>Rec: Provider API, or next valid fallback

    Rec->>Auth: ResolveConflict("Limits", values)
    Auth-->>Rec: Provider API, models.dev fills gaps

    Rec->>Auth: ResolveConflict("Description", values)
    Auth-->>Rec: models.dev, local fallback

    Note over Rec: Merge all reconciled fields

    Rec-->>Sync: Result with changeset<br/>& provenance tracking
```

**Reconciliation Steps:**
1. **Concurrent Fetch**: All sources fetched in parallel
2. **Field-Level Resolution**: Authority system determines winner for each field
3. **Provenance Tracking**: Record which source provided each value
4. **Changeset Generation**: Compare with baseline to detect changes

### Changeset Generation

The reconciler generates a changeset for each catalog difference:

```go
type Changeset struct {
    Models struct {
        Added   []Model
        Updated []ModelUpdate
        Removed []Model
    }
    Summary struct {
        TotalChanges int
        AddedCount   int
        UpdatedCount int
        RemovedCount int
    }
}
```

**Change Detection:**
- Compare reconciled catalog with baseline
- Track field-level changes
- Preserve attribution for each field
- Generate human-readable diffs

## Real-Time Event Delivery

The server exposes one post-commit catalog publication event through
Server-Sent Events. SSE is the sole reactive transport because publication is
server-to-client. The project deleted the unused WebSocket and generic
event-broker paths.

`internal/server/sse.Broadcaster` owns connection registration, SSE framing,
delivery counters, and backpressure policy. Each request handler is the only
writer for its connection, serializing publication events and heartbeat
comments without an extra per-connection goroutine. Construction starts no
background loop.

The only named event is `catalog.published`, containing a committed generation
ID and monotonic sequence. It contains no model diff or mutable catalog
payload. The server flushes comment-line heartbeats every 20 seconds by default.
heartbeats carry no event ID and do not advance publication sequence.

Each connection has one pending publication slot. The server terminates a
connection that cannot accept the next publication. It also terminates when it
cannot write and flush a frame within ten seconds. The remote subscriber
then fetches the current manifest. This prevents silent loss while a
stream continues to look healthy. Delivery counters expose publications,
successful sends, heartbeats, disconnects, backpressure terminations, and write
failures.

## Thread Safety

Starmap's catalog system supports thread-safe concurrent access. This section
collects its thread-safety patterns and rules.

### Design Philosophy

**Immutable Product, Caller-Owned Values**

The catalog system uses value semantics to prevent race conditions:

```go
// The retained pointer refers to an immutable catalog generation.
catalog := client.Catalog()

// Materialized definitions and offerings are caller-owned values.
definitions := catalog.Definitions()
offerings, err := catalog.ProviderOfferings("openai")
```

**Immutable Generation Publication**

Builders are deep-copied once when published. Readers atomically load the same
sealed immutable generation. Collection methods return caller-owned copies:

```go
func (c *Client) Catalog() *catalogs.Catalog {
    c.mu.RLock()
    catalog := c.catalog
    c.mu.RUnlock()
    return catalog
}
```

### Core Patterns

#### 1. Double-Checked Locking (Singleton Pattern)

Used in `App.Starmap()` for optimal performance:

```go
func (a *App) Starmap(opts ...starmap.Option) (*starmap.Client, error) {
    // Fast path: read lock check (common case)
    a.mu.RLock()
    if a.starmap != nil && len(opts) == 0 {
        sm := a.starmap
        a.mu.RUnlock()
        return sm, nil  // No allocation
    }
    a.mu.RUnlock()

    // Slow path: write lock initialization (rare)
    a.mu.Lock()
    defer a.mu.Unlock()

    // Double-check after acquiring write lock
    if a.starmap != nil && len(opts) == 0 {
        return a.starmap, nil
    }

    // Initialize exactly once
    sm, err := starmap.New(buildOptions()...)
    if err != nil {
        return nil, err
    }

    a.starmap = sm  // Cache for future calls
    return sm, nil
}
```

**Why double-checked locking?**
- First check (read lock): Fast path for initialized case
- Second check (write lock): Prevent a race after release of the read lock
- Initialization happens exactly once
- Subsequent calls are fast (read lock only)

#### 2. Value Semantics in Collections

Collections return slices of values, not pointers:

```go
// Safe: returns caller-owned copies from the immutable catalog.
definitions := catalog.Definitions() // []ModelDefinition

// Each definition is independent of catalog state.
for _, definition := range definitions {
    definition.Name = "Modified" // Only affects the local copy.
}
```

#### 3. Deep Copy Boundary

Construction records with nested mutable state use centralized deep-copy
helpers. `Builder.Build` validates and seals an independent immutable product.
ordinary consumers do not copy the complete catalog:

```go
builder, err := catalogs.NewBuilderFrom(current)
// mutate builder only
next, err := builder.Build()
```

### Catalog Ownership Contract

Catalog collection boundaries are copy-on-read and copy-on-write:

- Builder `Providers`, `Authors`, and `Endpoints` store caller input as owned copies.
- Provider models remain nested under their provider in the one construction
  representation. The immutable catalog derives definitions, offerings, and
  author membership at publication.
- `Get`, `Resolve`, `List`, `Map`, and catalog convenience methods return caller-owned values or pointers to copies.
- Batch writes (`AddBatch`, `SetBatch`) copy accepted values before storing them.
- `ForEach` callbacks receive copies. Callback mutation must not affect catalog internals.
- `Provenance` copies maps and slices on `Set`, `Map`, `FindByField`, and `FindByResource`. Provenance `Value` and `PreviousValue` are `any`, so callers should treat complex values placed there as immutable.
- `Builder.Build()` is the deep-copy publication boundary. `starmap.Client`
  stores only a concrete immutable `*catalogs.Catalog`. After persistence, it
  swaps the catalog under one lock. Reads return it without a complete copy.
- Catalog publication precomputes definition, offering, and author-membership
  indexes. Provider-specific queries use `Offering` or `ProviderOfferings`.
  The immutable catalog exposes no flattened model view where equal model IDs
  from different providers would be lossy.

### Safe Usage Patterns

#### ✅ Safe Concurrent Reads

```go
// Multiple goroutines can safely read
go func() {
    definitions := catalog.Definitions()
    // Process provider-independent definitions...
}()

go func() {
    offerings, err := catalog.ProviderOfferings("openai")
    // Process exact provider offerings...
    _ = offerings
    _ = err
}()
```

#### ✅ Safe Concurrent Updates

```go
// Construct and validate a complete candidate off to the side.
builder := catalogs.NewEmpty()
_ = builder.SetProvider(provider)
next, err := builder.Build()
if err != nil {
    return err
}

// Publication swaps the complete immutable catalog atomically. Existing
// readers retain the prior complete catalog; new readers receive next.
publish(next)
```

#### ✅ Retaining Caller-Owned Values

```go
// No defensive full-catalog copy is needed before sharing.
definitions := catalog.Definitions()
go func() {
    fmt.Println(definitions[0].Name)
}()

// This is fine because definitions are caller-owned values.
definitions[0].Name = "Modified" // Only affects the local copy.
```

### Visual Comparison: Safe vs Unsafe Patterns

```mermaid
graph LR
    subgraph "❌ UNSAFE: Shared Mutable State"
        direction TB
        G1A[Goroutine 1<br/>Read] -->|direct access| SHARED1[(Shared<br/>Data)]
        G2A[Goroutine 2<br/>Write] -->|direct access| SHARED1
        SHARED1 -.->|Race Condition| CRASH[💥 Data Race<br/>Undefined Behavior]
        style SHARED1 fill:#ffcdd2
        style CRASH fill:#f44336,color:#fff
    end

    subgraph "✅ SAFE: Immutable Generation + Owned Values"
        direction TB
        G1B[Goroutine 1] -->|O(1) catalog read| SHARED2[(Immutable<br/>Generation)]
        SHARED2 -->|materialize values| COPY1[Owned<br/>Values 1]
        G2B[Goroutine 2] -->|O(1) catalog read| SHARED2
        SHARED2 -->|materialize values| COPY2[Owned<br/>Values 2]
        COPY1 & COPY2 -.->|No Sharing| SAFE[✅ Thread Safe<br/>No Data Races]
        style SHARED2 fill:#c8e6c9
        style COPY1 fill:#e8f5e9
        style COPY2 fill:#e8f5e9
        style SAFE fill:#4caf50,color:#fff
    end
```

**Key Differences:**
- **Unsafe**: Direct access to shared mutable state causes race conditions
- **Safe**: readers retain one sealed generation and receive owned materialized
  values from its collections
- **Trade-off**: collection materialization allocates, while the full-catalog
  accessor remains allocation-free
- **Starmap choice**: deep-copy once at the mutable-builder boundary, then share
  the immutable product

### Mutable Builder Collections

Builder collections own copies of caller input and return copies to callers.
Their locks protect only advanced construction. Ordinary reads use the sealed
`Catalog`:

```go
builder := catalogs.NewEmpty()
_ = builder.SetProvider(provider) // stores an owned copy
provider, found := builder.Providers().Get(providerID) // returns a copy
catalog, err := builder.Build() // seals a separate immutable generation
```

### Performance Characteristics

**Budget scope:** `BenchmarkClientCatalog` measures only loading the current
embedded immutable catalog through `Client.Catalog`. It does not include
materializing provider/model lists, filtering, serialization, or network I/O.

The executable fast-path budget permits zero allocations. Each call has a
ten-microsecond ceiling. That ceiling provides CI headroom but still
rejects the former millisecond-scale complete catalog copy.
`scripts/verify-catalog-performance.sh` enforces both limits across three runs.
Race tests remain a separate gate because race instrumentation distorts
allocation measurements.

On 2026-07-29, `darwin/arm64` on an Apple M2 Max with Go 1.26.5 measured:

```
BenchmarkClientCatalog-12    8.711-9.608 ns/op    0 B/op    0 allocs/op
```

Complete local publication and verified remote activation are separately
measured off-request-path boundaries. The
[P10 Production Budgets](reviews/P10_PRODUCTION_BUDGETS_2026-07-29.md) records
their latency and allocation budgets and reproduction commands.
Reproduce the accessor with:

```bash
go test . -run '^$' -bench BenchmarkClientCatalog -benchmem -count=3
```

### Testing for Thread Safety

**Race Detector:**

```bash
# Run all tests with race detector
go test -race ./...

# Run specific package
go test -race ./pkg/catalogs -v

# Benchmark with race detection
go test -race -bench=. ./pkg/catalogs
```

**Concurrent Test Pattern:**

```go
func TestConcurrentCatalogAccess(t *testing.T) {
    builder := catalogs.NewEmpty()
    catalog, err := builder.Build()
    if err != nil {
        t.Fatal(err)
    }

    var wg sync.WaitGroup
    for i := 0; i < 100; i++ {
        wg.Add(1)
        go func() {
            defer wg.Done()
            definitions := catalog.Definitions()
            // Use definitions...
            _ = definitions
        }()
    }

    wg.Wait()
}
```

### Current Ownership Invariants

- `Client.Catalog` returns the concrete immutable `*catalogs.Catalog`.
- `catalogs.Builder` owns mutable work.
- `Builder.Build` validates and isolates the published generation.
- Catalog generation reads do not copy the complete catalog.
- Tests guard the accessor fast path at zero allocations and ten microseconds.
  Collection materialization is outside that budget.

#### 4. Serialized Streaming Writers

Every SSE connection has exactly one writer: its request handler. Publication
callbacks only offer immutable generation identities to a bounded queue. They
never write to the response directly. The same handler writes both publication
frames and heartbeat comments, applies a fresh per-frame deadline, and flushes
before recording success.

The queue is deliberately one element. A full queue terminates the connection
instead of dropping a publication while leaving the stream healthy. Correctness
comes from reconnect catch-up, not from an unbounded queue or an exactly-once
stream.

### Thread Safety Checklist

When adding new code, verify these properties:

- [ ] Copy mutable input before it enters builder or store ownership
- [ ] Public mutable-state methods synchronize access
- [ ] Immutable catalog methods return immutable values or caller-owned copies
- [ ] Tests include `-race` detector runs
- [ ] Publication commits before the catalog pointer and event sequence advance
- [ ] Bound event queues and expose overload
- [ ] Every owned goroutine has explicit start, cancellation, and join behavior

## Package Organization

```
starmap/
├── cmd/
│   └── starmap/              # CLI binary
│       ├── main.go           # Entry point
│       ├── app/              # App implementation
│       │   ├── app.go        # App struct and methods
│       │   ├── config.go     # Configuration loading
│       │   ├── logger.go     # Logger setup
│       │   ├── context.go    # Signal handling
│       │   └── execute.go    # Command registration
│       └── cmd/              # Command implementations
│           ├── list/         # List command
│           ├── update/       # Update command
│           ├── serve/        # API server command
│           └── ...           # Other commands
│
├── pkg/                      # Public packages
│   ├── catalogs/             # Catalog domain, builder, and immutable reads
│   │   ├── evidence/         # Source observation and review contracts
│   │   ├── projection/       # Post-commit workspace projection results
│   │   ├── storage/          # Generation commit/read/CAS adapters
│   │   │   └── s3/           # Optional caller-owned S3 client adapter
│   │   ├── artifact/         # Deterministic portable generation format
│   │   └── remote/           # Versioned manifest/payload/SSE wire client
│   ├── sources/              # Source interfaces
│   ├── sync/                 # Acquisition options and results
│   ├── provenance/           # Durable field evidence
│   ├── differ/               # Catalog changesets
│   ├── errors/               # Typed errors
│   └── logging/              # Caller-owned logging boundary
│
├── internal/                 # Internal packages
│   ├── bootstrap/            # Embedded catalog startup and release checks
│   │   ├── manifest/         # Canonical embedded generation identity
│   │   └── budget/           # Embedded catalog release budgets
│   ├── cli/                  # CLI support helpers
│   │   ├── app/              # Concrete CLI composition
│   │   ├── commands/         # Command-local capability interfaces
│   │   ├── format/           # Output formatting
│   │   ├── table/            # Table rendering
│   │   └── ...               # Command support packages
│   ├── catalog/
│   │   ├── authority/        # One executable field-authority table
│   │   ├── pipeline/         # Prepare-only source orchestration
│   │   ├── query/            # Shared CLI/HTTP catalog queries
│   │   ├── reconciler/       # Multi-source reconciliation
│   │   └── workspace/        # Atomic human-YAML projection
│   ├── providers/            # Provider acquisition transports and registry
│   │   ├── clients/          # Provider client registry and raw fetch
│   │   ├── openai/           # OpenAI-compatible client and provider fixtures
│   │   ├── anthropic/        # Anthropic client
│   │   ├── google/           # Google AI Studio and Vertex client
│   ├── embedded/             # Embedded catalog data
│   │   ├── catalog/          # Embedded YAML files
│   │   └── openapi/          # OpenAPI 3.1 specs (JSON/YAML)
│   ├── server/               # HTTP server implementation
│   │   ├── server.go         # Server struct & lifecycle
│   │   ├── config.go         # Configuration management
│   │   ├── router.go         # Route registration & middleware
│   │   ├── sse/              # Serialized publication stream
│   │   └── handlers/         # HTTP request handlers
│   │       ├── models.go     # Model endpoints
│   │       ├── providers.go  # Provider endpoints
│   │       ├── admin.go      # Admin operations
│   │       ├── health.go     # Health checks
│   │       ├── realtime.go   # SSE publications
│   │       └── openapi.go    # OpenAPI spec endpoints
│   ├── sources/              # Source implementations
│   │   ├── providers/        # Provider-backed catalog source
│   │   ├── modelsdev/        # models.dev integration
│   │   ├── local/            # Local file source
│   │   └── payload/          # Bounded source-payload decoding
│   ├── test/                 # Shared internal test support
│   │   ├── catalog/          # Canonical catalog fixtures
│   │   ├── logging/          # Structured logging fixtures
│   │   └── providerfixture/  # Provider response fixture lifecycle
│   └── transport/            # HTTP client utilities
│
├── acquisition/              # Opt-in provider/source synchronization
├── server/                   # Public embeddable HTTP server
├── remote/                   # Public reactive remote subscriber
├── client.go                 # Immutable client reads and initialization
├── update.go                 # Explicit candidate publication
├── generation.go             # Retained generation access/commit
├── hooks.go                  # Event hooks
├── options.go                # Functional options
└── persistence.go            # Explicit YAML projection
```

### Import Cycle Prevention

**Dependency Flow (Unidirectional):**

```mermaid
graph BT
    subgraph "Layer 6: Implementations"
        INT[internal/*<br/>Embedded, Providers, models.dev]
    end

    subgraph "Layer 5: Core Packages"
        PKG[pkg/*<br/>catalogs, storage, artifacts, wire, sources]
    end

    subgraph "Layer 4: Root Package"
        ROOT[starmap<br/>Concrete Client API]
    end

    subgraph "Layer 3: App Implementation"
        APPIMPL[internal/cli/app/<br/>Concrete App]
    end

    subgraph "Layer 2: Commands"
        CMDS[internal/cli/commands/*<br/>list, update, serve commands]
    end

    subgraph "Layer 1: Consumer Roles"
        APPIF[cmd/* + internal/server<br/>Use-site interfaces]
    end

    INT --> PKG
    PKG --> ROOT
    ROOT --> APPIMPL
    APPIMPL -.structurally satisfies.-> APPIF
    CMDS --> APPIF

    style APPIF fill:#e3f2fd
    style CMDS fill:#fff3e0
    style APPIMPL fill:#f3e5f5
    style ROOT fill:#e8f5e9
    style PKG fill:#fff9c4
    style INT fill:#fce4ec
```

**Architecture Benefits:**
- **Clean Separation**: Each layer has clear responsibilities
- **Testability**: Commands depend on interfaces, easily mocked
- **Flexibility**: Implementation can change without affecting commands
- **No Cycles**: Go enforces unidirectional dependencies

**Rules:**
- Never import from higher layers
- Commands declare local interfaces and do not import `internal/cli/app/`
- Root package imports pkg packages
- Internal packages can import public domain packages
- Public packages remain acyclic and keep optional acquisition/server/remote/S3
  compositions out of the root read-only closure

## Testing Strategy

[TESTING.md](TESTING.md) defines fixture ownership, local commands, fresh CI
suites, cache use, package groups, coverage thresholds, and native qualification.

Use the smallest fixture that proves a package contract. Domain tests own policy
cases. Composition tests prove that callers connect those policies correctly.
Full embedded-catalog tests own bootstrap integrity and capacity evidence.

```bash
make test TEST_PACKAGES=./internal/catalog/reconciler
make test-race TEST_PACKAGES=./pkg/catalogs
make verify
```

`make verify` checks generated output and structure before fresh race and capacity
execution. Hosted CI also qualifies the minimum Go toolchain, native platforms,
and real storage services. Allocation benchmarks run without race instrumentation.

### Provider Fixture Management

The OpenAI-compatible transport replays governed provider captures in ordinary
tests. Refresh them only through the catalog-driven opt-in command:

```bash
# Refresh all governed OpenAI-compatible fixtures
make testdata

# Refresh one provider fixture
make testdata PROVIDER=openai
```

The command discovers only existing governed fixtures. It loads provider and
credential facts from embedded YAML. It refreshes payload and metadata together
and fails on a fetch error or no-op update. Store exploratory captures under
`/tmp`. Do not add them to the governed fixture set before field review.

## References

### Key Files

| File | Purpose |
|------|---------|
| `client.go` | Concrete public Client API and immutable catalog access |
| `acquisition/syncer.go` | Explicit provider/source acquisition adapter |
| `update.go` | Serialized durable publication and activation |
| `generation.go` | Generation encoding, CAS, retention, and activation |
| `internal/catalog/pipeline/pipeline.go` | Source-acquisition orchestration |
| `internal/cli/commands/*/application.go` | Consumer-local command roles |
| `internal/server/application.go` | HTTP server application role |
| `internal/catalog/reconciler/reconciler.go` | Reconciliation engine |
| `pkg/catalogs/authority/authority.go` | Field-level authority table |

### Package Documentation

- [pkg/catalogs/README.md](../pkg/catalogs/README.md) - Catalog construction and immutable reads
- [CATALOG_STORE_CONTRACT.md](CATALOG_STORE_CONTRACT.md) - Generation-store contract
- [pkg/sources/README.md](../pkg/sources/README.md) - Data source abstractions
- [pkg/catalogs/authority/](../pkg/catalogs/authority/) - Shared field-level authority policy
- [pkg/sources/payload/](../pkg/sources/payload/) - Bounded source payload contracts
- [pkg/errors/README.md](../pkg/errors/README.md) - Error types
- [pkg/logging/README.md](../pkg/logging/README.md) - Logging utilities

Internal implementation documentation:

- [internal/catalog/reconciler/README.md](../internal/catalog/reconciler/README.md) - Multi-source reconciliation

### Related Documentation

- [CLAUDE.md](../CLAUDE.md) - LLM coding assistant instructions
- [README.md](../README.md) - User-facing documentation
- [CHANGELOG.md](../CHANGELOG.md) - Version history

---

**Architecture Status:** ✅ Production-ready, fully implemented

Repository checks verify these architecture properties:
- Thread safety with race detector validation
- Zero import cycles
- Defined test coverage thresholds
- Production use with real provider APIs
