# Catalog Identity Contract

Starmap separates model identity from provider service identity and Starport
routing identity. These identifiers are not interchangeable.

| Term | Canonical meaning | Uniqueness and mutability |
| --- | --- | --- |
| Definition ID | Starmap-owned ID for one provider-independent model definition | Globally unique within a catalog schema; stable across providers and price changes |
| Provider ID | Canonical Starmap ID for one inference provider | Globally unique; provider aliases may resolve to it |
| Provider model ID | Exact provider-facing model identifier sent on that provider's API | Unique only within a provider; opaque and never normalized for routing |
| Offering key | Ordered pair `(Provider ID, Provider model ID)` | Globally unique; the durable identity of one provider service offering |
| Author ID | Canonical organization or author responsible for a definition | Globally unique; authorship does not imply provider availability |
| Entity alias | Alternate spelling for the same provider, author, or definition | Resolves to exactly one canonical entity; cannot encode policy or fan out |
| Route alias | Starport-facing routing name that selects eligible offering keys | Unique in a routing configuration; may fan out and change eligibility without changing catalog identity |

## Invariants

1. A model definition owns provider-independent facts: authorship, family,
   lineage, weights, and intrinsic capabilities.
2. An offering owns its provider model ID, price, limits, availability, and
   regions. It also owns provider lifecycle, endpoint behavior, and request
   overrides.
3. Two providers may expose the same provider model ID. Their offering keys are
   still distinct and neither may overwrite the other.
4. One provider may expose multiple provider model IDs for one definition.
   Those IDs identify distinct offerings linked to the same definition ID.
5. Provider model IDs are opaque. Slashes, dates, namespaces, and case are data,
   not separators or normalization instructions.
6. Aliases are identity equivalence only. An alias resolves to one canonical
   entity and cannot choose among offerings.
7. Starmap materializes route aliases above ingestion. Sources report
   observations. They do not decide routing eligibility, weights, fallback,
   tenancy, or policy.
8. Every offering references exactly one existing provider and one existing
   definition. Every route target references an existing offering key.

## Canonical read boundary

`Catalog.FindModel` and `Catalog.Definition` return the provider-independent
`ModelDefinition`. Provider facts come from `Offering` and
`ProviderOfferings`. The immutable catalog does not expose a flattened
bare-model collection. Such a collection would discard provider identity. It
would make price, limits, lifecycle, and request behavior ambiguous.

`catalogs.ProviderOffering` is the first schema implementing this contract. It
uses a comparable `OfferingKey` and typed `ProviderModelID` and
`ModelDefinitionID` values. It owns all provider-specific service facts.
Request-body
overrides retain exact JSON values rather than passing through `map[string]any`.

`catalogs.ModelDefinition` is its structurally disjoint complement. It owns
canonical authorship, release metadata, typed lineage, weights, architecture,
and intrinsic capabilities. It cannot contain provider service facts.

Immutable catalogs expose canonical `Definition`, `Offering`, and
`ProviderOfferings` lookups. `DefinitionOfferings` maps a definition to its
offerings. `AuthorModel` resolves an author plus slug.

`FindModel` accepts a canonical
`author/slug`, an unambiguous bare slug, or an unambiguous exact provider model
ID. Ambiguous aliases return a typed conflict instead of selecting a winner.
Offering reads use the exact provider tuple and return caller-owned values.
Equal model IDs at two providers never share price, limits, modes, or
request state.

Starport passes `RouteAlias` values to `MaterializeRouteAlias`. Aliases are not
stored by catalog sources. Materialization separates eligible offerings from
missing, unavailable, and retired targets without carrying weights, fallback,
tenant, or strategy policy into Starmap.

## Persisted source shape

The human catalog workspace has two model roles:

- `authors/{author}/models/{slug}.yaml` owns canonical `author/slug` identity
  and intrinsic model facts.
- `providers/{provider}/models/**.yaml` owns the exact opaque provider model ID
  and an explicit `model: author/slug` link. It also owns provider-serving facts
  such as price, limits, availability, lifecycle, modes, and endpoint behavior.

Provider identity is never authorship evidence. Multiple providers may link to
one authored model, and one provider may serve models from many independent
authors. The immutable catalog validates those links and precomputes
definitions, offerings, author membership, aliases, and model-to-offering
indexes.

`endpoints.yaml` is a versioned, digest-bound generated projection of that
join. It is inspectable output, not an editable source or a third authority.

Catalog schema version 3 introduced the `author_models` and `provider_models`
construction-record collections. Schema version 4 adds provider credential
profiles and plane references. The current reader accepts schemas 6 through 10. It rejects earlier schemas.
Schema 10 adds [provider recognition billing units](CATALOG_RECOGNITION_BILLING.md).

Schema 11 adds [complete text-chat charge declarations](CATALOG_TEXT_BILLING.md).


## Canonical rename history

A renamed definition can retain its old canonical ID as a working alias.
The baseline publisher records each rename in `canonical-aliases.yaml` beside `authors.yaml` and `providers.yaml`:

```yaml
- id: author/old-model
  target_id: author/current-model
  publisher_id: catalog-publisher
  state: active
```

The publisher commits the new definition and its rename record together.
Each old ID retains its original target and publisher. Later renames extend the chain without rewriting earlier edges.
A live definition cannot reuse a retired ID. Cycles and conflicting provider-route names cause validation errors.

An active alias has no expiration time. It survives refresh, restart, and binary upgrades when the replacement baseline preserves its history.
To stop resolving an alias, its publisher changes `state` to `removed` and retains the record.
Omitting the record is invalid replacement history. Removing one alias does not remove other aliases that traverse its edge.

`Catalog.CanonicalAliases` returns the immutable index. Its lookups allocate no memory and read no external storage.
`Catalog.FindModel` resolves active canonical aliases before convenience names. A removed alias returns a not-found error.
Exact definition and offering reads retain their existing contracts. Starport must apply operator exclusions and routing permissions after identity resolution.

Local operators use `Runtime.ReplaceRemovalTargets` with `NewAliasRemovalTarget` for a local exclusion.
The runtime keeps that exclusion in the existing removal snapshot. Restoring it clears only the local exclusion and cannot reverse baseline removal.

A canonical model removal follows later rename edges to the current definition, including edges whose aliases no longer resolve requests.
The stored operator target remains unchanged for audit and explicit restore.
Catalog construction indexes the current target so request checks require no graph traversal or allocation.

Embedded acquisition reports model facts without copying baseline rename authority into an observation.
Local acquisition accepts an unchanged projected alias inventory. It refuses edits that differ from the selected baseline.
The baseline publisher must approve rename changes. Provider observations cannot create or remove aliases.

Reconciliation resolves retained provider links through rename history while preserving original observation bytes.
A stale embedded definition cannot revive a retired ID. An explicit local definition that reuses a retired ID causes a conflict.
Catalog schema 9 transports `canonical_aliases` and alias removal targets. Earlier readers must reject that format.

## Membership records in YAML workspaces

`membership-scopes.yaml` preserves accepted provider membership records during catalog projection and release promotion.

Promoted embedded catalogs also retain `generation-manifest.json` with the complete accepted generation manifest.
The bootstrap summary in `generation.json` must match its identity and payload descriptor.
Source observations remain available to validate membership records after compilation.
Each record retains its publisher, binding revision, provider, scope selectors, inventory, and later presence observations.
An absent inventory means unknown membership. An explicit empty inventory means known absence within that scope.

The loader rejects malformed records, unknown fields, and duplicate scopes.
A replacement catalog removes obsolete membership records while preserving unrelated workspace files.
These records carry no credentials or independent inference permission.
