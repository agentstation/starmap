# Starmap development reference

## Architecture Quick Reference

For detailed architecture, see [ARCHITECTURE.md](ARCHITECTURE.md). Here's a quick reference:

### System Layers

```
User Interfaces (CLI, Go Package)
    ↓
Application Composition (internal/cli/app concrete implementation)
    ↓
Root Package (starmap.Client - public API)
    ↓
Public Contracts (catalogs, storage, sources)
    ↑
Explicit Acquisition (acquisition.Syncer)
    ↓
Internal Implementations (reconciliation, CLI, embedded, providers, modelsdev)
```

**Key files:**
- `client.go` / `update.go` - Small immutable root API and publication
- `acquisition/syncer.go` - Explicit opt-in provider/source synchronization
- `internal/catalog/pipeline/` - Prepare-only source pipeline
- `internal/cli/commands/*/application.go` - Consumer-local command roles
- `internal/server/application.go` - HTTP server application role
- `internal/cli/app/app.go` - App implementation

### Sync Pipeline (13 Steps)

See docs/ARCHITECTURE.md § Sync Pipeline for details:

1. Check/set context
2. Parse options
3. Setup timeout
4. Load embedded catalog
5. Validate options
6. Filter sources
7. **Resolve dependencies** (check/install missing deps, filter optional sources)
8. Setup cleanup
9. Fetch from sources (concurrent)
10. Get existing catalog
11. Reconcile catalogs
12. Log changes
13. Save if not dry-run

### Reconciliation System

See docs/ARCHITECTURE.md § Reconciliation System for details:

- **Authority Strategy**: Field-level priorities (default)
- **Source Order Strategy**: Fixed precedence
- Sources: Provider APIs, models.dev (Git/HTTP), Local, Embedded
- Field-level authority determines which source wins

## Common Development Tasks

### Add New Provider

See docs/ARCHITECTURE.md § Data Sources for authority hierarchy.

1. Add to `internal/embedded/catalog/providers.yaml`
2. Add or reuse the canonical authored model under
   `internal/embedded/catalog/authors/{author}/models/{slug}.yaml`
3. Add the serving record under
   `internal/embedded/catalog/providers/{provider}/models` with the exact
   provider ID and an explicit `model: author/slug` link
4. Check if OpenAI-compatible (most are: OpenAI, Groq, DeepSeek, Cerebras, Alibaba Cloud, Fireworks AI, DeepInfra)
5. If compatible: Configure in YAML. If not: Create custom client
6. Register in `internal/providers/clients/provider.go`
7. Add or refresh a governed fixture only when it proves a current wire or
   mapping contract: `make testdata PROVIDER=<provider-id>`

### Modify Sync Logic

See docs/ARCHITECTURE.md § Sync Pipeline for 12-step process.

The sync pipeline is in `internal/catalog/pipeline/` behind the explicit
`acquisition.Syncer` composition:
- Filter → Fetch (concurrent) → Reconcile → Save
- Each stage has clear purpose and error handling

### Update Reconciliation

See docs/ARCHITECTURE.md § Reconciliation System for strategy details.

- Modify authorities: `pkg/catalogs/authority/authority.go`
- Strategies: `internal/catalog/reconciler/strategy.go`
- Field patterns support wildcards: "Pricing.*"

### Working with Commands

Commands define narrow dependency roles in the package that consumes them:

```go
type application interface {
    Catalog() (*catalogs.Catalog, error)
    Logger() *zerolog.Logger
}

func NewCommand(app application) *cobra.Command {
    return &cobra.Command{
        RunE: func(cmd *cobra.Command, args []string) error {
            catalog, err := app.Catalog()  // Atomic immutable generation
            // ... use catalog
        },
    }
}
```

### Dependency Management

Sources can declare external dependencies via `Dependencies()` interface method. The dependency resolver runs in step 7 of the sync pipeline before fetch.

**Implementation:**
- Add `Dependencies() []Dependency` and `IsOptional() bool` methods to Source
- Core resolution is noninteractive by default. The CLI supplies the only prompt adapter.
- Explicit noninteractive policies support auto-install or optional-source skipping
- Optional sources are gracefully skipped if deps missing
- Use `//nolint:gosec` for subprocess calls (commands from trusted source code)

See `internal/deps/checker.go` and `lifecycle.go:resolveDependencies()` for implementation.

## Code Patterns

### Functional Options

Used throughout for configuration:

