package activity

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Факты среды в агрегатах (docs/uee-execution-control-fixes.md §6): файлы,
// процессы и хосты попадают в Focus Map, операции — в Execution Graph.
// Достоверность (§6.6): агрегаты не додумывают данные — только факты журнала.

func factObservationEvent(eventID, eventType string, at time.Time, data map[string]any) observation.Event {
	if data == nil {
		data = map[string]any{}
	}
	data["operation_id"] = "op-1"
	data["observation_method"] = "runtime"
	data["observation_confidence"] = "confirmed"
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    eventID,
		OccurredAt: at,
		Source:     observation.Source{ID: "agent_runtime", Integration: "native", Version: "1"},
		Context:    observation.Context{Run: "run-1"},
		Type:       eventType,
		Data:       data,
	}
}

func TestNormalizeDerivesFactTargets(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	file := Normalize(factObservationEvent("e1", "file.modified", at, map[string]any{
		"path": "kernel/agent/foo.go", "change": "modified",
	}), 1)
	if len(file.Targets) != 1 {
		t.Fatalf("факт файла должен получить ресурс для Focus Map, got %+v", file.Targets)
	}
	if file.Targets[0].Type != TargetFile || file.Targets[0].ID != "kernel/agent/foo.go" {
		t.Fatalf("неверный ресурс: %+v", file.Targets[0])
	}
	if file.Targets[0].Operation != OpUpdate || file.Targets[0].Status != StatusCompleted {
		t.Fatalf("неверная операция/статус: %+v", file.Targets[0])
	}

	// События с явными targets (конструкторы фактов) проходят без дублирования.
	embedded := Normalize(factObservationEvent("e2", "process.started", at, map[string]any{
		"executable": "git",
		"targets":    []any{map[string]any{"type": "process", "id": "pid:42", "operation": "execute", "status": "running"}},
	}), 2)
	if len(embedded.Targets) != 1 || embedded.Targets[0].ID != "pid:42" {
		t.Fatalf("явные targets приоритетнее: %+v", embedded.Targets)
	}

	network := Normalize(factObservationEvent("e3", "network.denied", at, map[string]any{
		"host": "169.254.169.254", "port": 80,
	}), 3)
	if len(network.Targets) != 1 || network.Targets[0].ID != "169.254.169.254:80" {
		t.Fatalf("сетевой ресурс: %+v", network.Targets)
	}
}

func TestFocusMapIncludesFactResources(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		factObservationEvent("e1", "file.created", at, map[string]any{"path": "out/report.md"}),
		factObservationEvent("e2", "process.exited", at.Add(time.Second), map[string]any{"executable": "make"}),
		factObservationEvent("e3", "network.connection_observed", at.Add(2*time.Second), map[string]any{"host": "api.example.com", "port": 443}),
	})
	focus := BuildFocusMap(events)
	kinds := map[string]string{}
	for _, target := range focus.Targets {
		kinds[target.Target.Type] = target.Target.ID
	}
	for kind, want := range map[string]string{
		TargetFile:    "out/report.md",
		TargetProcess: "make",
		TargetService: "api.example.com:443",
	} {
		if kinds[kind] != want {
			t.Fatalf("Focus Map должен показывать %s (%q), got %+v", kind, want, focus.Targets)
		}
	}
}

func TestExecutionGraphLinksFactsToOperations(t *testing.T) {
	at := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		factObservationEvent("e1", "process.started", at, map[string]any{"command": "make build", "operation": "shell.exec"}),
		factObservationEvent("e2", "file.created", at.Add(time.Second), map[string]any{"path": "bin/app"}),
		factObservationEvent("e3", "process.exited", at.Add(2*time.Second), map[string]any{"command": "make build"}),
	})
	graph := BuildExecutionGraph(events)

	var opNode *GraphNode
	for i := range graph.Nodes {
		if graph.Nodes[i].ID == "op:op-1" {
			opNode = &graph.Nodes[i]
		}
	}
	if opNode == nil {
		t.Fatalf("операция фактов должна стать узлом графа, got %+v", graph.Nodes)
	}
	if opNode.Title != "shell.exec" {
		t.Fatalf("заголовок узла — имя операции: %+v", opNode)
	}
	if opNode.Status != GraphCompleted {
		t.Fatalf("process.exited закрывает узел операции: %+v", opNode)
	}

	linked := false
	for _, edge := range graph.Edges {
		if edge.From == "op:op-1" && edge.Kind == "changes" {
			linked = true
		}
	}
	if !linked {
		t.Fatalf("связь операции с ресурсом обязательна (§6), got %+v", graph.Edges)
	}
}

func TestSemanticCategoryOfFacts(t *testing.T) {
	cases := map[string]string{
		"file.read":       CategoryExecution,
		"git.push":        CategoryExecution,
		"git.conflict":    CategoryRecovery,
		"network.denied":  CategoryCommunication,
		"process.timeout": CategoryRecovery,
	}
	for eventType, want := range cases {
		if got := SemanticCategory(eventType); got != want {
			t.Fatalf("категория %s: want %s, got %s", eventType, want, got)
		}
	}
}

// TestNormalizeFactProvenance — provenance (§6.6) доступен из данных события:
// способ наблюдения и достоверность не теряются при нормализации.
func TestNormalizeFactProvenance(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	event := Normalize(factObservationEvent("e1", "file.modified", at, map[string]any{"path": "a.go"}), 1)
	var data map[string]any
	if err := json.Unmarshal(event.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data["observation_method"] != "runtime" || data["observation_confidence"] != "confirmed" {
		t.Fatalf("провенанс должен сохраняться в данных события (§6.6): %+v", data)
	}
}
