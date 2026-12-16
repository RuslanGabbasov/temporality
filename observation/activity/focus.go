package activity

import (
	"sort"
	"time"
)

// Focus Map (docs/agent-observability.md §7): ресурсы и объекты, с которыми
// работает агент. MVP (§7.2) — список активных ресурсов с историей последних
// обращений; переход к объекту/событию — по event_id операции. Полноценный
// граф зависимостей — следующий этап.

// focusHistoryLimit — история операций по одному ресурсу (§7.2 «история
// обращений»): последние обращения, старые срезаются.
const focusHistoryLimit = 10

// FocusOperation — одно обращение к ресурсу: событие журнала, операция и её
// статус (§7.2 «показ операций над объектами»).
type FocusOperation struct {
	EventID   string    `json:"event_id"`
	Type      string    `json:"type"`
	Operation string    `json:"operation,omitempty"`
	Status    string    `json:"status,omitempty"`
	At        time.Time `json:"at"`
}

// FocusTarget — ресурс фокуса: последнее состояние объекта, история
// обращений и признак изменённого (§7.2 «выделение изменённых объектов»).
type FocusTarget struct {
	Target     Target           `json:"target"`
	FirstAt    time.Time        `json:"first_at"`
	LastAt     time.Time        `json:"last_at"`
	Modified   bool             `json:"modified"`
	Operations []FocusOperation `json:"operations"`
}

// FocusMap — карта внимания запуска (§7).
type FocusMap struct {
	RunID   string        `json:"run_id"`
	Targets []FocusTarget `json:"targets"`
}

// modifyingOperations — операции, изменяющие объект (§7.2 «выделение
// изменённых»).
var modifyingOperations = map[string]bool{
	OpCreate: true,
	OpUpdate: true,
	OpDelete: true,
}

// BuildFocusMap собирает карту внимания из событий (§7): один ресурс —
// type:id, операции в хронологии (последние focusHistoryLimit), изменённые
// объекты помечаются. Чистая функция: карта воспроизводима из журнала.
func BuildFocusMap(events []Event) FocusMap {
	focus := FocusMap{Targets: []FocusTarget{}}
	byKey := map[string]*FocusTarget{}
	order := []*FocusTarget{}
	for _, event := range events {
		if event.Visibility == VisibilityDebug {
			continue
		}
		focus.RunID = event.RunID
		for _, target := range event.Targets {
			key := target.Type + ":" + target.ID
			entry := byKey[key]
			if entry == nil {
				entry = &FocusTarget{Target: target, FirstAt: event.Timestamp}
				byKey[key] = entry
				order = append(order, entry)
			}
			// Последнее состояние объекта побеждает.
			if target.Operation != "" {
				entry.Target.Operation = target.Operation
			}
			if target.Status != "" {
				entry.Target.Status = target.Status
			}
			entry.LastAt = event.Timestamp
			if modifyingOperations[target.Operation] {
				entry.Modified = true
			}
			operation := FocusOperation{
				EventID:   event.EventID,
				Type:      event.Type,
				Operation: target.Operation,
				Status:    target.Status,
				At:        event.Timestamp,
			}
			entry.Operations = append(entry.Operations, operation)
			if len(entry.Operations) > focusHistoryLimit {
				entry.Operations = entry.Operations[len(entry.Operations)-focusHistoryLimit:]
			}
		}
	}
	// Свежие обращения вперёд — «текущие объекты внимания» сверху (§7.2).
	sort.SliceStable(order, func(i, k int) bool {
		return order[i].LastAt.After(order[k].LastAt)
	})
	for _, entry := range order {
		focus.Targets = append(focus.Targets, *entry)
	}
	return focus
}
