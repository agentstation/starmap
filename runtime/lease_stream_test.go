package runtime

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentstation/starmap"
	"github.com/agentstation/starmap/pkg/catalogs"
	protocol "github.com/agentstation/starmap/pkg/catalogs/remote"
	"github.com/agentstation/starmap/pkg/catalogs/storage"
	"github.com/agentstation/starmap/remote"
)

// TestLeaseLossEndsTheCascadeStream proves that the cascade event stream
// belongs to the lease holder. A lost lease ends the open stream request, and
// the first refresh after the lease returns subscribes again.
func TestLeaseLossEndsTheCascadeStream(t *testing.T) {
	t.Parallel()

	generation := aliasGeneration(t, "lease-stream")
	manifest, err := protocol.MarshalManifest(generation.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var streams atomic.Int32
	opened := make(chan int32, 4)
	ended := make(chan int32, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1" + protocol.ManifestPath:
			w.Header().Set("Content-Type", protocol.ManifestMediaType)
			_, _ = w.Write(manifest)
		case "/api/v1" + protocol.PayloadPath(generation.Manifest.GenerationID):
			w.Header().Set("Content-Type", catalogs.CatalogPayloadMediaType)
			_, _ = w.Write(generation.Payload)
		case "/api/v1" + protocol.EventStreamPath:
			stream := streams.Add(1)
			w.Header().Set("Content-Type", protocol.EventStreamMediaType)
			_, _ = fmt.Fprint(w, ": connected\n\n")
			w.(http.Flusher).Flush()
			opened <- stream
			<-r.Context().Done()
			ended <- stream
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	source, err := remote.NewSource(t.Context(), remote.SourceConfig{Subscriber: remote.Config{
		BaseURL: server.URL + "/api/v1", HTTPClient: server.Client(), ShutdownTimeout: time.Second,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	leases := &stubLeaseStore{}
	r := openTestRuntime(t,
		WithSource(source),
		WithLeaseStore(leases),
		WithClientOptions(starmap.WithCatalogStore(storage.NewMemory())),
	)

	const waitBound = 30 * time.Second
	await := func(events <-chan int32, want int32, what string) {
		t.Helper()
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("%s: stream %d, want stream %d", what, got, want)
			}
		case <-time.After(waitBound):
			t.Fatalf("%s: no event within %s", what, waitBound)
		}
	}

	if _, err := r.RefreshSource(t.Context()); err != nil {
		t.Fatalf("RefreshSource under the first grant: %v", err)
	}
	await(opened, 1, "first grant opens the stream")

	leases.failLater(stderrors.New("another holder took the lease"))
	if err := r.lease.renewOnce(t.Context()); err == nil {
		t.Fatal("renewal succeeded after the lease was revoked")
	}
	await(ended, 1, "lease loss ends the stream")

	leases.failLater(nil)
	if _, err := r.RefreshSource(t.Context()); err != nil {
		t.Fatalf("RefreshSource after reacquisition: %v", err)
	}
	if state := r.lease.status(); state != leaseHeld {
		t.Fatalf("lease state = %q, want %q", state, leaseHeld)
	}
	await(opened, 2, "reacquisition subscribes again")
}
