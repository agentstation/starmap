package server_test

import (
	"net/http/httptest"
	"testing"

	"github.com/agentstation/starmap"
	"github.com/agentstation/starmap/runtime"
	"github.com/agentstation/starmap/server"
)

// TestCascadeReadsAServerWithoutARuntime proves that a downstream runtime
// reads a server that has no connected runtime. That server serves no source
// chain, so it answers the chain route with a not-found status. The downstream
// reads it as an origin without a disclosed chain and keeps the generation
// instead of grading the upstream unavailable.
func TestCascadeReadsAServerWithoutARuntime(t *testing.T) {
	t.Parallel()

	client, err := starmap.New()
	if err != nil {
		t.Fatalf("starmap.New: %v", err)
	}
	upstream := client.CurrentCatalogState()
	srv, err := server.New(client, server.DefaultConfig())
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	endpoint := httptest.NewServer(srv.Handler())
	t.Cleanup(endpoint.Close)

	leaf := openCascadeRuntime(t, cascade{
		endpoint: cascadeEndpoint{url: endpoint.URL + "/api/v1"},
		identity: "leaf",
	})
	t.Cleanup(func() { _ = leaf.Close() })
	report, err := leaf.RefreshSource(t.Context())
	if err != nil {
		t.Fatalf("RefreshSource: %v", err)
	}
	if !report.Changed {
		t.Fatal("the first read of the upstream reported no change")
	}
	status := leaf.Status()
	if status.PayloadChecksum != upstream.PayloadChecksum {
		t.Fatalf("leaf payload = %q, want the upstream payload %q",
			status.PayloadChecksum, upstream.PayloadChecksum)
	}
	if status.SourceHealth == runtime.HealthUnavailable {
		t.Fatalf("leaf source health = %q, want a readable upstream", status.SourceHealth)
	}
	if len(status.Chain) != 0 {
		t.Fatalf("leaf chain = %#v, want no disclosed hop", status.Chain)
	}
}
