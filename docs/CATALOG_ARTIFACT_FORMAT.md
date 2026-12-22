# Catalog Artifact Format

Starmap distributes a validated catalog generation as two byte objects:

1. `starmap-catalog.tar.gz`, a deterministic archive with media type
   `application/vnd.agentstation.starmap.catalog-artifact.v1+tar+gzip`.
2. `starmap-catalog.intoto.json`, a detached in-toto Statement v1 that binds
   the archive and its logical members.

The detached statement is reproducible signing input, not proof of publisher
identity by itself. Release publication adds a repository/workflow-bound signed
attestation. Consumers verify that trust proof in addition to the byte-level
checks defined here.

## Archive layout

| Member | Role |
| --- | --- |
| `artifact.json` | Format version, generation identity, schema/consumer compatibility, and exact member descriptors |
| `manifest.json` | Validated generation manifest with source-bound review candidates |
| `catalog.json` | Exact canonical catalog payload bound by the manifest |

The reader accepts no other member, duplicate name, directory, link, or special file.
The descriptor binds each member's filename, media type, size, and SHA-256.
`manifest.json` independently binds `catalog.json`. Normal generation validation
must pass before build and after open.

The generation ID is an immutable logical identifier. The payload and archive
use independent SHA-256 content addresses. Consumers must not infer a
digest from the generation ID. Only the
manifest schema version and consumer-compatibility range, never a Starmap or
Starport binary/release version.

## Reproducibility

For identical validated generation inputs, `artifact.Build` emits
archive and detached-statement output with the same bytes. The archive fixes:

- member order: descriptor, manifest, payload.
- regular-file mode `0644`, zero owner/group, and Unix epoch timestamps.
- USTAR headers, gzip best compression, a fixed gzip OS marker, and no names or
  comments in the gzip header.
- compact deterministic JSON encodings.

The executable fixture pins both the archive SHA-256 and detached-statement
SHA-256. Any format-affecting change therefore requires an explicit format
version and fixture review.

## Verification order

Consumers:

1. bound compressed and expanded input sizes.
2. parse only the three allowed regular-file members.
3. strictly decode `artifact.json` and `manifest.json`.
4. verify manifest identity, validation result, payload checksum/size/media type,
   schema version, and consumer compatibility.
5. verify descriptor member hashes and sizes.
6. verify all detached in-toto subjects and the compatibility predicate.
7. at the publication boundary, verify the signed repository/workflow
   attestation before atomic activation.

`artifact.Open` implements steps 1-6.
`artifact.VerifyRelease` also verifies the exact detached
checksum and requires a caller-supplied `PublisherVerifier` to authenticate the
archive bytes to the expected channel publisher. The verifier owns channel
credentials, clients, trust policy, network access, and lifecycle. The
deterministic statement never substitutes for that identity proof.

`acquisition.Syncer.ImportRelease` is the mutation boundary for portable
releases. It completes every verification before the client mutation
transaction. It decodes the release as a `release_artifact` observation and
combines it with the exact human catalog workspace observation. It then runs
the normal authority reconciler.

Human values and manual-only records therefore survive while a
newer verified release fills or advances lower-authority facts. The reconciled
candidate, not the complete release generation, enters the normal commit path
through catalog-store CAS. The client publishes it atomically.

A failure changes nothing, and
the prior retained generation remains available through `Client.Rollback`.

## Immutable release publication

`artifact.StageReleaseAssets` verifies the archive and statement, then
fsyncs archive, statement, and GNU-compatible SHA-256 file into a temporary
directory and atomically publishes one generation-keyed immutable directory.
An exact retry is idempotent. Existing partial, tampered, or different bytes for
the same generation ID return a typed conflict and are never overwritten.

`go run ./cmd/starmap-catalog-release --generation-store <store> --output-dir
<dir>` reads the filesystem store's exact current committed generation. It
stages the original validation report and every source observation link.
Staging has no embedded-catalog fallback.

Rebuilding a
manifest from projected YAML would erase the commit's evidence lineage. The
scheduled catalog-generation workflow retains its isolated machine store until
staging completes. It publishes those three paths in a catalog-only prerelease
keyed by the facts-only semantic digest. The generation manifest's payload
descriptor continues to bind the exact evidence-bearing bytes. A rerun cannot
silently replace a published asset.

Before staging a successor, the scheduled publisher reads and verifies the current channel and its selected immutable release.
It compares the candidate's rename history with that exact predecessor. The channel stage repeats the check when it selects an existing release.
An unreadable predecessor, missing history, reassigned target, or changed publisher blocks publication. Explicit alias removal retains the edge with `state: removed`.

The staging command accepts `--channel-current <document>` and `--previous-release-dir <assets>` for this check.
An existing channel requires its predecessor directory. An explicit missing or empty channel file causes refusal.
The workflow verifies publisher attestations before these local checks. It uses the verified branch commit as the push parent, so concurrent changes cause refusal.

