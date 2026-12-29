package agent

// Bounded-публикация фактов (docs/uee-execution-control-fixes.md §6 best-effort):
// журнал идёт через bounded pgx pool и при деградации control plane может
// стоять минутами. Факт обязан теряться с WARN по бюджету, а не держать
// активность Temporal до её StartToClose-убийства с effect=uncertain.

import (
	"context"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
)

// blockingFactSink — Enqueue блокируется до отмены контекста: имитация
// bounded pgx pool, вставляющего в перегруженный Postgres.
type blockingFactSink struct {
	entered chan struct{}
}

func (s *blockingFactSink) Enqueue(ctx context.Context, _ observation.Event) error {
	s.entered <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func TestEmitFactBoundedByBudget(t *testing.T) {
	sink := &blockingFactSink{entered: make(chan struct{}, 1)}
	prev := factEmitBudget
	factEmitBudget = 50 * time.Millisecond
	t.Cleanup(func() { factEmitBudget = prev })

	a := &Activities{Events: sink}
	ev := execstream.OperationStarted(time.Now().UTC(), execstream.OperationContext{
		OperationID: "op-fact", Name: "files.read", RunID: "run-fact",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"},
	}, nil)

	start := time.Now()
	a.emitFact(ev)
	elapsed := time.Since(start)

	select {
	case <-sink.entered: // Enqueue реально выполнялся и блокировался
	default:
		t.Fatal("emitFact must call sink.Enqueue")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("emitFact blocked %s; the emit budget must bound journal writes", elapsed)
	}
}
