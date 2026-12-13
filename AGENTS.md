# AGENTS.md

> LLM coding assistant instructions for the Starmap project

See [ARCHITECTURE.md](docs/ARCHITECTURE.md) for the system design.

---

## Go Development Standards

**Starmap and Starport use Go 1.27.4 for development, CI, and releases.** Write idiomatic, thread-safe, production-ready code:

- **Simplicity over cleverness** - Follow Effective Go, prioritize readability
- **Thread safety first** - Deep copies for shared data, proper RWMutex usage
- **Typed errors only** - Use `pkg/errors` types, wrap with context, no panic/recover
- **Measure then optimize** - Profile before optimizing, understand allocations
- **Table-driven tests** - Use testdata patterns, always run with `-race`
- **Context propagation** - Cancel-aware operations, timeout handling
- **Defer cleanup** - Always close resources properly
- **Godoc everything exported** - Clear documentation on public APIs

### Modern Go and goago

- Use Go 1.27 language and library features when they improve directness.
- Use `sync.WaitGroup.Go` for goroutines whose lifetimes match the group.
- Run `go tool goago -list -format json` before you interpret the active restrictions.
- Run `go tool goago -stale-ignores -format json ./...` for the completed Go change.
- The built-in goago defaults apply because this repository has no policy file.
- Do not change the policy or add a suppression only to pass the linter.

### Technical writing

- Use `GLOSSARY.md` for developer-facing prose.
- Use the `technical-writing` skill before you edit durable prose.
- Run `make technical-writing-check` after each durable prose change.
- Strict mode applies to maintained documentation and source comments.
- The project policy excludes historical reviews and structured catalog data.

---

## Project Overview

Starmap is a unified AI model catalog system that combines data from provider APIs, models.dev, and embedded sources into a single authoritative catalog.

**For technical deep dive:** See [ARCHITECTURE.md](docs/ARCHITECTURE.md)

## Quick Start

```bash
make all                                # Clean, format, lint, test, build
starmap update                          # Update local catalog
starmap update openai                   # Update specific provider
make testdata PROVIDER=openai           # Refresh one governed provider fixture
```

## Tech Stack

- **Module requirement**: Go 1.27.4
- **Development/release toolchain**: Go 1.27.4
- **Build System**: Make (see Makefile)
- **Key Dependencies**: zerolog (logging), cobra (CLI), goccy/go-yaml (YAML)
- **Testing**: Go testing, testdata pattern with `-update` flag
- **Providers**: OpenAI, Anthropic, Google AI/Vertex, Groq, DeepSeek, Cerebras, Hetzner, Alibaba Cloud, Fireworks AI, DeepInfra

## Catalog contracts

### Thread Safety

**See docs/ARCHITECTURE.md § Thread Safety for full details**

**Publish concrete immutable catalogs. Copy values at collection boundaries:**

```go
// ❌ WRONG - publishes a mutable builder
func Catalog() *catalogs.Builder { return s.builder }

// ✅ CORRECT - atomically returns the concrete immutable catalog
func Catalog() *catalogs.Catalog {
    s.mu.RLock()
    defer s.mu.RUnlock()
    return s.catalog
}
```

**Key patterns:**
- `*catalogs.Builder` is the advanced mutation type. Publish with `Builder.Build()`.
- Published catalogs are immutable and swapped as complete generations
- Collection reads return caller-owned deep copies
- Double-checked locking for singletons
- RWMutex for concurrent access

### Error Handling

**Use typed errors**

```go
// Use typed errors from pkg/errors
&errors.NotFoundError{Resource: "model", ID: modelID}
&errors.SyncError{Provider: "openai", Err: err}
&errors.APIError{Provider: "openai", Endpoint: "/models", StatusCode: 500}
```

### Constants

**NEVER hardcode values:**

```go
// ✅ CORRECT
constants.DirPermissions
constants.DefaultTimeout

// ❌ WRONG
0755
30*time.Second
```

### Provider Clients

**Check OpenAI-compatible first:**

Most providers use unified OpenAI client (`internal/providers/openai/client.go`). Only create custom client if API is incompatible.