`bash scripts/verify-canonical-alias-history.sh` also checks embedded YAML against a predecessor commit during PR verification.
The default predecessor is `HEAD^`, which is the target branch in a GitHub PR merge checkout.
Set `CATALOG_ALIAS_BASE_REF` to the actual base commit for a local branch review.

Application releases never append catalog-generation assets. Hosted workflow
execution evidence remains separate from deterministic local verification.

The workflow pins GitHub's `actions/attest-build-provenance` action to an
immutable commit. It grants `attestations: write` and `id-token: write`, then
runs `gh attestation verify`
with the exact repository, signer workflow, and hosted-runner policy before and
after public download. See GitHub's [artifact attestation guidance](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations)
and the [`gh attestation verify` contract](https://cli.github.com/manual/gh_attestation_verify).

## Publication receipts

The artifact package defines a separate receipt for admitted source evidence.
Producer and consumer workflow integration remains incomplete.

`starmap-catalog-run.json` uses schema version 1 and canonical JSON.
Each receipt binds a run ID, run interval, policy version, source policies, and exact catalog artifact identity.
The artifact identity includes generation ID, semantic digest, payload digest, and archive digest.

Source entries distinguish current attempts from fresh, retained, or absent evidence.
Retained evidence preserves its original observation time and must remain within its declared age limit.
Embedded or imported artifact evidence cannot establish fresh acquisition.
Provider entries carry a digest of the complete acquisition binding instead of its private account or project selectors.

`EncodePublicationReceipt` produces deterministic bytes after validation.
`DecodePublicationReceipt` requires canonical encoding, including explicit zero and null fields.
The format limits each receipt to 4 MiB and 4,096 source scopes.

`VerifyPublicationReceipt` checks the selected receipt digest and exact artifact binding.
Callers separately verify publisher provenance, artifact bytes, and branch promotion.

Store each new receipt separately, including runs that reuse an unchanged semantic catalog.
Keep historical catalog artifacts unchanged.
Rejected admission and later publication failures retain their separate execution records.

## Stage exact promotion input

After verifying release provenance, stage its exact generation in a new directory:

```bash
go run ./cmd/starmap-catalog-release \
  --stage-promotion-dir /absolute/path/to/new-catalog \
  --promotion-release-dir /absolute/path/to/downloaded-assets
```

The destination parent must exist. Staging preserves the original generation identity, time, payload, and endpoint projection.
The command validates the complete result before publishing the new directory without replacement.

The command accepts an existing destination only when it verifies an unchanged exact retry. Changed or unrelated contents cause refusal without replacement.
A failed directory flush reports uncertain publication. Retry verifies any complete destination before returning success.

This command stages local source files. Artifact provenance, checked branch promotion, and channel publication remain separate required steps.

## Verify embedded promotion

Verify the embedded input against the exact downloaded release assets:

```bash
go run ./cmd/starmap-catalog-release \
  --verify-promotion-dir internal/embedded/catalog \
  --promotion-release-dir /absolute/path/to/downloaded-assets
```

The command validates the archive and compares its catalog payload with the selected YAML input.
It also checks generation identity, generation time, schema, semantic digest, payload descriptor, and the complete endpoint projection.
Missing or different input causes refusal without a success report. An exact retry produces the same report.

The publisher must separately verify artifact provenance and bind this checkout to the selected merged revision.
This local command does not prove a GitHub merge or advance the channel.
The scheduled workflow still requires checked promotion integration before it can establish that complete publication contract.

## Optional OCI mirror

The scheduled catalog-generation workflow can also mirror the same
three immutable assets to an OCI registry when
`STARMAP_CATALOG_OCI_MIRROR=true`. The target defaults to
`ghcr.io/<owner>/starmap-catalog`. Set `STARMAP_CATALOG_OCI_REPOSITORY` for an
enterprise registry. ORAS publishes the manifest under
`sha256-<archive digest>`. It records the logical generation ID as
`ai.agentstation.starmap.generation` and preserves the catalog archive as a
layer with the artifact media type above.

An OCI manifest digest identifies the manifest and is therefore not expected to
equal its catalog layer digest. Publication reads ORAS's immutable manifest
reference and pulls by that digest. Both the returned layer descriptor and the
downloaded archive bytes must equal the release archive SHA-256. Publication also
compares the detached statement byte-for-byte. Tags are discovery aids only.

Enterprise consumers pin the manifest reference and validate the catalog layer
against a trusted release or hosted archive checksum. This follows ORAS's
[single-file layer media-type convention](https://oras.land/docs/1.2/how_to_guides/pushing_and_pulling/)
and [digest-addressed pull behavior](https://oras.land/docs/commands/oras_pull/).
