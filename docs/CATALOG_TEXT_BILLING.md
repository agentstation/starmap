# Text chat billing

Catalog schema 11 adds `billing.text_chat` to provider offerings.
The record declares every charge for online text chat at the default service level.
It covers streaming, ordinary text messages, and client function declarations.
It excludes media, hosted tools, provider extensions, batch discounts, and other service levels.
Missing billing remains unknown, even when some prices exist.

```yaml
billing:
  text_chat:
    input: [input, cache_read]
    output: [output]
    request_charge: false
```

The input classes partition the complete input token count.
The output classes partition the complete output token count.
The `input` and `output` classes are mandatory.
Each class names the corresponding field under `pricing.tokens`.
A class absent from a declaration has no separate charge.

| Class | Meaning |
| --- | --- |
| `input` | Input tokens outside declared cache classes. |
| `cache_read` | Input tokens that the provider reads from its cache. |
| `cache_write` | Input tokens that the provider writes to its cache. |
| `output` | Output tokens outside a declared reasoning class. |
| `reasoning` | Output reasoning tokens with a separate rate. |

If the output list omits `reasoning`, the output rate includes reasoning tokens.
A consumer must normalize provider counters into these disjoint classes before settlement.
It must not count one token in two classes.

`request_charge` requires an explicit boolean.
When true, the `pricing.operations.request` charge also applies once per provider call.
Every declared class requires its own known rate for monetary admission.
An explicit zero rate means free. A missing rate does not.

Prices remain a separate catalog record.
A price update must preserve the billing declaration unless the source explicitly replaces it.
Consumers retain the selected generation, declaration, and exact rates for each admitted attempt.
A declaration grants no model capability or inference permission.

## Provider evidence and current scope

The OpenAI `gpt-4o-mini` serving record declares input, cached input, and output charges.
Its [model reference](https://developers.openai.com/api/docs/models/gpt-4o-mini) documents these rates and the model limits.
This declaration covers the text subset of its chat operation.
Other offerings require their own verified declarations. Consumers must not copy this contract based on protocol compatibility.

The declaration does not supply an input token counter.
A consumer can use declared provider limits for conservative reservations.
A narrower reservation needs verified request bounds.
Approximate token counts cannot establish a strict spending bound.

## Derived DeepInfra billing

The catalog publisher derives `billing.text_chat` for DeepInfra chat offerings on each scheduled run.
The provider terms are a Go table in `internal/catalog/publication/derived_billing.go`.
DeepInfra is the only provider in that table.
The terms state that DeepInfra reports cached input tokens and has no request charge.

The publisher derives billing only from flat USD token prices with no tiers.
Each derived declaration has these classes:

- `input` contains `input`, and also `cache_read` when a `cache_read` price exists.
- `output` contains `output`.
- `request_charge` is false.

The publisher derives no billing in these conditions:

- The input price or the output price is unknown.
- A `cache_write`, audio, or request price exists.
- The reasoning price differs from the output price.
- The `cache_read` price is above the input price.

Authored billing always wins.
The publisher never replaces billing that it did not derive.

### Baseline step

The step runs after admission and before the publisher replays its baseline.
It reads prices from the accepted catalog, which is the result of the previous run.
It writes the billing into the saved publisher baseline.
It sets a new baseline only when the billing changes.
When nothing changes, the baseline bytes stay the same.
The checkpoint saves the baseline bytes, so a restored checkpoint replays exactly.

A price change reaches the billing one run later.
Example: a run drops the Kimi `cache_read` price.
That run publishes the declaration `[input, cache_read]` with no `cache_read` price.
The next run publishes the declaration `[input]`.

During the run that drops the price, validation accepts the declaration.
The `cache_read` class has no rate, so a consumer cannot value a request to that model.
Until the next run, Starport monetary admission treats the spend bound of that model as unknown.

A new model has the same delay.
The provider source admits a DeepInfra model only after a reviewer authors its `model_ref`.
The first run that publishes the reviewed model publishes it with no billing.
The next run publishes its derived billing.

### Mark

Each derived declaration has a provenance entry at `model:deepinfra/<model>:billing`.
The entry has the source `local_catalog`, the field `billing`, and the derived value.
Its reason starts with `derived by the catalog publisher`.
The payload keeps provenance, so the mark survives promotion and the embedded copy.
Provenance is not part of the semantic checksum.

The publisher treats billing as derived only when both conditions are true:

- The latest provenance entry for the model has the derived reason.
- The entry value equals the current billing.

The publisher replaces or withdraws only billing with this mark.
A withdrawn class does not come back from an earlier embedded copy, because the mark identifies that copy as derived.

Before a promotion merges, the embedded copy has no derived billing.
The baseline merge then removes the billing, and the step adds it again.
The step keeps the earlier mark and its timestamp when the value does not change.
Thus the baseline bytes stay the same in each run until the promotion.

### Run evidence

The publish tool reports `billing_exclusions` for each covered chat model that received no derived billing.
Each entry has a provider ID, a provider model ID, and one of these reasons:

| Reason | Meaning |
| --- | --- |
| `cache_read_above_input` | The `cache_read` price is above the input price. |
| `absent_from_baseline` | The model is in the accepted catalog but not in the publisher baseline. |

The catalog-generation workflow writes the entries to `billing-exclusions.log` in the catalog-validation artifact.
The signed run receipt does not record the exclusions.
A restored run reports no exclusions.

## Validation

JSON, YAML, catalog copies, and immutable offerings retain the complete declaration.
Validation rejects missing request decisions, missing ordinary classes, repeated classes, and classes in the wrong group.
Schema 10 retains recognition billing support.
Payloads below schema 11 cannot carry text-chat declarations.

Run the focused contract tests:

```sh
go test -race -count=1 ./pkg/catalogs -run 'Test(TextChat|RecognitionBilling)'
```
