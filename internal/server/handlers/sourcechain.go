package handlers

import (
	"net/http"

	"github.com/agentstation/starmap/internal/server/response"
	protocol "github.com/agentstation/starmap/pkg/catalogs/remote"
	"github.com/agentstation/starmap/pkg/logging"
	"github.com/agentstation/starmap/runtime/status"
)

// HandleCatalogSourceChain handles GET /api/v1/catalog/source-chain.
//
// A server without a connected runtime has no instance identity, so it serves
// no chain. It answers with a not-found status, which a downstream reads as an
// origin without a disclosed chain. Any other failure to build the document
// answers with an unavailable status, which a downstream reads as an outage.
//
// @Summary Source chain manifest
// @Description Safe identities and bounded detail for each cascade hop
// @Tags catalog
// @Produce json
// @Success 200 {object} object
// @Failure 404 {object} response.Response{error=response.Error}
// @Failure 503 {object} response.Response{error=response.Error}
// @Router /api/v1/catalog/source-chain [get].
func (h *Handlers) HandleCatalogSourceChain(w http.ResponseWriter, _ *http.Request) {
	runtimeStatus := h.app.RuntimeStatus()
	if runtimeStatus.InstanceIdentity == "" {
		response.NotFound(w, "Source chain not served", "this server has no connected runtime")
		return
	}
	chain := SourceChainOf(runtimeStatus)
	data, err := protocol.MarshalSourceChain(chain)
	if err != nil {
		response.ServiceUnavailable(w, "Source chain not available")
		return
	}
	w.Header().Set("Content-Type", protocol.SourceChainMediaType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// SourceChainOf builds the served source-chain manifest from runtime status.
// The document carries safe identities and bounded detail only, so it names no
// URL, no credential, and no operator message. A downstream reads it to detect
// a cycle and to grade the propagated origin freshness.
func SourceChainOf(status status.Status) protocol.SourceChain {
	chain := protocol.SourceChain{
		SchemaVersion:    protocol.SourceChainSchemaVersion,
		Identity:         status.InstanceIdentity,
		Health:           sourceChainHealth(status.SourceHealth),
		UpstreamHealth:   sourceChainHealth(status.UpstreamHealth),
		SourceIdentity:   status.SourceIdentity,
		GenerationID:     status.GenerationID,
		ChannelUpdatedAt: status.ChannelUpdatedAt,
		ObservedAt:       status.ObservedAt,
	}
	// The served chain keeps the hop budget, so one node cannot grow a
	// document without bound by forwarding every hop it received.
	hops := status.Chain
	if len(hops) > protocol.MaxSourceChainHops-1 {
		// A downstream detects a cycle from the disclosed hops, so an operator
		// needs to know that this node served fewer hops than it observed.
		logging.Warn().
			Int("observed_hops", len(hops)).
			Int("served_hops", protocol.MaxSourceChainHops-1).
			Msg("Source chain served fewer hops than the runtime observed")
		hops = hops[:protocol.MaxSourceChainHops-1]
	}
	for _, hop := range hops {
		chain.Hops = append(chain.Hops, protocol.SourceChainHop{
			Identity:    hop.Identity,
			Health:      sourceChainHealth(hop.Health),
			PublishedAt: hop.PublishedAt,
			ObservedAt:  hop.ObservedAt,
		})
	}
	return chain
}

// sourceChainHealth converts one runtime health onto the closed chain code.
func sourceChainHealth(health status.Health) string {
	switch health {
	case status.HealthOK:
		return protocol.SourceChainHealthOK
	case status.HealthDegraded:
		return protocol.SourceChainHealthDegraded
	case status.HealthUnavailable:
		return protocol.SourceChainHealthUnavailable
	default:
		return protocol.SourceChainHealthUnknown
	}
}
