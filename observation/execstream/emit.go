package execstream

import (
	"context"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Sink — durable outbox событий журнала (kernel/outbox.Store). Тот же
// механизм, которым пользуются emitDesktopEvent/emitToolEvent: повторная
// доставка одного события не создаёт дубликатов (уникальность
// (source_id, event_id) в outbox и ON CONFLICT (source_id, event_id) в
// observation_events, §4.7).
type Sink interface {
	Enqueue(ctx context.Context, ev observation.Event) error
}

// Emitter — публикация Execution Events в журнал наблюдений (§19.4: второго
// хранилища истории нет).
type Emitter struct {
	sink Sink
	now  func() time.Time
}

// NewEmitter — эмиттер поверх outbox.
func NewEmitter(sink Sink) *Emitter {
	return &Emitter{sink: sink, now: time.Now}
}

// NewEmitterWithClock — эмиттер с источником времени (тесты, отстающие
// адаптеры).
func NewEmitterWithClock(sink Sink, now func() time.Time) *Emitter {
	if now == nil {
		now = time.Now
	}
	return &Emitter{sink: sink, now: now}
}

// Emit публикует событие: проекция в temporality.event/1 → Enqueue в outbox.
// Дедупликация (§4.7) — по event_id: повторная доставка того же события (тот же
// детерминированный id) опускается на уровне outbox/журнала и не доходит до
// пользовательского представления дважды.
func (e *Emitter) Emit(ctx context.Context, ev ExecutionEvent) error {
	if e == nil || e.sink == nil {
		return nil
	}
	observed, err := ev.ToObservation(e.now().UTC())
	if err != nil {
		return err
	}
	return e.sink.Enqueue(ctx, observed)
}
