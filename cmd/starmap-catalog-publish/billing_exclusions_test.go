package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A retried run reads its retained preparation, so the billing exclusions of the first attempt must survive in that record.
func TestPublicationCommandReportsRetainedBillingExclusions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"one","object":"model"}]}`))
	}))
	defer server.Close()
	t.Setenv("PUBLICATION_FIXTURE_KEY", "fixture")
	root := t.TempDir()
	profile, state, checksum := commandInputs(t, root, server.URL)
	output := filepath.Join(root, "prepared")
	prepare := func() []byte {
		t.Helper()
		var report bytes.Buffer
		args := []string{"-profile", profile, "-state", state, "-state-checksum", checksum,
			"-publisher-id", "command-publisher", "-run-id", "billing-exclusions", "-output-dir", output}
		if err := run(t.Context(), args, &report); err != nil {
			t.Fatal(err)
		}
		return report.Bytes()
	}
	if raw := prepare(); bytes.Contains(raw, []byte(`"billing_exclusions"`)) {
		t.Fatalf("report %s names billing exclusions for a provider without derived-billing terms", raw)
	}
	cache := filepath.Join(output, "prepared-"+strings.TrimPrefix(digest([]byte("billing-exclusions")), "sha256:")+".json")
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(mustRead(t, cache)), &record); err != nil {
		t.Fatal(err)
	}
	const exclusions = `[{"provider_id":"deepinfra","provider_model_id":"moonshotai/Kimi-K2.6","reason":"cache_read_above_input"}]`
	record["billing_exclusions"] = json.RawMessage(exclusions)
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if raw := prepare(); !bytes.Contains(raw, []byte(`"billing_exclusions":`+exclusions)) {
		t.Fatalf("report %s does not contain the retained billing exclusions %s", raw, exclusions)
	}
}
