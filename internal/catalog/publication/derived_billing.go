package publication

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/agentstation/starmap"
	"github.com/agentstation/starmap/pkg/catalogs"
	"github.com/agentstation/starmap/pkg/catalogs/evidence"
	pkgerrors "github.com/agentstation/starmap/pkg/errors"
	"github.com/agentstation/starmap/pkg/provenance"
	"github.com/agentstation/starmap/pkg/sources"
)

// Derived billing gives each chat model of a provider with known billing terms
// an explicit billing.text_chat record. The publisher writes the record into its
// saved baseline, so replay of the checkpoint stays exact and the record ships as
// plain model data.
//
// The baseline provenance of the billing field marks a derived record. The mark
// is one entry with derivedTextChatBillingReason and the derived value. The
// payload carries provenance, so the mark survives publication and promotion.
// Billing without the mark comes from an author or a source. This step never changes it.

const (
	// derivedBillingField is the provenance field of the model billing record.
	derivedBillingField = "billing"
	// derivedTextChatBillingReason marks billing that this step wrote.
	derivedTextChatBillingReason = "derived by the catalog publisher from provider billing terms (text_chat) and current token pricing"
	// derivedBillingGenerationPrefix identifies a baseline that this step rebuilt.
	derivedBillingGenerationPrefix = "derived-billing-"
	// tokensPerMillion converts a per-token price to a per-million-token price.
	tokensPerMillion = 1_000_000
	// priceTolerance is the relative tolerance that the catalog uses to compare price units.
	priceTolerance = 1e-9
)

// DerivedBillingExclusionReason states why a chat model has no derived billing.
type DerivedBillingExclusionReason string

const (
	// DerivedBillingCacheReadAboveInput means that the cache_read price is above the
	// input price. The terms cannot explain a cached token that costs more.
	DerivedBillingCacheReadAboveInput DerivedBillingExclusionReason = "cache_read_above_input"
	// DerivedBillingAbsentFromBaseline means that the model is in the accepted catalog
	// only through an observation. The baseline has no record for the billing.
	DerivedBillingAbsentFromBaseline DerivedBillingExclusionReason = "absent_from_baseline"
)

// DerivedBillingExclusion names one chat model in the run evidence. The terms
// cover the model, but the model received no derived billing.
type DerivedBillingExclusion struct {
	ProviderID      catalogs.ProviderID           `json:"provider_id"`
	ProviderModelID catalogs.ProviderModelID      `json:"provider_model_id"`
	Reason          DerivedBillingExclusionReason `json:"reason"`
}

// textChatTerms is how a provider charges a chat completion:
//
//	(prompt - cached) * input + cached * cache_read + completion * output
//
// Completion tokens include reasoning tokens at the output rate. The provider
// charges no cache write.
type textChatTerms struct {
	// cachedTokensReported is true when each response reports the cached prompt
	// tokens, with an explicit zero on a cache miss.
	cachedTokensReported bool
	// requestCharge is true when a per-request price also applies.
	requestCharge bool
}

// providerTextChatTerms holds the billing terms that the publisher applies.
var providerTextChatTerms = map[catalogs.ProviderID]textChatTerms{
	catalogs.ProviderIDDeepInfra: {cachedTokensReported: true, requestCharge: false},
}

// deriveBaselineBilling derives billing from the accepted catalog and applies it to
// the baseline. It returns the same state when the baseline does not change.
func deriveBaselineBilling(state *State) (*State, []DerivedBillingExclusion, error) {
	current, err := catalogs.DecodeCatalogGeneration(state.current)
	if err != nil {
		return nil, nil, err
	}
	baseline, err := catalogs.DecodeCatalogGeneration(state.baseline)
	if err != nil {
		return nil, nil, err
	}
	builder, err := catalogs.NewBuilderFrom(baseline)
	if err != nil {
		return nil, nil, err
	}
	marks := baseline.Provenance().Map()
	var exclusions []DerivedBillingExclusion
	changed := false
	for _, providerID := range slices.Sorted(maps.Keys(providerTextChatTerms)) {
		derived, accepted, excluded, err := deriveProviderBilling(current, providerID, providerTextChatTerms[providerID])
		if err != nil {
			return nil, nil, err
		}
		exclusions = append(exclusions, excluded...)
		provider, err := builder.Provider(providerID)
		if pkgerrors.IsNotFound(err) {
			provider = catalogs.Provider{}
		} else if err != nil {
			return nil, nil, err
		}
		providerChanged := false
		for _, id := range slices.Sorted(maps.Keys(provider.Models)) {
			model := provider.Models[id]
			want, derivable := derived[catalogs.ProviderModelID(id)]
			delete(derived, catalogs.ProviderModelID(id))
			key := billingProvenanceKey(providerID, id)
			marked := isDerivedBilling(model.Billing, marks[key])
			switch {
			case model.Billing != nil && !marked:
				continue
			case !accepted[catalogs.ProviderModelID(id)]:
				// The accepted catalog gives no evidence about this model, so the
				// baseline keeps its record. A new publisher state can select an
				// embedded catalog with derived billing before it accepts that catalog.
				continue
			case derivable && marked && sameBilling(model.Billing, want):
				continue
			case derivable:
				model.Billing = want
				accepted := current.Provenance().FindModelField(providerID, id, derivedBillingField)
				marks[key] = []provenance.Entry{derivedMark(want, state.current.Manifest.GeneratedAt, marks[key], accepted)}
			case marked || model.Billing == nil && onlyDerivedMarks(marks[key]):
				model.Billing = nil
				delete(marks, key)
			default:
				continue
			}
			providerChanged = true
		}
		for _, id := range slices.Sorted(maps.Keys(derived)) {
			exclusions = append(exclusions, DerivedBillingExclusion{ProviderID: providerID, ProviderModelID: id, Reason: DerivedBillingAbsentFromBaseline})
		}
		if providerChanged {
			if err := builder.SetProvider(provider); err != nil {
				return nil, nil, err
			}
			changed = true
		}
	}
	if !changed {
		return state, exclusions, nil
	}
	builder.SetProvenance(marks)
	catalog, err := builder.Build()
	if err != nil {
		return nil, nil, err
	}
	generation, err := derivedBillingBaseline(catalog, state.baseline.Manifest)
	if err != nil {
		return nil, nil, err
	}
	next := *state
	next.baseline = generation
	return &next, exclusions, nil
}