**Steps:**
1. Check if provider uses OpenAI-compatible API
2. If yes: configure in `internal/embedded/catalog/providers.yaml`
3. If no: create custom client in `internal/providers/<provider>/`
4. Register in `internal/providers/clients/provider.go`

### Provider Fixture Refresh

After making changes to provider code:

```bash
make testdata PROVIDER=<provider-id>
```

This opt-in command uses the selected provider's embedded YAML record and
catalog-acquisition credentials. Ordinary tests replay checked-in fixtures and
never call provider APIs.

## Development reference

Read [the development reference](docs/agent-reference.md) for provider
setup, sync and reconciliation, command patterns, package locations, and
environment variables. Keep live provider calls separate from offline tests.

## Development Commands

### Build & Development

```bash
make all            # Full cycle: clean, fix, lint, test, build
make build          # Build binary
make install        # Install to $GOPATH/bin
make fix            # Format and tidy
make lint           # Run golangci-lint and goago
```

### Testing

```bash
make test                                   # Run all tests
go test ./pkg/catalogs -race -v            # Race detection
make verify-tests TEST_SUITE=race            # Fresh race suite with timing evidence
```

### Verification gates

```bash
make verify                                     # scripts/verify.sh runs every automated gate
go tool goago -stale-ignores -format json ./...   # Run the pinned restriction linter
bash scripts/verify-live-providers.sh           # Manual only: calls live provider APIs
bash scripts/verify-provider-fixture-drift.sh   # Manual only: calls live provider APIs
```

`make verify` owns every `scripts/verify-*.sh` gate except the two gates above.
Both need real catalog-acquisition credentials, which no workflow holds today, so
run them by hand before a provider client change. A gate that no workflow runs
cannot report a regression, so add each new gate to `scripts/verify.sh` or name
it here.

`verify-provider-fixture-drift.sh` owns the fixture maximum-age and wire-drift
policy. Offline tests stay hermetic. `Fixture.Verify` checks identity, bytes,
and the content digest. It never consults the calendar.
`Fixture.VerifyFreshness` enforces `max_age`. Only this credentialed gate calls
it. A live capture must clear a stale or drifted fixture. Clear a reported
fixture with `make testdata PROVIDER=<provider-id>`.

Each governed fixture belongs to the client that proves its wire contract, so a
custom protocol client owns its own capture path under
`internal/providers/<client>/testdata/providers/<provider-id>/`. Anthropic is the
current example. `make testdata PROVIDER=<provider-id>` selects the right capture
path for you, and the drift gate covers every client.

### Catalog Management

```bash
make update-catalog                         # Update embedded catalog (all providers)
make update-catalog-provider PROVIDER=openai  # Update specific provider
make catalog-generation-check               # Verify safe download/promotion/CLI tooling
make testdata                               # Refresh all governed fixtures
make testdata PROVIDER=openai               # Refresh one provider fixture
```

### Documentation

```bash
make generate       # Generate Go docs
make godoc          # Go docs only
make docs-check     # Verify docs current (CI)
```

## Implementation Notes

**Important Constraints:**
- Go embed requires binary rebuild for catalog changes
- Sync pipeline order: Filter → Fetch → Reconcile → Save
- Provider sources fetch concurrently (goroutines + channels)
- Authority system determines field-level source priority
- Always prefer editing existing files over creating new ones

**Thread Safety:**
- Collections return values (not pointers) for safety
- All catalog access returns deep copies
- See docs/ARCHITECTURE.md § Thread Safety for full guidelines

**Import Cycles:**
- Zero import cycles (validated)
- Dependency flow is unidirectional (see docs/ARCHITECTURE.md)
- Commands define the smallest interface they consume and do not import `internal/cli/app/`

## References

- **[ARCHITECTURE.md](docs/ARCHITECTURE.md)** - Technical deep dive (system components, thread safety, sync pipeline)
- **[CLI.md](docs/CLI.md)** - CLI implementation reference (flags, patterns, examples)
- **[README.md](README.md)** - User-facing documentation
- **[Makefile](Makefile)** - Build automation and commands
- **[pkg/*/README.md](pkg/)** - Individual package documentation
