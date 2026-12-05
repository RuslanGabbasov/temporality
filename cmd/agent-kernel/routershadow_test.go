package main

// Router shadow dashboard tests (docs/conversational-runtime.md §23): the
// admin surface reads the agreement summary and the freshest disagreements,
// and stays admin-only — the rows carry message excerpts from every
// organization's channels.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

type fakeRouterShadowStore struct {
	stats         workspace.RouterShadowAgreementStats
	disagreements []workspace.RouterShadowRow
	err           error
}

func (s *fakeRouterShadowStore) RouterShadowAgreementStats(context.Context) (workspace.RouterShadowAgreementStats, error) {
	return s.stats, s.err
}

func (s *fakeRouterShadowStore) ListRouterShadowDisagreements(context.Context, int) ([]workspace.RouterShadowRow, error) {
	return s.disagreements, s.err
}

func newRouterShadowServer(t *testing.T, store routerShadowStatsStore) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("admintoken:root:admin:*\nwritertoken:alice:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterRouterShadowRoutes(mux, gate, store)
	return httptest.NewServer(gate.Authenticate(mux))
}

func getRouterShadowJSON(t *testing.T, server *httptest.Server, token string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/router-shadow/agreement", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func TestRouterShadowAgreementDashboard(t *testing.T) {
	rate := 0.75
	store := &fakeRouterShadowStore{
		stats: workspace.RouterShadowAgreementStats{
			Total: 10, Agree: 6, Disagree: 2, Incomparable: 1, Pending: 1, AgreementRate: &rate,
			ByChannel: []workspace.RouterShadowChannelStats{{Channel: "matrix", Total: 10, Agree: 6, Disagree: 2, Pending: 1}},
			Execution: []workspace.RouterShadowExecutionStats{{Execution: "assistant", Served: 9, Declined: 1}},
		},
		disagreements: []workspace.RouterShadowRow{{
			InboundMessageID: "msg-1", Channel: "matrix", TextExcerpt: "сделай отчёт",
			RuntimeExecution: "assistant", LegacyClassification: "task", Agreement: "disagree",
		}},
	}
	server := newRouterShadowServer(t, store)
	defer server.Close()

	status, raw := getRouterShadowJSON(t, server, "admintoken")
	require.Equal(t, 200, status, string(raw))
	var payload routerShadowAgreementResponse
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.EqualValues(t, 10, payload.Total)
	require.EqualValues(t, 6, payload.Agree)
	require.EqualValues(t, 2, payload.Disagree)
	require.EqualValues(t, 1, payload.Incomparable)
	require.EqualValues(t, 1, payload.Pending)
	require.NotNil(t, payload.AgreementRate)
	require.InDelta(t, 0.75, *payload.AgreementRate, 1e-9)
	require.Len(t, payload.ByChannel, 1)
	require.Equal(t, "matrix", payload.ByChannel[0].Channel)
	require.Len(t, payload.Execution, 1)
	require.EqualValues(t, 9, payload.Execution[0].Served)
	require.Len(t, payload.RecentDisagreements, 1)
	require.Equal(t, "task", payload.RecentDisagreements[0].LegacyClassification)
}

func TestRouterShadowAgreementDashboardIsAdminOnly(t *testing.T) {
	server := newRouterShadowServer(t, &fakeRouterShadowStore{})
	defer server.Close()
	status, _ := getRouterShadowJSON(t, server, "writertoken")
	require.Equal(t, 403, status, "the excerpts belong to administrators only")
}

func TestRouterShadowAgreementDashboardNormalizesEmptyDisagreements(t *testing.T) {
	server := newRouterShadowServer(t, &fakeRouterShadowStore{})
	defer server.Close()
	status, raw := getRouterShadowJSON(t, server, "admintoken")
	require.Equal(t, 200, status, string(raw))
	var payload routerShadowAgreementResponse
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.NotNil(t, payload.RecentDisagreements, "a client must never see null where a list is promised")
	require.Empty(t, payload.RecentDisagreements)
	require.Nil(t, payload.AgreementRate, "no comparisons — no rate")
}
