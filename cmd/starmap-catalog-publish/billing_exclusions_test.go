package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/agentstation/starmap/pkg/catalogs"
)

// The derive step reads the accepted catalog. A DeepInfra chat model whose cache_read
// price is above its input price gets no billing, and the report names it. A retried
// run reads its retained preparation and reports the same exclusion.
func TestPublicationCommandReportsBillingExclusions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"one","object":"model"}]}`))
	}))
	defer server.Close()
	t.Setenv("PUBLICATION_FIXTURE_KEY", "fixture")
	root := t.TempDir()
	chat := &catalogs.ModelFeatures{Modalities: catalogs.ModelModalities{Input: []catalogs.ModelModality{catalogs.ModelModalityText}, Output: []catalogs.ModelModality{catalogs.ModelModalityText}}}
	kimi := &catalogs.Model{ID: "moonshotai/Kimi-K2.6", Name: "Kimi", ModelRef: "author/kimi", Features: chat, Pricing: &catalogs.ModelPricing{Currency: catalogs.ModelPricingCurrencyUSD,
		Tokens: &catalogs.ModelTokenPricing{Input: &catalogs.ModelTokenCost{Per1M: 0.75}, Output: &catalogs.ModelTokenCost{Per1M: 3.5}, CacheRead: &catalogs.ModelTokenCost{Per1M: 1}}}}
	deepinfra := catalogs.Provider{ID: catalogs.ProviderIDDeepInfra, Name: "DeepInfra", Models: map[string]*catalogs.Model{kimi.ID: kimi}}
	profile, state, checksum := commandInputs(t, root, server.URL, deepinfra)
	args := []string{"-profile", profile, "-state", state, "-state-checksum", checksum,
		"-publisher-id", "command-publisher", "-run-id", "billing-exclusions", "-output-dir", filepath.Join(root, "prepared")}
	const want = `"billing_exclusions":[{"provider_id":"deepinfra","provider_model_id":"moonshotai/Kimi-K2.6","reason":"cache_read_above_input"}]`
	for _, attempt := range []string{"first", "retry"} {
		var report bytes.Buffer
		if err := run(t.Context(), args, &report); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(report.Bytes(), []byte(want)) {
			t.Fatalf("%s report %s does not contain %s", attempt, report.Bytes(), want)
		}
	}
}
