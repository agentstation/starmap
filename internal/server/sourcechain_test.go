package server

import (
	stderrors "errors"
	"net/http"
	"testing"

	"github.com/agentstation/starmap/pkg/catalogs"
	protocol "github.com/agentstation/starmap/pkg/catalogs/remote"
	"github.com/agentstation/starmap/pkg/errors"
	"github.com/agentstation/starmap/runtime"
)

// TestSourceChainStatusSeparatesNoChainFromOutage proves the two failure
// statuses of the source-chain route. A server without a connected runtime has
// no instance identity, so it serves no chain and answers with a not-found
// status. A downstream reads that status as an origin without a disclosed
// chain. A document that the server cannot build answers with an unavailable
// status, which a downstream reads as an outage.
func TestSourceChainStatusSeparatesNoChainFromOutage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		status     runtime.Status
		wantStatus int
	}{
		{name: "no connected runtime serves no chain", wantStatus: http.StatusNotFound},
		{
			name:       "an invalid document is unavailable",
			status:     runtime.Status{InstanceIdentity: "hop\x00identity"},
			wantStatus: http.StatusServiceUnavailable,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			app := newMockApplication()
			app.runtimeStatus = &test.status
			endpoint := serveTestRouter(t, app)
			client, err := protocol.NewClient(
				endpoint+"/api/v1", http.DefaultClient, catalogs.CurrentCatalogSchemaVersion,
			)
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			_, err = client.FetchSourceChain(t.Context())
			var apiErr *errors.APIError
			if !stderrors.As(err, &apiErr) || apiErr.StatusCode != test.wantStatus {
				t.Fatalf("FetchSourceChain error = %v, want the typed status %d", err, test.wantStatus)
			}
		})
	}
}
