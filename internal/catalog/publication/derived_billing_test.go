package publication

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agentstation/starmap"
	testcatalog "github.com/agentstation/starmap/internal/test/catalog"
	"github.com/agentstation/starmap/pkg/catalogs"
	"github.com/agentstation/starmap/pkg/catalogs/storage"
	"github.com/agentstation/starmap/pkg/sources"
	catalogruntime "github.com/agentstation/starmap/runtime"
)

const (
	derivedBillingKimi  = "moonshotai/Kimi-K2.6"
	derivedBillingPlain = "meta-llama/Plain-Chat"
	derivedBillingFlux  = "black-forest-labs/FLUX-1-schnell"
)

func TestPublisherDerivesTextChatBillingAndReplaysIt(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	state := derivedBillingState(t, catalog)
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)

	first := derivedBillingCycle(t, state, profile, derivedBillingRun(t, catalog, profile, at, nil), "first")
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingPlain, catalogs.TokenBillingInput)

	checkpoint, err := EncodeState(first.Next)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := RestoreState(t.Context(), checkpoint.Data, checkpoint.Checksum)
	if err != nil {
		t.Fatalf("restore the derived-billing checkpoint: %v", err)
	}
	if !bytes.Equal(restored.Generation().Payload, first.Next.Generation().Payload) {
		t.Fatal("the restored state does not reproduce the accepted catalog")
	}

	second := derivedBillingCycle(t, restored, profile, derivedBillingRun(t, catalog, profile, at, nil), "second")
	if !bytes.Equal(second.Next.baseline.Payload, restored.baseline.Payload) || second.Next.baseline.Manifest.GenerationID != restored.baseline.Manifest.GenerationID {
		t.Fatal("an identical cycle changed the derived baseline")
	}
	if !second.ReusedArtifact {
		t.Fatal("an identical cycle did not reuse the accepted artifact")
	}
}

func TestPublisherWithdrawsCacheReadBillingAfterPriceDrop(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	first := derivedBillingCycle(t, derivedBillingState(t, catalog), profile, derivedBillingRun(t, catalog, profile, at, nil), "first")
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)

	// The run that observes the drop derives from the catalog that it starts
	// with, so its candidate still carries the cache_read class.
	dropped := derivedBillingCycle(t, first.Next, profile, derivedBillingRun(t, catalog, profile, at.Add(time.Minute), dropKimiCacheRead), "dropped")
	wantTextChatBilling(t, dropped.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
	if offeringPricing(t, dropped.Next.Generation(), derivedBillingKimi).Tokens.CacheRead != nil {
		t.Fatal("the dropped cache_read price is still published")
	}

	next := derivedBillingCycle(t, dropped.Next, profile, derivedBillingRun(t, catalog, profile, at.Add(2*time.Minute), dropKimiCacheRead), "next")
	wantTextChatBilling(t, next.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput)
	wantTextChatBilling(t, next.Next.Generation(), derivedBillingPlain, catalogs.TokenBillingInput)
}

func TestPublisherWithdrawsDerivedBillingWhenPricesNoLongerFit(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	addCacheWrite := func(models map[string]*catalogs.Model) {
		models[derivedBillingPlain].Pricing.Tokens.CacheWrite = &catalogs.ModelTokenCost{Per1M: 0.3}
	}
	first := derivedBillingCycle(t, derivedBillingState(t, catalog), profile, derivedBillingRun(t, catalog, profile, at, nil), "first")
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingPlain, catalogs.TokenBillingInput)
	changed := derivedBillingCycle(t, first.Next, profile, derivedBillingRun(t, catalog, profile, at.Add(time.Minute), addCacheWrite), "changed")
	next := derivedBillingCycle(t, changed.Next, profile, derivedBillingRun(t, catalog, profile, at.Add(2*time.Minute), addCacheWrite), "next")
	if billing := offeringBilling(t, next.Next.Generation(), derivedBillingPlain); billing != nil {
		t.Fatalf("Plain billing = %s, want none after a cache_write price", billingJSON(t, billing))
	}
	wantTextChatBilling(t, next.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
}

