package llm

// The usage hook is the observability seam the supervisor spend dashboard
// reads: background judge/supervisor passes call the model outside any run,
// so their tokens would otherwise be invisible — no workspace_run row, no
// model.completed event. SetUsageHook + observeUsage journal them instead.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The purpose travels both ways: tagged chains (WithUsagePurpose) keep their
// label, and a resolver that can only reach the client (SetUsagePurpose —
// kernel/agent model cascades) still gets attributed instead of folding into
// "other". The chain wins when both are present.
func TestUsagePurposeClientFallbackAndChainPriority(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(okResponse))
	}))
	defer server.Close()

	newClient := func(purpose string) *Client {
		client := New(Config{BaseURL: server.URL + "/v1", Model: "judge-model", Timeout: 5 * time.Second})
		client.SetUsagePurpose(purpose)
		return client
	}

	// Client label alone: the hook sees it.
	var purposes []string
	client := newClient("extraction")
	client.SetUsageHook(func(ctx context.Context, _ UsageEvent) { purposes = append(purposes, UsagePurposeOf(ctx)) })
	if _, err := client.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(purposes) != 1 || purposes[0] != "extraction" {
		t.Fatalf("client purpose = %v, want [extraction]", purposes)
	}

	// Chain label wins over the client's own.
	purposes = nil
	client = newClient("extraction")
	client.SetUsageHook(func(ctx context.Context, _ UsageEvent) { purposes = append(purposes, UsagePurposeOf(ctx)) })
	ctx := WithUsagePurpose(context.Background(), "triage")
	if _, err := client.Complete(ctx, []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(purposes) != 1 || purposes[0] != "triage" {
		t.Fatalf("chain purpose = %v, want [triage]", purposes)
	}

	// Untagged chain over an unlabeled client stays empty (folds to "other"
	// at the dashboard), and the helper round-trips through WithTimeout.
	purposes = nil
	client = New(Config{BaseURL: server.URL + "/v1", Model: "judge-model", Timeout: 5 * time.Second})
	client.SetUsageHook(func(ctx context.Context, _ UsageEvent) { purposes = append(purposes, UsagePurposeOf(ctx)) })
	tagged, cancel := context.WithTimeout(WithUsagePurpose(context.Background(), "brief"), time.Second)
	defer cancel()
	if got := UsagePurposeOf(tagged); got != "brief" {
		t.Fatalf("purpose after WithTimeout = %q", got)
	}
	if _, err := client.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(purposes) != 1 || purposes[0] != "" {
		t.Fatalf("unlabeled purpose = %v, want [\"\"]", purposes)
	}
}

func TestUsageHookObservesSuccessfulCompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(okResponse))
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL + "/v1", Model: "judge-model", Timeout: 5 * time.Second})
	var got []UsageEvent
	client.SetUsageHook(func(_ context.Context, event UsageEvent) {
		got = append(got, event)
	})

	if _, err := client.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("hook fired %d times, want 1", len(got))
	}
	event := got[0]
	if event.Model != "judge-model" {
		t.Fatalf("model = %q", event.Model)
	}
	if event.Usage.PromptTokens != 3 || event.Usage.CompletionTokens != 2 {
		t.Fatalf("usage = %+v", event.Usage)
	}
}

// A failed call spent nothing worth accounting: the hook must stay silent.
// 401 is deliberate — non-transient statuses return on the first attempt
// (transient 5xx retries until the context dies, which would just park the
// test in the backoff select).
func TestUsageHookSkipsFailedCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL + "/v1", Model: "judge-model", Timeout: 5 * time.Second})
	fired := 0
	client.SetUsageHook(func(_ context.Context, _ UsageEvent) { fired++ })

	if _, err := client.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("Complete must fail against a 401 upstream")
	}
	if fired != 0 {
		t.Fatalf("hook fired %d times on failures, want 0", fired)
	}
}

// A client without a hook behaves exactly as before (nil deref guard).
func TestUsageHookNilIsSafe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(okResponse))
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL + "/v1", Model: "m", Timeout: 5 * time.Second})
	if _, err := client.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
}