// deriveProviderBilling returns the billing that the terms give for each chat
// offering of the provider in the accepted catalog. It also returns the set of
// all offerings of the provider in the accepted catalog.
func deriveProviderBilling(current *catalogs.Catalog, providerID catalogs.ProviderID, terms textChatTerms) (map[catalogs.ProviderModelID]*catalogs.ModelBilling, map[catalogs.ProviderModelID]bool, []DerivedBillingExclusion, error) {
	offerings, err := current.ProviderOfferings(providerID)
	if pkgerrors.IsNotFound(err) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	derived := make(map[catalogs.ProviderModelID]*catalogs.ModelBilling)
	accepted := make(map[catalogs.ProviderModelID]bool, len(offerings))
	var exclusions []DerivedBillingExclusion
	for _, offering := range offerings {
		accepted[offering.ProviderModelID] = true
		if !offering.Supports(catalogs.ProviderOperationChatCompletions) {
			continue
		}
		entries := current.Provenance().FindModelField(providerID, string(offering.ProviderModelID), derivedBillingField)
		if offering.Billing != nil && !isDerivedBilling(offering.Billing, entries) {
			continue
		}
		billing, cacheReadAboveInput := terms.derive(offering.Pricing)
		if cacheReadAboveInput {
			exclusions = append(exclusions, DerivedBillingExclusion{ProviderID: providerID, ProviderModelID: offering.ProviderModelID, Reason: DerivedBillingCacheReadAboveInput})
		}
		if billing != nil {
			derived[offering.ProviderModelID] = &catalogs.ModelBilling{TextChat: billing}
		}
	}
	return derived, accepted, exclusions, nil
}

// derive returns the text-chat billing for the pricing, or nil when the pricing
// does not fit the terms. The prices fit only when all of these are true:
//   - The prices are flat USD token prices with no tiers.
//   - The pricing gives a value for the input price and the output price.
//   - There is no cache_write and no audio token price.
//   - A reasoning price, if present, is equal to the output price.
//   - A request price, if present, agrees with the request charge of the terms.
//   - A cache_read price, if present, is not above the input price.
//
// The second result is true when only the cache_read price prevents billing.
func (terms textChatTerms) derive(pricing *catalogs.ModelPricing) (*catalogs.TextChatBilling, bool) {
	if pricing == nil || pricing.Currency != catalogs.ModelPricingCurrencyUSD || len(pricing.Tiers) != 0 || pricing.Tokens == nil {
		return nil, false
	}
	tokens := pricing.Tokens
	input, inputKnown := knownPerMillion(tokens.Input)
	output, outputKnown := knownPerMillion(tokens.Output)
	if !inputKnown || !outputKnown || tokens.CacheWrite != nil || tokens.AudioInput != nil || tokens.AudioOutput != nil {
		return nil, false
	}
	if tokens.Reasoning != nil {
		reasoning, known := knownPerMillion(tokens.Reasoning)
		if !known || !samePrice(reasoning, output) {
			return nil, false
		}
	}
	var request *float64
	if pricing.Operations != nil {
		request = pricing.Operations.Request
	}
	if terms.requestCharge != (request != nil && *request != 0) {
		return nil, false
	}
	classes := []catalogs.TokenBillingClass{catalogs.TokenBillingInput}
	if cacheRead, cached := knownPerMillion(tokens.CacheRead); cached && terms.cachedTokensReported {
		if cacheRead > input && !samePrice(cacheRead, input) {
			return nil, true
		}
		classes = append(classes, catalogs.TokenBillingCacheRead)
	}
	requestCharge := terms.requestCharge
	return &catalogs.TextChatBilling{
		Input:         classes,
		Output:        []catalogs.TokenBillingClass{catalogs.TokenBillingOutput},
		RequestCharge: &requestCharge,
	}, false
}