func TestPublisherDerivesNoBillingWhenCacheReadCostsMoreThanInput(t *testing.T) {
	fixture, profile := derivedBillingFixture(t)
	catalog := editDeepInfraModels(t, fixture, func(models map[string]*catalogs.Model) {
		models[derivedBillingKimi].Pricing.Tokens.CacheRead = &catalogs.ModelTokenCost{Per1M: 1}
	})
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	first := derivedBillingCycle(t, derivedBillingState(t, catalog), profile, derivedBillingRun(t, catalog, profile, at, nil), "first")
	if billing := offeringBilling(t, first.Next.Generation(), derivedBillingKimi); billing != nil {
		t.Fatalf("Kimi billing = %s, want none", billingJSON(t, billing))
	}
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingPlain, catalogs.TokenBillingInput)
	want := []DerivedBillingExclusion{{ProviderID: catalogs.ProviderIDDeepInfra, ProviderModelID: derivedBillingKimi, Reason: DerivedBillingCacheReadAboveInput}}
	if !reflect.DeepEqual(first.BillingExclusions, want) {
		t.Fatalf("billing exclusions = %+v, want %+v", first.BillingExclusions, want)
	}
}

func TestPublisherKeepsAuthoredBilling(t *testing.T) {
	fixture, profile := derivedBillingFixture(t)
	requestCharge := false
	authored := &catalogs.ModelBilling{TextChat: &catalogs.TextChatBilling{Input: []catalogs.TokenBillingClass{catalogs.TokenBillingInput},
		Output: []catalogs.TokenBillingClass{catalogs.TokenBillingOutput}, RequestCharge: &requestCharge}}
	catalog := editDeepInfraModels(t, fixture, func(models map[string]*catalogs.Model) {
		models[derivedBillingKimi].Billing = authored
	})
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	first := derivedBillingCycle(t, derivedBillingState(t, catalog), profile, derivedBillingRun(t, catalog, profile, at, nil), "first")
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput)
	flux, err := fixture.Offering(catalogs.ProviderIDDeepInfra, derivedBillingFlux)
	if err != nil {
		t.Fatal(err)
	}
	if got := offeringBilling(t, first.Next.Generation(), derivedBillingFlux); !reflect.DeepEqual(got, flux.Billing) {
		t.Fatalf("FLUX billing = %s, want %s", billingJSON(t, got), billingJSON(t, flux.Billing))
	}
}

