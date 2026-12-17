package activity

import (
	"encoding/json"
	"sort"
	"time"
)

// Execution Graph (docs/agent-observability.md §6): структура реальной
// работы — не визуализация Chain-of-Thought, а граф исполнения. MVP (§6.3) —
// ограниченное дерево этапов: узлы строятся из событий плана, узлов/рёбер
// протокола и артефактов; словарь типов открыт (§3.2) — новые источники
// добавляются без переписывания.

// Статусы узлов графа (§6.2).
const (
	GraphPending   = "pending"
	GraphRunning   = "running"
	GraphCompleted = "completed"
	GraphFailed    = "failed"
	GraphWarning   = "warning"
	GraphAbandoned = "abandoned"
	GraphBlocked   = "blocked"
	GraphCancelled = "cancelled"
)

// Типы узлов (§6.1).
const (
	GraphNodeRoot       = "root"
	GraphNodeStep       = "step"
	GraphNodeBranch     = "branch"
	GraphNodeAgent      = "agent"
	GraphNodeArtifact   = "artifact"
	GraphNodeValidation = "validation"
)

// GraphNode — узел графа исполнения (§6.1): этап, подзадача, агент,
// артефакт или проверка. Связи — parent_id (дерево) и edges (зависимости).
type GraphNode struct {
	ID          string     `json:"id"`
	ParentID    string     `json:"parent_id,omitempty"`
	Type        string     `json:"type"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Executor    string     `json:"executor,omitempty"`
	Edges       []string   `json:"edges,omitempty"`
	Artifacts   []string   `json:"artifacts,omitempty"`
	Result      string     `json:"result,omitempty"`
	// EventID — последнее событие узла: переход к Activity Feed (§6.3).
	EventID string `json:"event_id,omitempty"`
}

// GraphEdge — зависимость между узлами (§6.1 «Edge»).
type GraphEdge struct {
	ID   string `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind,omitempty"`
}