```go
// Creating instances
sm, _ := starmap.New(
    starmap.WithCatalogPath("./catalog"),
)

syncer, _ := acquisition.New(sm)
result, _ := syncer.Sync(ctx,
    sync.WithProvider("openai"),
    sync.WithDryRun(true),
)
```

See examples: `starmap.New()`, `catalogs.New(catalogs.WithFS(catalogFS))`, `catalogs.NewEmpty()`, `sync.WithProvider()`

### Dependency Injection

See docs/ARCHITECTURE.md § Application Composition for interface pattern.

```go
// Interface defined in the command package where it is consumed.
type application interface {
    Catalog() (*catalogs.Catalog, error)
    Logger() *zerolog.Logger
}

// Implementation in internal/cli/app/
type App struct { /* ... */ }
func (a *App) Catalog() (*catalogs.Catalog, error) { /* ... */ }
```

### Concurrent Fetching

See docs/ARCHITECTURE.md § Data Sources for concurrent pattern.

Provider APIs run in parallel with goroutines and channels:
```go
var wg sync.WaitGroup
results := make(chan Result, len(providers))
for _, provider := range providers {
    wg.Go(func() {
        models, err := provider.Client.ListModels(ctx)
        results <- Result{Provider: provider, Models: models, Error: err}
    })
}
wg.Wait()
close(results)
```

### Merge Strategies

- `MergeReplaceAll`: Provider APIs (fresh data replaces all)
- `MergeAdditive`: models.dev (enhancements, no removal)

## Package Map

**Public contracts**: catalogs, storage, sources, errors, logging, constants

**Internal packages**:

- bootstrap/{manifest,budget}, catalog/{authority,reconciler}, and cli/{app,commands,convert}
- embedded, server, and server/handlers
- sources/{providers,modelsdev,local,payload} and providers/{clients,openai,anthropic,google}
- test/{catalog,logging,providerfixture} and transport

**Application**: consumer-local command/server roles, internal/cli/app (implementation)

See [ARCHITECTURE.md § Package Organization](ARCHITECTURE.md#package-organization) for full structure.

## Environment Variables

**Required** (per provider):
```bash
OPENAI_API_KEY=sk-...
ANTHROPIC_API_KEY=sk-ant-...
GOOGLE_API_KEY=...
GROQ_API_KEY=...
DEEPSEEK_API_KEY=...
CEREBRAS_API_KEY=...
HETZNER_API_KEY=...
DASHSCOPE_API_KEY=...
FIREWORKS_API_KEY=...
DEEPINFRA_TOKEN=...
```

`DEEPINFRA_TOKEN` is optional for DeepInfra catalog fetching because
`GET /v1/openai/models` is public. DeepInfra inference calls require the token.

**Alibaba Cloud Model Studio** (optional non-US workspace domains):
```bash
ALIBABA_MODEL_STUDIO_BASE_URL=https://{WorkspaceId}.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1
```

**Google Vertex** (optional):
```bash
GOOGLE_VERTEX_PROJECT=my-project
GOOGLE_VERTEX_LOCATION=us-central1
GOOGLE_APPLICATION_CREDENTIALS=/path/to/service-account.json
```

## Key File Locations

| File | Purpose |
|------|---------|
| `client.go` / `update.go` | Immutable root API and explicit publication |
| `acquisition/syncer.go` | Opt-in provider/source synchronization |
| `internal/catalog/pipeline/` | Prepare-only source pipeline |
| `internal/cli/commands/*/application.go` | Consumer-local command dependency roles |
| `internal/server/application.go` | HTTP server application role |
| `internal/cli/app/app.go` | App implementation |
| `internal/cli/commands/serve/command.go` | HTTP server CLI command |
| `internal/server/server.go` | Server lifecycle & dependencies |
| `internal/server/router.go` | Route registration & middleware |
| `internal/server/handlers/handlers.go` | Handler base structure |
| `internal/catalog/reconciler/reconciler.go` | Multi-source reconciliation |
| `pkg/catalogs/authority/authority.go` | Field-level authorities |
| `internal/sources/providers/providers.go` | Concurrent provider fetching |
| `internal/providers/clients/provider.go` | Provider client registry |
| `internal/embedded/catalog/providers.yaml` | Provider configurations |
| `internal/embedded/catalog/authors/*/models/*.yaml` | Canonical authored identity and intrinsic facts |
| `internal/embedded/catalog/providers/*/models/**/*.yaml` | Exact provider-serving facts linked by `model: author/slug` |
| `internal/embedded/catalog/endpoints.yaml` | Generated digest-bound endpoint projection, never editable authority |