func TestPublisherDerivedBillingSurvivesPromotionRoundTrip(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	original := publicationBaselineFixture(t, catalog)
	state, err := NewState(original, "derived-billing-publisher")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	run := func(minute int, edit func(map[string]*catalogs.Model)) Run {
		return derivedBillingRun(t, catalog, profile, at.Add(time.Duration(minute)*time.Minute), edit)
	}
	first := derivedBillingPromotionCycle(t, state, original, profile, run(0, nil), "first")
	wantTextChatBilling(t, first.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)

	// Before promotion, the embedded copy is the original catalog without billing.
	unpromoted := derivedBillingPromotionCycle(t, first.Next, original, profile, run(1, nil), "unpromoted")
	wantTextChatBilling(t, unpromoted.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)

	// Promotion embeds the exact published generation.
	promoted := unpromoted.Next.Generation()
	stable := derivedBillingPromotionCycle(t, unpromoted.Next, promoted, profile, run(2, nil), "stable")
	wantTextChatBilling(t, stable.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
	if !bytes.Equal(stable.Next.baseline.Payload, unpromoted.Next.baseline.Payload) {
		t.Fatal("the promoted catalog changed the baseline")
	}

	dropped := derivedBillingPromotionCycle(t, stable.Next, promoted, profile, run(3, dropKimiCacheRead), "dropped")
	withdrawn := derivedBillingPromotionCycle(t, dropped.Next, promoted, profile, run(4, dropKimiCacheRead), "withdrawn")
	wantTextChatBilling(t, withdrawn.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput)

	// The stale promoted copy still has the cache_read class. It must not come back as an edit.
	stale := derivedBillingPromotionCycle(t, withdrawn.Next, promoted, profile, run(5, dropKimiCacheRead), "stale")
	wantTextChatBilling(t, stale.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput)
	repromoted := derivedBillingPromotionCycle(t, stale.Next, stale.Next.Generation(), profile, run(6, dropKimiCacheRead), "repromoted")
	wantTextChatBilling(t, repromoted.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput)
	if !bytes.Equal(repromoted.Next.baseline.Payload, stale.Next.baseline.Payload) {
		t.Fatal("a promoted copy of the accepted catalog changed the baseline")
	}
}

// Until a promotion merges, each scheduled run selects the same embedded copy without
// billing. The derived baseline must stay byte-stable and keep one mark per model.
func TestPublisherKeepsDerivedBaselineStableBeforePromotion(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	original := publicationBaselineFixture(t, catalog)
	state, err := NewState(original, "derived-billing-publisher")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	var baselines []catalogs.Generation
	for cycle, runID := range []string{"first", "second", "third", "fourth"} {
		prepared := derivedBillingPromotionCycle(t, state, original, profile, derivedBillingRun(t, catalog, profile, at.Add(time.Duration(cycle)*time.Minute), nil), runID)
		wantTextChatBilling(t, prepared.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
		baseline, err := catalogs.DecodeCatalogGeneration(prepared.Next.baseline)
		if err != nil {
			t.Fatal(err)
		}
		if marks := baseline.Provenance().FindModelField(catalogs.ProviderIDDeepInfra, derivedBillingKimi, "billing"); len(marks) != 1 {
			t.Fatalf("%s baseline has %d billing provenance entries for %s, want 1", runID, len(marks), derivedBillingKimi)
		}
		baselines = append(baselines, prepared.Next.baseline)
		state = prepared.Next
	}
	for index := 2; index < len(baselines); index++ {
		if !bytes.Equal(baselines[index].Payload, baselines[index-1].Payload) || baselines[index].Manifest.GenerationID != baselines[index-1].Manifest.GenerationID {
			t.Fatalf("cycle %d changed the derived baseline although the embedded copy did not change", index+1)
		}
	}
}

// A new publisher state can select an embedded catalog that already carries derived
// billing while its accepted catalog has no record of those models. The accepted
// catalog gives no evidence about the models, so the baseline must stay the
// verified embedded catalog.
func TestPublisherKeepsDerivedBillingOfModelsOutsideTheAcceptedCatalog(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	published := derivedBillingCycle(t, derivedBillingState(t, catalog), profile, derivedBillingRun(t, catalog, profile, at, nil), "published").Next.Generation()
	wantTextChatBilling(t, published, derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)

	empty, err := catalogs.NewEmpty().Build()
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := NewState(publicationBaselineFixture(t, empty), "derived-billing-publisher")
	if err != nil {
		t.Fatal(err)
	}
	prepared := derivedBillingPromotionCycle(t, fresh, published, profile, derivedBillingRun(t, catalog, profile, at.Add(time.Minute), nil), "fresh")
	if !bytes.Equal(prepared.Next.baseline.Payload, published.Payload) || prepared.Next.baseline.Manifest.GenerationID != published.Manifest.GenerationID {
		t.Fatal("the derive step changed the embedded baseline although the accepted catalog has no record of its models")
	}
	wantTextChatBilling(t, prepared.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
}

func dropKimiCacheRead(models map[string]*catalogs.Model) {
	models[derivedBillingKimi].Pricing.Tokens.CacheRead = nil
}

// derivedBillingPromotionCycle selects the embedded baseline as each scheduled run does, then prepares.
func derivedBillingPromotionCycle(t *testing.T, state *State, embedded catalogs.Generation, profile Profile, run Run, runID string) PreparedPublication {
	t.Helper()
	selected, _, err := selectPublicationBaseline(state, embedded)
	if err != nil {
		t.Fatalf("select the embedded baseline for %s: %v", runID, err)
	}
	return derivedBillingCycle(t, selected, profile, run, runID)
}

func offeringPricing(t *testing.T, generation catalogs.Generation, modelID string) *catalogs.ModelPricing {
	t.Helper()
	catalog, err := catalogs.DecodeCatalogGeneration(generation)
	if err != nil {
		t.Fatal(err)
	}
	offering, err := catalog.Offering(catalogs.ProviderIDDeepInfra, catalogs.ProviderModelID(modelID))
	if err != nil {
		t.Fatal(err)
	}
	return offering.Pricing
}

// editDeepInfraModels returns a copy of the catalog with changed DeepInfra models.
func editDeepInfraModels(t *testing.T, catalog *catalogs.Catalog, edit func(map[string]*catalogs.Model)) *catalogs.Catalog {
	t.Helper()
	builder, err := catalogs.NewBuilderFrom(catalog)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := builder.Provider(catalogs.ProviderIDDeepInfra)
	if err != nil {
		t.Fatal(err)
	}
	edit(provider.Models)
	if err := builder.SetProvider(provider); err != nil {
		t.Fatal(err)
	}
	edited, err := builder.Build()
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

// checkpointBeforeDerivedBillingChecksum is the digest of a checkpoint that
// commit 2fa533b53 wrote from derivedBillingFixture, one cycle at 2026-09-14.
const checkpointBeforeDerivedBillingChecksum = "sha256:40de74b3105cd31f4b0eeadcd48e185e3ce131253a19c17c52e0c9c6c6ed986e"

func TestPublisherResumesCheckpointAcceptedBeforeDerivedBilling(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "derived-billing", "checkpoint-before-derived-billing.json"))
	if err != nil {
		t.Fatal(err)
	}
	state, err := RestoreState(t.Context(), data, checkpointBeforeDerivedBillingChecksum)
	if err != nil {
		t.Fatalf("restore the checkpoint accepted before derived billing: %v", err)
	}
	if billing := offeringBilling(t, state.Generation(), derivedBillingKimi); billing != nil {
		t.Fatalf("the accepted catalog already has Kimi billing %s", billingJSON(t, billing))
	}
	catalog, profile := derivedBillingFixture(t)
	at := time.Date(2026, 9, 14, 0, 1, 0, 0, time.UTC)
	upgraded := derivedBillingCycle(t, state, profile, derivedBillingRun(t, catalog, profile, at, nil), "upgraded")
	wantTextChatBilling(t, upgraded.Next.Generation(), derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
	checkpoint, err := EncodeState(upgraded.Next)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreState(t.Context(), checkpoint.Data, checkpoint.Checksum); err != nil {
		t.Fatalf("restore the first checkpoint with derived billing: %v", err)
	}
}

// TestPublisherSchema19FleetRecordReplays replays a schema-19 fleet record that
// a deployment accepted before derived billing. The record holds a DeepInfra
// chat model without billing.
func TestPublisherSchema19FleetRecordReplays(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "derived-billing", "fleet-replay-schema-19.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Snapshot catalogruntime.FleetSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if err := catalogruntime.ValidateFleetReplay(t.Context(), record.Snapshot, catalogruntime.WithSource(fleetRecordSource{})); err != nil {
		t.Fatalf("replay the schema-19 fleet record: %v", err)
	}
}

// A connected runtime reads each published catalog from its source and retains
// recovery inputs. Replay of those inputs must accept the derived billing, its
// mark, and a later withdrawal.
func TestPublisherDerivedBillingCatalogReplaysInConnectedRuntime(t *testing.T) {
	catalog, profile := derivedBillingFixture(t)
	at := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	addCacheWrite := func(models map[string]*catalogs.Model) {
		models[derivedBillingPlain].Pricing.Tokens.CacheWrite = &catalogs.ModelTokenCost{Per1M: 0.3}
	}
	first := derivedBillingCycle(t, derivedBillingState(t, catalog), profile, derivedBillingRun(t, catalog, profile, at, nil), "first")
	changed := derivedBillingCycle(t, first.Next, profile, derivedBillingRun(t, catalog, profile, at.Add(time.Minute), addCacheWrite), "changed")
	withdrawn := derivedBillingCycle(t, changed.Next, profile, derivedBillingRun(t, catalog, profile, at.Add(2*time.Minute), addCacheWrite), "withdrawn")
	if offeringBilling(t, withdrawn.Next.Generation(), derivedBillingPlain) != nil {
		t.Fatal("the withdrawal cycle did not withdraw the derived Plain billing")
	}
	for name, published := range map[string]catalogs.Generation{"derived": first.Next.Generation(), "withdrawn": withdrawn.Next.Generation()} {
		t.Run(name, func(t *testing.T) {
			source := publishedCatalogSource{generation: published}
			owner := catalogruntime.DirectoryOwner{Product: "starmap", Deployment: "derived-billing", Instance: "replay"}
			directory := filepath.Join(t.TempDir(), "runtime")
			store := storage.NewMemory()
			connected, err := catalogruntime.Open(t.Context(), catalogruntime.WithStateDirectory(directory), catalogruntime.WithDirectoryOwner(owner),
				catalogruntime.WithSchedulerIdentity(source.Identity()), catalogruntime.WithSource(source), catalogruntime.WithAcquisitionEnabled(false),
				catalogruntime.WithRetentionEnabled(false), catalogruntime.WithClientOptions(starmap.WithCatalogStore(store)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = connected.Close() })
			if _, err := connected.RefreshSource(t.Context()); err != nil {
				t.Fatal(err)
			}
			accepted, err := store.Current(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			wantTextChatBilling(t, accepted, derivedBillingKimi, catalogs.TokenBillingInput, catalogs.TokenBillingCacheRead)
			if plain := offeringBilling(t, accepted, derivedBillingPlain); (plain != nil) != (name == "derived") {
				t.Fatalf("Plain billing = %s in the %s catalog", billingJSON(t, plain), name)
			}
			checksums, err := catalogruntime.CatalogRecoveryChecksums(t.Context(), directory, owner, source.Identity(), accepted)
			if err != nil || len(checksums) != 1 {
				t.Fatalf("recovery inputs = %v, %v; want one record", checksums, err)
			}
			recovery, err := catalogruntime.ReadCatalogRecovery(t.Context(), directory, owner, source.Identity(), accepted, checksums[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := catalogruntime.ValidateCatalogReplay(t.Context(), accepted, recovery, catalogruntime.WithSource(source)); err != nil {
				t.Fatalf("replay the %s catalog: %v", name, err)
			}
		})
	}
}

// publishedCatalogSource serves one published catalog generation.
type publishedCatalogSource struct{ generation catalogs.Generation }

func (publishedCatalogSource) Identity() string { return "published-catalog" }

func (s publishedCatalogSource) Read(context.Context) (catalogruntime.SourceRead, error) {
	return catalogruntime.SourceRead{Changed: true, Generation: s.generation.Copy(), PublishedAt: s.generation.Manifest.GeneratedAt}, nil
}

// fleetRecordSource is the configured source of the fleet record. Validation
// compares its identity with the retained inputs and does not read it.
type fleetRecordSource struct{}

func (fleetRecordSource) Identity() string { return "fleet-source" }

func (fleetRecordSource) Read(context.Context) (catalogruntime.SourceRead, error) {
	return catalogruntime.SourceRead{}, errors.New("the fleet record source has no upstream")
}

func derivedBillingState(t *testing.T, catalog *catalogs.Catalog) *State {
	t.Helper()
	state, err := NewState(publicationBaselineFixture(t, catalog), "derived-billing-publisher")
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func derivedBillingCycle(t *testing.T, state *State, profile Profile, run Run, runID string) PreparedPublication {
	t.Helper()
	prepared, err := preparePublication(t.Context(), state, profile, run, runID)
	if err != nil {
		t.Fatalf("prepare %s: %v", runID, err)
	}
	return prepared
}

// offeringBilling returns the published billing of one DeepInfra model.
func offeringBilling(t *testing.T, generation catalogs.Generation, modelID string) *catalogs.ModelBilling {
	t.Helper()
	catalog, err := catalogs.DecodeCatalogGeneration(generation)
	if err != nil {
		t.Fatal(err)
	}
	offering, err := catalog.Offering(catalogs.ProviderIDDeepInfra, catalogs.ProviderModelID(modelID))
	if err != nil {
		t.Fatal(err)
	}
	return offering.Billing
}

func wantTextChatBilling(t *testing.T, generation catalogs.Generation, modelID string, input ...catalogs.TokenBillingClass) {
	t.Helper()
	requestCharge := false
	want := &catalogs.ModelBilling{TextChat: &catalogs.TextChatBilling{Input: input, Output: []catalogs.TokenBillingClass{catalogs.TokenBillingOutput}, RequestCharge: &requestCharge}}
	if got := offeringBilling(t, generation, modelID); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s billing = %s, want %s", modelID, billingJSON(t, got), billingJSON(t, want))
	}
}

func billingJSON(t *testing.T, billing *catalogs.ModelBilling) string {
	t.Helper()
	data, err := json.Marshal(billing)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// derivedBillingFixture returns a DeepInfra catalog with one cached chat model,
// one uncached chat model, and one image model with authored billing.
func derivedBillingFixture(t *testing.T) (*catalogs.Catalog, Profile) {
	t.Helper()
	builder := catalogs.NewEmpty()
	if err := builder.SetAuthor(catalogs.Author{ID: "author", Name: "Author"}); err != nil {
		t.Fatal(err)
	}
	chat := &catalogs.ModelFeatures{Modalities: catalogs.ModelModalities{Input: []catalogs.ModelModality{catalogs.ModelModalityText}, Output: []catalogs.ModelModality{catalogs.ModelModalityText}}}
	image := &catalogs.ModelFeatures{Modalities: catalogs.ModelModalities{Input: []catalogs.ModelModality{catalogs.ModelModalityText}, Output: []catalogs.ModelModality{catalogs.ModelModalityImage}}}
	requestCharge := false
	models := map[string]*catalogs.Model{
		derivedBillingKimi: {ID: derivedBillingKimi, Name: "Kimi", Features: chat, Pricing: &catalogs.ModelPricing{Currency: catalogs.ModelPricingCurrencyUSD, Tokens: &catalogs.ModelTokenPricing{
			Input: &catalogs.ModelTokenCost{Per1M: 0.75}, Output: &catalogs.ModelTokenCost{Per1M: 3.5}, CacheRead: &catalogs.ModelTokenCost{Per1M: 0.15}}}},
		derivedBillingPlain: {ID: derivedBillingPlain, Name: "Plain", Features: chat, Pricing: &catalogs.ModelPricing{Currency: catalogs.ModelPricingCurrencyUSD, Tokens: &catalogs.ModelTokenPricing{
			Input: &catalogs.ModelTokenCost{Per1M: 0.1}, Output: &catalogs.ModelTokenCost{Per1M: 0.2}}}},
		derivedBillingFlux: {ID: derivedBillingFlux, Name: "FLUX", Features: image, Metadata: &catalogs.ModelMetadata{Tags: []catalogs.ModelTag{"image-gen"}},
			Pricing: &catalogs.ModelPricing{Currency: catalogs.ModelPricingCurrencyUSD, Operations: &catalogs.ModelOperationPricing{ImageUnit: new(0.0005)}},
			Billing: &catalogs.ModelBilling{Images: &catalogs.ImageBilling{Basis: catalogs.ImageBillingPixelIterations, Operations: []catalogs.ProviderOperation{catalogs.ProviderOperationImagesGenerations},
				DefaultImages: 1, DefaultWidth: 1024, DefaultHeight: 1024, Iterations: 1, UnitPixels: 1048576, UnitIterations: 1, RequestCharge: &requestCharge}}},
	}
	credentials := testcatalog.APIKeyCredentials("FIXTURE_DEEPINFRA_KEY", "Authorization", catalogs.ProviderCredentialSchemeBearer)
	for id, model := range models {
		slug := strings.ToLower(strings.ReplaceAll(id, "/", "-"))
		if err := builder.SetAuthorModel("author", catalogs.Model{ID: slug, Name: slug, Authors: []catalogs.Author{{ID: "author", Name: "Author"}}}); err != nil {
			t.Fatal(err)
		}
		model.ModelRef = catalogs.ModelDefinitionID("author/" + slug)
	}
	if err := builder.SetProvider(catalogs.Provider{ID: "deepinfra", Name: "DeepInfra", Models: models, Credentials: credentials,
		Catalog: &catalogs.ProviderCatalog{Endpoint: catalogs.ProviderEndpoint{Type: catalogs.EndpointTypeOpenAI, URL: "https://example.test/models", ProtocolOptions: testcatalog.OpenAIProtocolOptions()}}}); err != nil {
		t.Fatal(err)
	}
	catalog, err := builder.Build()
	if err != nil {
		t.Fatal(err)
	}
	binding := sources.ProviderAcquisitionBinding{SchemaVersion: sources.ProviderAcquisitionBindingSchemaVersion, ID: "deepinfra-public", Revision: "1", ProviderID: "deepinfra",
		AccountID: "account", Region: "global", APISurface: "models", CredentialRole: sources.ProviderBindingCatalogAcquisition, CredentialProfileID: "api-key", MembershipAuthority: sources.ProviderMembershipScope}
	profile := Profile{Version: "derived-billing-v1", Scopes: []ScopePolicy{{Scope: Scope{Source: sources.ProvidersID, Binding: &binding}, Enabled: true, Required: true, MaxRetainedAge: time.Hour, DisabledAction: Preserve}}}
	return catalog, profile
}

// derivedBillingRun observes the DeepInfra models of the fixture without billing.
// The edit function changes the observed models before the test builds the observation.
func derivedBillingRun(t *testing.T, catalog *catalogs.Catalog, profile Profile, at time.Time, edit func(map[string]*catalogs.Model)) Run {
	t.Helper()
	observed := editDeepInfraModels(t, catalog, func(models map[string]*catalogs.Model) {
		for _, model := range models {
			model.Billing = nil
		}
		if edit != nil {
			edit(models)
		}
	})
	scope := profile.Scopes[0].Scope
	observation, err := sources.NewObservation(sources.ProvidersID, observed, sources.ObservationMetadata{
		ProviderBinding: scope.Binding, ObservedAt: at, Revision: sources.Revision{Kind: sources.RevisionKindContentDigest},
		Completeness: sources.ObservationCompletenessComplete, Status: sources.ObservationStatusSucceeded})
	if err != nil {
		t.Fatal(err)
	}
	return Run{StartedAt: at, CompletedAt: at, Attempts: []Attempt{{Scope: scope.clone(), Outcome: Succeeded, Observation: &observation}}}
}
