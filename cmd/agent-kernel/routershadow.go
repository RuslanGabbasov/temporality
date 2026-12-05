package main

// Router shadow dashboard (docs/conversational-runtime.md §23,
// docs/conversational-runtime-refactoring.md §15.2): the admin-readable
// agreement surface of shadow mode. The shadow table accumulates the legacy
// intake verdict next to the runtime router's decision for every inbound
// channel message; this endpoint turns those rows into the answer to «is
// there a problem» — agreement rate, per-channel readiness and the runtime
// execution mix — plus the freshest disagreements to read. Nothing here
// drives behavior; it is the measurement that justifies (or delays) moving a
// channel off legacy intake.

import (
	"context"
	"net/http"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// routerShadowStatsStore is the persistence surface of the dashboard —
// narrow enough to fake in route tests.
type routerShadowStatsStore interface {
	RouterShadowAgreementStats(ctx context.Context) (workspace.RouterShadowAgreementStats, error)
	ListRouterShadowDisagreements(ctx context.Context, limit int) ([]workspace.RouterShadowRow, error)
}

// routerShadowAgreementResponse is the dashboard payload: the summary counts
// and the disagreeing messages that produced them.
type routerShadowAgreementResponse struct {
	workspace.RouterShadowAgreementStats
	RecentDisagreements []workspace.RouterShadowRow `json:"recent_disagreements"`
}

// RegisterRouterShadowRoutes exposes the shadow dashboard to administrators
// (§15.2): one read-only endpoint, admin-only — the rows contain message
// excerpts from every organization's channels.
func RegisterRouterShadowRoutes(mux *http.ServeMux, gate *controlplane.Gate, store routerShadowStatsStore) {
	mux.HandleFunc("GET /v1/router-shadow/agreement", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		stats, err := store.RouterShadowAgreementStats(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		disagreements, err := store.ListRouterShadowDisagreements(r.Context(), 20)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if disagreements == nil {
			disagreements = []workspace.RouterShadowRow{}
		}
		writeJSON(w, http.StatusOK, routerShadowAgreementResponse{
			RouterShadowAgreementStats: stats,
			RecentDisagreements:        disagreements,
		})
	})
}