// knownPerMillion returns the known price for one million tokens. A cost can
// record its amount in either unit.
func knownPerMillion(cost *catalogs.ModelTokenCost) (float64, bool) {
	if cost == nil {
		return 0, false
	}
	million, millionState := cost.Amount(catalogs.CostUnitPerMillion)
	token, tokenState := cost.Amount(catalogs.CostUnitPerToken)
	switch {
	case millionState == catalogs.ValueKnown && million != 0:
		return million, true
	case tokenState == catalogs.ValueKnown && token != 0:
		return token * tokensPerMillion, true
	default:
		return 0, millionState == catalogs.ValueKnown || tokenState == catalogs.ValueKnown
	}
}

func samePrice(left, right float64) bool {
	return math.Abs(left-right) <= math.Max(math.Abs(left), math.Abs(right))*priceTolerance
}

// isDerivedBilling reports whether the billing is the record that this step
// wrote. The latest provenance entry must carry the mark and the same value.
func isDerivedBilling(billing *catalogs.ModelBilling, entries []provenance.Entry) bool {
	_, marked := latestDerivedMark(billing, entries)
	return marked
}

// derivedMark returns the mark for derived billing. It keeps an earlier mark with
// the same value and its timestamp. An embedded copy that precedes promotion
// lacks the billing, so the baseline merge removes it and this step adds it
// again. The earlier mark keeps the baseline bytes the same in that cycle.
func derivedMark(billing *catalogs.ModelBilling, at time.Time, earlier ...[]provenance.Entry) provenance.Entry {
	for _, entries := range earlier {
		if mark, marked := latestDerivedMark(billing, entries); marked {
			mark.Value = billing
			return mark
		}
	}
	return provenance.Entry{
		Source: sources.LocalCatalogID, Field: derivedBillingField, Value: billing,
		Timestamp: at, Reason: derivedTextChatBillingReason,
	}
}

// latestDerivedMark returns the latest entry when it is a mark of this step with
// the same billing value.
func latestDerivedMark(billing *catalogs.ModelBilling, entries []provenance.Entry) (provenance.Entry, bool) {
	if billing == nil || len(entries) == 0 {
		return provenance.Entry{}, false
	}
	latest := entries[0]
	for _, entry := range entries[1:] {
		if !entry.Timestamp.Before(latest.Timestamp) {
			latest = entry
		}
	}
	return latest, latest.Reason == derivedTextChatBillingReason && sameBilling(latest.Value, billing)
}

// onlyDerivedMarks reports whether a billing field has only entries that this
// step wrote. A merge can delete the billing record and keep such an entry.
func onlyDerivedMarks(entries []provenance.Entry) bool {
	return len(entries) != 0 && !slices.ContainsFunc(entries, func(entry provenance.Entry) bool {
		return entry.Reason != derivedTextChatBillingReason
	})
}

// sameBilling compares a billing value in canonical JSON. A decoded provenance
// value is a generic JSON map, and a new value is a typed record.
func sameBilling(value any, billing *catalogs.ModelBilling) bool {
	left, err := canonicalBilling(value)
	if err != nil {
		return false
	}
	right, err := canonicalBilling(billing)
	return err == nil && left == right
}

func canonicalBilling(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	var billing catalogs.ModelBilling
	if err := json.Unmarshal(raw, &billing); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(billing)
	return string(canonical), err
}

func billingProvenanceKey(providerID catalogs.ProviderID, modelID string) string {
	return string(evidence.ResourceTypeModel) + ":" + provenance.ModelResourceID(string(providerID), modelID) + ":" + derivedBillingField
}

// derivedBillingBaseline rebuilds the baseline generation with the same run
// identity, time, and evidence. The generation ID depends on the payload and
// the evidence, so the same derived baseline always has the same identity.
func derivedBillingBaseline(catalog *catalogs.Catalog, manifest catalogs.GenerationManifest) (catalogs.Generation, error) {
	payload, err := catalogs.EncodeCatalogPayload(catalog)
	if err != nil {
		return catalogs.Generation{}, err
	}
	candidateEvidence, err := authoredBaselineEvidence(catalog, manifest, manifest, manifest)
	if err != nil {
		return catalogs.Generation{}, err
	}
	identity, err := json.Marshal(struct {
		Payload  string
		Evidence starmap.CandidateEvidence
	}{catalogs.DescribeCatalogPayload(payload).Checksum, candidateEvidence})
	if err != nil {
		return catalogs.Generation{}, err
	}
	candidate, err := starmap.NewCandidate(catalog, candidateEvidence,
		starmap.WithCandidateGenerationID(derivedBillingGenerationPrefix+strings.TrimPrefix(receiptChecksum(identity), "sha256:")))
	if err != nil {
		return catalogs.Generation{}, err
	}
	return candidate.Generation(manifest.SyncRunID, manifest.GeneratedAt)
}
