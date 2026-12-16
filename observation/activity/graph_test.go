package activity

import (
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Execution Graph (docs/agent-observability.md §6): дерево этапов из
// событий плана и узлов/рёбер протокола, статусы §6.2, связи с артефактами.

func TestBuildExecutionGraphFromPlanAndNodes(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, `{"title":"Перезапуск demo-сервера"}`),
		journalEvent("evt-2", "plan.task.started", base.Add(time.Minute),
			`{"step_id":"s1","title":"Сверка гипотезы","agent_id":"agent-1"}`),
		journalEvent("evt-3", "node.created", base.Add(2*time.Minute),
			`{"node_id":"n1","parent_id":"s1","kind":"branch","name":"Параллельная проверка"}`),
		journalEvent("evt-4", "plan.task.completed", base.Add(3*time.Minute), `{"step_id":"s1","result":"гипотеза подтверждена"}`),
		journalEvent("evt-5", "node.failed", base.Add(4*time.Minute), `{"node_id":"n1","error":"тест упал"}`),
		journalEvent("evt-6", "artifact.created", base.Add(5*time.Minute), `{"artifact_id":"art-1","title":"Отчёт"}`),
	})

	graph := BuildExecutionGraph(events)

	if graph.RunID != "run-1" {
		t.Fatalf("run_id = %q", graph.RunID)
	}
	if len(graph.Nodes) != 4 {
		t.Fatalf("nodes = %+v", graph.Nodes)
	}
	root := graph.Nodes[0]
	if root.ID != "root" || root.Type != GraphNodeRoot || root.Title != "Перезапуск demo-сервера" {
		t.Fatalf("root = %+v", root)
	}
	// Порядок узлов — по событиям; шаги под root, узел n1 под шагом.
	step := graph.Nodes[1]
	if step.ID != "s1" || step.Status != GraphCompleted || step.Result != "гипотеза подтверждена" {
		t.Fatalf("step = %+v", step)
	}
	if step.Executor != "agent-1" {
		t.Fatalf("step executor = %q", step.Executor)
	}
	if step.FinishedAt == nil {
		t.Fatal("завершённый шаг несёт время окончания")
	}
	branch := graph.Nodes[2]
	if branch.ID != "n1" || branch.ParentID != "s1" || branch.Type != GraphNodeBranch || branch.Status != GraphFailed {
		t.Fatalf("branch = %+v", branch)
	}
	artifact := graph.Nodes[3]
	if artifact.ID != "art-1" || artifact.Type != GraphNodeArtifact || artifact.Title != "Отчёт" {
		t.Fatalf("artifact = %+v", artifact)
	}
}

func TestBuildExecutionGraphEdgesAndUnknownParents(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "node.created", base.Add(time.Minute), `{"node_id":"a","title":"A"}`),
		journalEvent("evt-3", "node.created", base.Add(2*time.Minute), `{"node_id":"b","title":"B","parent_id":"missing"}`),
		journalEvent("evt-4", "edge.created", base.Add(3*time.Minute), `{"edge_id":"e1","from":"a","to":"b","kind":"depends"}`),
		journalEvent("evt-5", "edge.removed", base.Add(4*time.Minute), `{"edge_id":"e1","from":"a","to":"b"}`),
	})

	graph := BuildExecutionGraph(events)

	byID := map[string]GraphNode{}
	for _, node := range graph.Nodes {
		byID[node.ID] = node
	}
	// Неизвестный родитель дополняется под root (дерево не висит).
	if byID["b"].ParentID != "root" {
		t.Fatalf("b.parent = %q, want root", byID["b"].ParentID)
	}
	// Удалённая зависимость исчезает из графа (§6.3 обновление по событиям).
	if len(graph.Edges) != 0 {
		t.Fatalf("edges = %+v, want [] после edge.removed", graph.Edges)
	}
}

func TestBuildExecutionGraphStatuses(t *testing.T) {
	cases := map[string]string{
		PlanStepStarted:   GraphRunning,
		PlanStepCompleted: GraphCompleted,
		PlanStepFailed:    GraphFailed,
		PlanStepSkipped:   GraphAbandoned,
		NodeCreated:       GraphPending,
		NodeCancelled:     GraphCancelled,
	}
	for eventType, want := range cases {
		if got := graphStatus(eventType, ""); got != want {
			t.Fatalf("graphStatus(%q) = %q, want %q", eventType, got, want)
		}
	}
	// Явно объявленный статус (в т.ч. warning/blocked §6.2) — главнее вывода.
	if got := graphStatus(PlanStepStarted, GraphWarning); got != GraphWarning {
		t.Fatalf("declared = %q, want %q", got, GraphWarning)
	}
}
