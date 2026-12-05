package remote

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentstation/starmap"
	"github.com/agentstation/starmap/pkg/catalogs"
	protocol "github.com/agentstation/starmap/pkg/catalogs/remote"
	"github.com/agentstation/starmap/pkg/catalogs/storage"
	pkgerrors "github.com/agentstation/starmap/pkg/errors"
	"github.com/agentstation/starmap/runtime"
	"github.com/agentstation/starmap/runtime/status"
)

// TestSourceReadTreatsOnlyNotFoundAsAnUndisclosedChain proves that only a
// not-found chain status means "no disclosure". Every other status is a source
// failure, so a cascaded read never reports an unavailable upstream as healthy.
func TestSourceReadTreatsOnlyNotFoundAsAnUndisclosedChain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		chainStatus int
		wantErr     bool
	}{
		{name: "not found means no disclosure", chainStatus: http.StatusNotFound},
		{name: "service unavailable fails the read", chainStatus: http.StatusServiceUnavailable, wantErr: true},
		{name: "internal error fails the read", chainStatus: http.StatusInternalServerError, wantErr: true},
		{name: "bad gateway fails the read", chainStatus: http.StatusBadGateway, wantErr: true},
		{name: "refused credential fails the read", chainStatus: http.StatusUnauthorized, wantErr: true},
		{name: "forbidden fails the read", chainStatus: http.StatusForbidden, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			generation := subscriberTestGeneration(
				t,
				"generation-chain-status",
				"provider-chain-status",
				time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC),
			)
			server := httptest.NewServer(http.HandlerFunc(
				func(writer http.ResponseWriter, request *http.Request) {
					switch request.URL.Path[len("/api/v1"):] {
					case protocol.ManifestPath:
						writeSubscriberManifest(t, writer, generation)
					case protocol.PayloadPath(generation.Manifest.GenerationID):
						writer.Header().Set("Content-Type", catalogs.CatalogPayloadMediaType)
						_, _ = writer.Write(generation.Payload)
					case protocol.SourceChainPath:
						writer.WriteHeader(test.chainStatus)
					case protocol.EventStreamPath:
						writer.Header().Set("Content-Type", protocol.EventStreamMediaType)
						_, _ = fmt.Fprint(writer, ": connected\n\n")
						writer.(http.Flusher).Flush()
						<-request.Context().Done()
					default:
						http.NotFound(writer, request)
					}
				},
			))
			t.Cleanup(server.Close)

			source, err := NewSource(t.Context(), SourceConfig{Subscriber: Config{
				BaseURL:         server.URL + "/api/v1",
				HTTPClient:      server.Client(),
				CatalogStore:    storage.NewMemory(),
				ShutdownTimeout: time.Second,
			}})
			if err != nil {
				t.Fatalf("NewSource: %v", err)
			}
			t.Cleanup(func() { _ = source.Close() })

			read, err := source.Read(t.Context())
			if !test.wantErr {
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				if read.Health != status.HealthDegraded || read.Chain != nil {
					t.Fatalf("read = health %q chain %v, want an undisclosed degraded read", read.Health, read.Chain)
				}
				if !read.Changed {
					t.Fatal("an undisclosed chain hid the verified generation")
				}
				return
			}
			var apiErr *pkgerrors.APIError
			if !stderrors.As(err, &apiErr) || apiErr.StatusCode != test.chainStatus {
				t.Fatalf("Read error = %v, want the typed status %d", err, test.chainStatus)
			}
		})
	}
}

// TestCascadeStatusReportsAnUnavailableUpstream proves that an upstream 503
// fails the refresh and grades the source unavailable. The runtime keeps
// serving the last verified generation and does not fall back.
func TestCascadeStatusReportsAnUnavailableUpstream(t *testing.T) {
	t.Parallel()

	generation := subscriberTestGeneration(
		t,
		"generation-upstream-outage",
		"provider-upstream-outage",
		time.Date(2026, time.December, 2, 11, 0, 0, 0, time.UTC),
	)
	var fail atomic.Bool
	stopStream := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(
		func(writer http.ResponseWriter, request *http.Request) {
			if fail.Load() {
				http.Error(writer, "upstream unavailable", http.StatusServiceUnavailable)
				return
			}
			switch request.URL.Path[len("/api/v1"):] {
			case protocol.ManifestPath:
				writeSubscriberManifest(t, writer, generation)
			case protocol.PayloadPath(generation.Manifest.GenerationID):
				writer.Header().Set("Content-Type", catalogs.CatalogPayloadMediaType)
				_, _ = writer.Write(generation.Payload)
			case protocol.SourceChainPath:
				writeSourceTestChain(t, writer, generation)
			case protocol.EventStreamPath:
				writer.Header().Set("Content-Type", protocol.EventStreamMediaType)
				_, _ = fmt.Fprint(writer, ": connected\n\n")
				writer.(http.Flusher).Flush()
				select {
				case <-stopStream:
				case <-request.Context().Done():
				}
			default:
				http.NotFound(writer, request)
			}
		},
	))
	t.Cleanup(server.Close)

	source, err := NewSource(t.Context(), SourceConfig{Subscriber: Config{
		BaseURL:         server.URL + "/api/v1",
		HTTPClient:      server.Client(),
		CatalogStore:    storage.NewMemory(),
		ShutdownTimeout: time.Second,
	}})
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })
	connected, err := runtime.Open(t.Context(),
		runtime.WithStateDirectory(filepath.Join(t.TempDir(), "runtime")),
		runtime.WithClientOptions(starmap.WithCatalogStore(storage.NewMemory())),
		runtime.WithSource(source),
		runtime.WithAcquisitionEnabled(false),
		runtime.WithSourceStartupPolicy("require_source"),
		// A zero draw keeps every transient retry at the minimum delay.
		runtime.WithRandom(func() float64 { return 0 }),
	)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = connected.Close() })

	before := connected.Status()
	if before.SourceHealth != runtime.HealthOK || before.GenerationID == "" {
		t.Fatalf("before outage: source %q generation %q, want a healthy loaded source",
			before.SourceHealth, before.GenerationID)
	}

	fail.Store(true)
	close(stopStream)
	_, err = connected.RefreshSource(t.Context())
	var apiErr *pkgerrors.APIError
	if !stderrors.As(err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("RefreshSource error = %v, want the typed upstream 503", err)
	}

	after := connected.Status()
	if after.SourceHealth != runtime.HealthUnavailable {
		t.Fatalf("source health = %q, want %q", after.SourceHealth, runtime.HealthUnavailable)
	}
	if after.SourceReason == "" {
		t.Fatal("an unavailable source reported no reason")
	}
	if after.GenerationID != before.GenerationID {
		t.Fatalf("generation = %q, want the retained %q", after.GenerationID, before.GenerationID)
	}
	if after.Fallback {
		t.Fatalf("runtime fell back (%s) instead of serving the retained generation", after.FallbackReason)
	}
}