// ExecutionGraph — граф исполнения запуска (§6).
type ExecutionGraph struct {
	RunID string      `json:"run_id"`
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

// graphDataString — строковое поле data под одним из имён (источники
// называют поля по-разному).
func graphDataString(data json.RawMessage, keys ...string) string {
	return firstString(data, keys...)
}

// graphDataStrings — список идентификаторов в data (artifacts/artifact_ids).
func graphDataStrings(data json.RawMessage, keys ...string) []string {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	for _, key := range keys {
		if list, ok := raw[key].([]any); ok {
			out := []string{}
			for _, value := range list {
				if id, ok := value.(string); ok && id != "" {
					out = append(out, id)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return nil
}

// graphStatus — статус узла (§6.2) из статуса события и его типа.
func graphStatus(eventType, declared string) string {
	switch declared {
	case GraphPending, GraphRunning, GraphCompleted, GraphFailed, GraphWarning,
		GraphAbandoned, GraphBlocked, GraphCancelled:
		return declared
	}
	switch eventType {
	case NodeCreated:
		return GraphPending
	case NodeUpdated, EdgeCreated, EdgeRemoved:
		return GraphRunning
	case NodeCompleted:
		return GraphCompleted
	case NodeFailed:
		return GraphFailed
	case NodeCancelled:
		return GraphCancelled
	case PlanStepStarted:
		return GraphRunning
	case PlanStepCompleted:
		return GraphCompleted
	case PlanStepFailed:
		return GraphFailed
	case PlanStepSkipped:
		return GraphAbandoned
	case ArtifactValidated:
		return GraphCompleted
	}
	return GraphRunning
}

// BuildExecutionGraph собирает граф исполнения из событий (§6): чистая
// функция — граф воспроизводим из журнала, обновляется по событиям (§6.3).
func BuildExecutionGraph(events []Event) ExecutionGraph {
	graph := ExecutionGraph{RunID: "", Nodes: []GraphNode{}, Edges: []GraphEdge{}}
	nodes := map[string]*GraphNode{}
	order := []string{}
	edgeSeen := map[string]bool{}

	ensureNode := func(id string) *GraphNode {
		node := nodes[id]
		if node == nil {
			node = &GraphNode{ID: id, Type: GraphNodeStep}
			nodes[id] = node
			order = append(order, id)
		}
		return node
	}

	touch := func(node *GraphNode, at time.Time, eventID string) {
		if node.StartedAt == nil {
			started := at
			node.StartedAt = &started
		}
		node.EventID = eventID
	}

	for _, event := range events {
		if event.Visibility == VisibilityDebug {
			continue
		}
		graph.RunID = event.RunID
		data := event.Data
		switch event.Type {
		case RunStarted:
			title := graphDataString(data, "title", "name")
			if title == "" {
				title = event.RunID
			}
			root := &GraphNode{
				ID: "root", Type: GraphNodeRoot, Title: title,
				Status:   GraphRunning,
				Executor: event.AgentID,
			}
			touch(root, event.Timestamp, event.EventID)
			nodes["root"] = root
			order = append(order, "root")
		case RunCompleted, RunFailed, RunCancelled:
			if root := nodes["root"]; root != nil {
				switch event.Type {
				case RunCompleted:
					root.Status = GraphCompleted
				case RunFailed:
					root.Status = GraphFailed
				case RunCancelled:
					root.Status = GraphCancelled
				}
				at := event.Timestamp
				root.FinishedAt = &at
			}
		case NodeCreated, NodeUpdated, NodeCompleted, NodeFailed, NodeCancelled:
			id := graphDataString(data, "node_id", "id")
			if id == "" {
				continue
			}
			node := ensureNode(id)
			if parent := graphDataString(data, "parent_id", "parent"); parent != "" {
				node.ParentID = parent
			}
			if node.Type == GraphNodeStep {
				if kind := graphDataString(data, "type", "kind"); kind != "" {
					node.Type = kind
				}
			}
			if title := graphDataString(data, "title", "name", "label"); title != "" {
				node.Title = title
			}
			if description := graphDataString(data, "description", "detail"); description != "" {
				node.Description = description
			}
			if executor := graphDataString(data, "agent_id", "executor"); executor != "" {
				node.Executor = executor
			}
			if result := graphDataString(data, "result", "summary", "output"); result != "" {
				node.Result = result
			}
			if artifacts := graphDataStrings(data, "artifacts", "artifact_ids"); artifacts != nil {
				node.Artifacts = artifacts
			}
			node.Status = graphStatus(event.Type, graphDataString(data, "status"))
			touch(node, event.Timestamp, event.EventID)
			if node.Status == GraphCompleted || node.Status == GraphFailed || node.Status == GraphCancelled {
				at := event.Timestamp
				node.FinishedAt = &at
			}
		case PlanStepStarted, PlanStepCompleted, PlanStepFailed, PlanStepSkipped:
			id := stepID(event)
			node := ensureNode(id)
			if node.Type == GraphNodeStep && node.ParentID == "" {
				node.ParentID = "root"
			}
			if title := graphDataString(data, "title", "label"); title != "" {
				node.Title = title
			} else if node.Title == "" {
				node.Title = id
			}
			if executor := graphDataString(data, "agent_id"); executor != "" {
				node.Executor = executor
			}
			if result := graphDataString(data, "result", "summary", "error"); result != "" {
				node.Result = result
			}
			node.Status = graphStatus(event.Type, "")
			touch(node, event.Timestamp, event.EventID)
			if node.Status == GraphCompleted || node.Status == GraphFailed || node.Status == GraphAbandoned {
				at := event.Timestamp
				node.FinishedAt = &at
			}
		case EdgeCreated, EdgeRemoved:
			from := graphDataString(data, "from", "source")
			to := graphDataString(data, "to", "target")
			id := graphDataString(data, "edge_id", "id")
			if from == "" || to == "" {
				continue
			}
			if id == "" {
				id = from + "->" + to
			}
			if event.Type == EdgeRemoved {
				delete(edgeSeen, id)
				for i, edge := range graph.Edges {
					if edge.ID == id {
						graph.Edges = append(graph.Edges[:i], graph.Edges[i+1:]...)
						break
					}
				}
				continue
			}
			if edgeSeen[id] {
				continue
			}
			edgeSeen[id] = true
			graph.Edges = append(graph.Edges, GraphEdge{
				ID: id, From: from, To: to,
				Kind: graphDataString(data, "kind", "relation"),
			})
			if node := nodes[to]; node != nil {
				node.Edges = append(node.Edges, id)
			}
		case ArtifactCreated, ArtifactUpdated, ArtifactValidated:
			id := artifactID(event)
			if id == "" {
				continue
			}
			node := ensureNode(id)
			if node.Type == GraphNodeStep {
				node.Type = GraphNodeArtifact
			}
			if node.ParentID == "" {
				node.ParentID = "root"
			}
			if node.Title == "" {
				node.Title = id
			}
			if title := graphDataString(data, "title", "name"); title != "" {
				node.Title = title
			}
			node.Status = graphStatus(event.Type, graphDataString(data, "status"))
			touch(node, event.Timestamp, event.EventID)
		default:
			// Факты среды (docs/uee-execution-control-fixes.md §6): операция —
			// узел графа, ресурс события (файл/репозиторий/хост) — связанный
			// узел. Связи строятся только по зафиксированным событиям — без
			// додуманных зависимостей.
			graphFactIntoGraph(&graph, edgeSeen, ensureNode, touch, event)
		}
	}

	// Порядок: корень и узлы в порядке событий (устойчивый порядок журнала
	// §4.1); висячие ссылки родителя дополняются под root.
	for _, node := range nodes {
		if node.ID == "root" {
			continue
		}
		if node.ParentID == "" || nodes[node.ParentID] == nil {
			node.ParentID = "root"
		}
	}
	for _, id := range order {
		graph.Nodes = append(graph.Nodes, *nodes[id])
	}
	sort.SliceStable(graph.Edges, func(i, k int) bool {
		return graph.Edges[i].ID < graph.Edges[k].ID
	})
	return graph
}

// ---------------------------------------------------------------------------
// Факты среды в графе (docs/uee-execution-control-fixes.md §6)
// ---------------------------------------------------------------------------

// graphFactIntoGraph — узел операции и связанный ресурс из факта среды
// (file/process/git/network): связи операций (§6.1 «Graph — связи операций»)
// строятся по operation_id события. Без operation_id факт в граф не попадает:
// связь не выдумывается (§6.6).
func graphFactIntoGraph(
	graph *ExecutionGraph,
	edgeSeen map[string]bool,
	ensureNode func(string) *GraphNode,
	touch func(*GraphNode, time.Time, string),
	event Event,
) {
	if !graphIsFactFamily(event.Type) {
		return
	}
	data := event.Data
	opID := graphDataString(data, "operation_id")
	if opID == "" {
		return
	}
	node := ensureNode("op:" + opID)
	if node.Type == GraphNodeStep {
		node.Type = GraphNodeStep
	}
	if node.ParentID == "" {
		node.ParentID = "root"
	}
	if node.Title == "" {
		node.Title = graphFactTitle(data, opID)
	}
	if node.Executor == "" {
		node.Executor = event.AgentID
	}
	if status := graphFactNodeStatus(event.Type); status != "" {
		node.Status = status
		if status == GraphCompleted || status == GraphFailed || status == GraphCancelled {
			at := event.Timestamp
			node.FinishedAt = &at
		}
	} else if node.Status == "" {
		node.Status = GraphRunning
	}
	touch(node, event.Timestamp, event.EventID)

	// Ресурс события → узел с ребром от операции (файл/git — «changes»,
	// сеть — «connects»).
	var dataMap map[string]any
	_ = json.Unmarshal(data, &dataMap)
	for _, target := range factTargetsFromData(event.Type, dataMap) {
		resourceID := "res:" + target.Type + ":" + target.ID
		resource := ensureNode(resourceID)
		if resource.Type == GraphNodeStep {
			resource.Type = GraphNodeArtifact
		}
		if resource.Title == "" {
			resource.Title = target.ID
		}
		touch(resource, event.Timestamp, event.EventID)
		edgeID := node.ID + "->" + resourceID
		if edgeSeen[edgeID] {
			continue
		}
		edgeSeen[edgeID] = true
		kind := "changes"
		if familyOf(event.Type) == "network" {
			kind = "connects"
		}
		graph.Edges = append(graph.Edges, GraphEdge{ID: edgeID, From: node.ID, To: resourceID, Kind: kind})
		resource.Edges = append(resource.Edges, edgeID)
	}
}

// graphIsFactFamily — событие принадлежит фактическим семействам среды (§6).
func graphIsFactFamily(eventType string) bool {
	switch familyOf(eventType) {
	case "file", "process", "git", "network":
		return true
	}
	return false
}

// graphFactTitle — заголовок узла операции из payload факта: имя операции,
// команда, путь или хост; без данных — id операции (без выдумывания).
func graphFactTitle(data json.RawMessage, opID string) string {
	if title := firstString(data, "operation", "command", "path", "host", "repository"); title != "" {
		return title
	}
	return opID
}

// graphFactNodeStatus — статус узла операции по факту (§6.2–§6.3): жизненный
// цикл процесса двигает статус; точечные факты (read/connected) его не меняют.
func graphFactNodeStatus(eventType string) string {
	switch eventType {
	case "process.started":
		return GraphRunning
	case "process.exited":
		return GraphCompleted
	case "process.failed", "process.timeout", "process.unknown":
		return GraphFailed
	case "process.terminated":
		return GraphCancelled
	default:
		return ""
	}
}
