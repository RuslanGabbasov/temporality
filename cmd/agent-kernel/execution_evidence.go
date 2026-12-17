package main

// Evidence Package (docs/unified-execution-enviroment.md §12.4): пакет
// свидетельств по завершении задачи — исходное поручение, выданные полномочия,
// использованные среды, история операций, изменения файлов, Git diff/commit
// (если применимо), результаты сборки и тестирования, полученные артефакты,
// решения пользователя и результаты проверок; каждая запись несёт корреляцию
// run_id/mandate_id/operation_id/target_id (§12.4 «связать конкретное
// изменение с Run, Mandate и выполненными действиями»).
//
// Read-only дериватив поверх журнала наблюдений (execution-control-plane.md
// §4, §15.1 «Evidence Integration», §19.4) и workspace-хранилища: пакет
// строится на запросе, новых таблиц и хранилищ истории нет. Только
// зафиксированные события и строки хранилища; чего нет в источниках — честные
// no_data-секции (§2.5 «ничего не выдумывая»), каждая запись пакета ссылается
// на события через event_id.
//
// Маршруты (регистрация — RegisterExecutionEvidenceRoutes; точка подключения
// рядом с RegisterExecutionAnalyticsRoutes в desktopapi.go):
//
//	GET /v1/desktop/runs/{id}/evidence-package               — JSON-пакет
//	GET /v1/desktop/runs/{id}/evidence-package?format=markdown — markdown-отчёт
//
// Права (§2.3): только чтение — RoleReader. Владельческая проверка — как у
// collectAgentRunDetail/execution_analytics.go: владельцем рана считается актор
// run.started, ран другого пользователя отвечает 404 (не раскрывая
// существование). Видимость проектов — правило desktop-канала
// (desktopAllowedProjects): событие без project видно всем, событие с project —
// в рамках проектов principal'а.
//
// Контракт JSON-пакета (для UI):
//
//	{
//	  "run_id": "run-1",
//	  "task": "t1 | title | run_id",     // лестница: task_id → title → run_id
//	  "generated_at": "RFC3339Nano",
//	  "sections": {
//	    "assignment": {                   // исходное поручение (run.started)
//	      "known", "request", "title", "task_id", "agent_id", "run_id",
//	      "actor_id", "started_at", "event_id"
//	    },
//	    "mandates": [{                    // выданные полномочия (mandate.*)
//	      "mandate_id", "run_id", "subject", "issued_by", "user_id",
//	      "scope_kind", "scope_id", "implicit", "operations", "constraints",
//	      "status", "target_id", "workspace_id", "expires_at", "created_at",
//	      "transitions": [{"at","from","to","event_type","decision","event_id"}],
//	      "event_ids", "store_known"
//	    }],
//	    "targets": [{                     // использованные среды
//	      "target_id", "workspace_id", "name", "type", "adapter", "trust_level",
//	      "node_id", "source", "mandate_ids", "operation_count",
//	      "first_seen_at", "last_seen_at", "event_ids", "store_known"
//	    }],
//	    "operations": [OperationSummary], // история операций (operation.*/tool.*)
//	    "file_changes": [{                // изменения файлов (file.changed)
//	      "run_id", "event_id", "event_type", "at", "area", "path", "op",
//	      "bytes", "operation_id", "mandate_id", "target_id", "actor",
//	      "confidence"
//	    }],
//	    "git": {                          // Git diff и commit, если применимо
//	      "status": "ok|not_applicable|no_data",
//	      "commits": [{"hash","branch","subject","at","operation_id","event_id",
//                   "source": "event|command_output"}],
//	      "diff_summary", "operations", "notes"
//	    },
//	    "build_test": [{                  // результаты сборки и тестирования
//	      "kind": "build|test", "run_id", "operation_id", "name", "command",
//	      "status", "exit_code", "output_tail", "started_at", "finished_at",
//	      "mandate_id", "target_id", "event_ids"
//	    }],
//	    "artifacts": [{                   // полученные артефакты (хранилище)
//	      "artifact_id", "title", "kind", "status", "version", "mime_type",
//	      "size_bytes", "origin_type", "origin_user", "project_id",
//	      "relation": "created|referenced", "created_at", "event_ids"
//	    }],
//	    "user_decisions": [{              // HITL и Intervention (§6, §12.2)
//	      "kind": "hitl|intervention", "run_id", "at", "actor", "question",
//	      "response", "status", "operation_id", "request_id", "mandate_id",
//	      "target_id", "intervention_id", "intervention_type", "reason",
//	      "understanding", "plan_changes", "applied", "applied_at",
//	      "applied_evidence", "source", "event_ids"
//	    }],
//	    "verifications": [{               // результаты проверок (алерты §12)
//	      "alert_id", "rule_id", "severity", "title", "detail", "status",
//	      "basis", "confidence", "assessment", "impact", "recommended_action",
//	      "run_id", "mandate_id", "operation_id", "target_id",
//	      "first_seen_at", "last_seen_at", "resolved_at",
//	      "evidence_refs", "event_ids"
//	    }]
//	  },
//	  "correlation_index": {              // связка изменений (§12.4)
//	    "by_mandate":   {"<mandate_id>":  Links},
//	    "by_operation": {"<operation_id>": Links}
//	  },
//	  "observability": {"events_total", "truncated", "notes": []}
//	}
//
// Links: {run_id, mandate_id, operation_id, target_id, workspace_id,
// event_ids, file_changes, operations, mandates, artifacts, alerts, decisions}.
//
// Достоверность (§2.5): секция git строится по выводу git-команд в событиях
// операций (структурированные события git.* сегодня не эмитятся — это
// отражено в status и notes); «сборка/тесты» распознаются только по
// зафиксированным командам; Intervention попадает из workspace-хранилища
// (события intervention.* не эмитятся); алерты — строки workspace.Alert и
// события alert.* Alert Engine.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// Потолки сборки пакета (та же дисциплина, что у execution_analytics.go):
// превышение помечается честно, а не молча обрезается.
const (
	execEvidenceMaxRunEvents = 5000
	execEvidencePageSize     = 500
	// execEvidenceTextClip — потолок текстов в записях пакета (обзор, не архив).
	execEvidenceTextClip = 2000
	// execEvidenceGitDiffClip — потолок diff_summary.
	execEvidenceGitDiffClip = 4000
)

// ExecutionEvidenceDeps — коллабораторы маршрутов пакета свидетельств (по
// образцу ExecutionAnalyticsDeps): всё опциональное отсутствует честно — без
// журнала маршруты не монтируются (§17.5 fail-closed), без Store секции
// хранилища возвращаются пустыми с пометкой в observability.notes.
type ExecutionEvidenceDeps struct {
	// Gate — RBAC: просмотр требует RoleReader (§2.3).
	Gate *controlplane.Gate
	// Events — журнал наблюдений (execstream.EventReader; *workspace.Store).
	Events execstream.EventReader
	// Store — workspace-хранилище (мандаты, среды, артефакты, Intervention,
	// human_request, алерты); nil — пакет только из журнала.
	Store execEvidenceStore
	// Users — резолвер владельца запроса по bearer-токену и логину
	// (desktopUserResolver; *workspace.Store). nil — владельцы резолвятся
	// только по идентификатору principal'а.
	Users desktopUserResolver
	Log   *slog.Logger
	// Now — время (тесты); nil → time.Now.
	Now func() time.Time
}

// execEvidenceStore — поверхность workspace-хранилища для пакета свидетельств
// (read-only). *workspace.Store удовлетворяет ей; тесты подменяют фейками.
type execEvidenceStore interface {
	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
	GetExecutionTarget(ctx context.Context, id string) (workspace.ExecutionTarget, error)
	ListInterventions(ctx context.Context, f workspace.InterventionFilter) ([]workspace.Intervention, error)
	ListAlerts(ctx context.Context, f workspace.AlertFilter) ([]workspace.Alert, error)
	ListHumanRequestsByRun(ctx context.Context, runID string) ([]workspace.HumanRequest, error)
	ListArtifactsByRun(ctx context.Context, runID string) ([]workspace.Artifact, error)
	ArtifactsByIDs(ctx context.Context, ids []string) ([]workspace.Artifact, error)
}

var _ execEvidenceStore = (*workspace.Store)(nil)

// execEvidenceService — сборка пакета: чтение цепочки событий рана,
// владельческая проверка и read-only обращения к хранилищу.
type execEvidenceService struct {
	deps ExecutionEvidenceDeps
	log  *slog.Logger
	now  func() time.Time
}

func newExecEvidenceService(deps ExecutionEvidenceDeps) *execEvidenceService {
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	now := deps.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &execEvidenceService{deps: deps, log: log, now: now}
}

// errExecEvidenceRunNotFound — ран неизвестен или принадлежит другому
// пользователю: единый ответ 404, не раскрывающий существование (как у
// collectAgentRunDetail).
var errExecEvidenceRunNotFound = workspace.ErrNotFound

// ---------------------------------------------------------------------------
// Модель пакета (JSON-контракт — см. заголовок файла)
// ---------------------------------------------------------------------------

// execEvidencePackage — полный пакет свидетельств одного Run (§12.4).
type execEvidencePackage struct {
	RunID            string                   `json:"run_id"`
	Task             string                   `json:"task"`
	GeneratedAt      string                   `json:"generated_at"`
	Sections         execEvidenceSections     `json:"sections"`
	CorrelationIndex execEvidenceIndex        `json:"correlation_index"`
	Observability    execstream.Observability `json:"observability"`
}

// execEvidenceSections — секции пакета (§12.4). Пустой список — честное
// «нет данных»: наблюдение не выдумывает события (§2.5), причина отсутствия
// перечисляется в observability.notes.
type execEvidenceSections struct {
	Assignment    execEvidenceAssignment        `json:"assignment"`
	Mandates      []execEvidenceMandate         `json:"mandates"`
	Targets       []execEvidenceTarget          `json:"targets"`
	Operations    []execstream.OperationSummary `json:"operations"`
	FileChanges   []execEvidenceFileChange      `json:"file_changes"`
	Git           execEvidenceGit               `json:"git"`
	BuildTest     []execEvidenceBuildTest       `json:"build_test"`
	Artifacts     []execEvidenceArtifact        `json:"artifacts"`
	UserDecisions []execEvidenceUserDecision    `json:"user_decisions"`
	Verifications []execEvidenceVerification    `json:"verifications"`
}

// execEvidenceAssignment — исходное поручение (run.started.request/title,
// задание задачи).
type execEvidenceAssignment struct {
	Known     bool   `json:"known"`
	Request   string `json:"request,omitempty"`
	Title     string `json:"title,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	RunID     string `json:"run_id"`
	ActorID   string `json:"actor_id,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	EventID   string `json:"event_id,omitempty"`
}

// execEvidenceMandateTransition — переход жизненного цикла мандата (§6.3) из
// события mandate.*.
type execEvidenceMandateTransition struct {
	At        string `json:"at"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	EventType string `json:"event_type"`
	// Decision — решение по запросу (mandate.reviewed с decision=rejected).
	Decision string `json:"decision,omitempty"`
	EventID  string `json:"event_id"`
}

// execEvidenceMandate — выданное полномочие (§12.4 «выданные полномочия»):
// события mandate.* + обогащение из хранилища (subject, operations,
// constraints, статус).
type execEvidenceMandate struct {
	MandateID   string                          `json:"mandate_id"`
	RunID       string                          `json:"run_id,omitempty"`
	Subject     string                          `json:"subject,omitempty"`
	IssuedBy    string                          `json:"issued_by,omitempty"`
	UserID      string                          `json:"user_id,omitempty"`
	ScopeKind   string                          `json:"scope_kind,omitempty"`
	ScopeID     string                          `json:"scope_id,omitempty"`
	Implicit    bool                            `json:"implicit,omitempty"`
	Operations  []string                        `json:"operations,omitempty"`
	Constraints map[string]any                  `json:"constraints,omitempty"`
	Status      string                          `json:"status,omitempty"`
	TargetID    string                          `json:"target_id,omitempty"`
	WorkspaceID string                          `json:"workspace_id,omitempty"`
	ExpiresAt   string                          `json:"expires_at,omitempty"`
	CreatedAt   string                          `json:"created_at,omitempty"`
	Transitions []execEvidenceMandateTransition `json:"transitions"`
	EventIDs    []string                        `json:"event_ids"`
	// StoreKnown — false: строка хранилища недоступна, данные только из
	// событий журнала (честно, без домысливания).
	StoreKnown bool `json:"store_known"`
}

// execEvidenceTarget — использованная среда (target/workspace из корреляции
// событий и мандатов, обогащение из реестра сред).
type execEvidenceTarget struct {
	TargetID       string   `json:"target_id"`
	WorkspaceID    string   `json:"workspace_id,omitempty"`
	Name           string   `json:"name,omitempty"`
	Type           string   `json:"type,omitempty"`
	Adapter        string   `json:"adapter,omitempty"`
	TrustLevel     string   `json:"trust_level,omitempty"`
	NodeID         string   `json:"node_id,omitempty"`
	Source         string   `json:"source"`
	MandateIDs     []string `json:"mandate_ids,omitempty"`
	OperationCount int      `json:"operation_count"`
	FirstSeenAt    string   `json:"first_seen_at,omitempty"`
	LastSeenAt     string   `json:"last_seen_at,omitempty"`
	EventIDs       []string `json:"event_ids"`
	StoreKnown     bool     `json:"store_known"`
}

// execEvidenceFileChange — изменение файла (file.changed и аналогичные; §12.4
// «изменения файлов») со связкой run/mandate/operation/target.
type execEvidenceFileChange struct {
	RunID       string `json:"run_id"`
	EventID     string `json:"event_id"`
	EventType   string `json:"event_type"`
	At          string `json:"at"`
	Area        string `json:"area,omitempty"`
	Path        string `json:"path,omitempty"`
	Op          string `json:"op,omitempty"`
	Bytes       int    `json:"bytes,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	MandateID   string `json:"mandate_id,omitempty"`
	TargetID    string `json:"target_id,omitempty"`
	Actor       string `json:"actor,omitempty"`
	Confidence  string `json:"confidence,omitempty"`
}

// execEvidenceGitCommit — commit (событие git.commit_created или вывод
// git-команды).
type execEvidenceGitCommit struct {
	Hash        string `json:"hash,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Subject     string `json:"subject,omitempty"`
	At          string `json:"at,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	EventID     string `json:"event_id,omitempty"`
	// Source: event (структурированное событие git.*) | command_output
	// (извлечено из вывода git-команды в событиях операций).
	Source string `json:"source"`
}

// execEvidenceGitOperation — git-команда (или событие git.*) секции git.
type execEvidenceGitOperation struct {
	OperationID string   `json:"operation_id,omitempty"`
	Command     string   `json:"command,omitempty"`
	Kind        string   `json:"kind"`
	ExitCode    *int     `json:"exit_code,omitempty"`
	OutputTail  string   `json:"output_tail,omitempty"`
	At          string   `json:"at,omitempty"`
	MandateID   string   `json:"mandate_id,omitempty"`
	TargetID    string   `json:"target_id,omitempty"`
	EventIDs    []string `json:"event_ids"`
}

// execEvidenceGit — Git diff и commit, если применимо (§12.4).
//
// status:
//
//	ok            — commit и/или diff_summary извлечены;
//	not_applicable — git-активность не зафиксирована, наблюдение достаточно
//	                 (команды операций записаны или операций нет вовсе);
//	no_data       — git-активность зафиксирована, но commit/diff извлечь не
//	                 удалось, либо команды в событиях не записаны (§2.5).
type execEvidenceGit struct {
	Status      string                     `json:"status"`
	Commits     []execEvidenceGitCommit    `json:"commits"`
	DiffSummary string                     `json:"diff_summary,omitempty"`
	Operations  []execEvidenceGitOperation `json:"operations"`
	Notes       []string                   `json:"notes,omitempty"`
}

// execEvidenceBuildTest — результат сборки/тестирования (команда операции,
// exit code, хвост вывода).
type execEvidenceBuildTest struct {
	Kind        string   `json:"kind"`
	RunID       string   `json:"run_id"`
	OperationID string   `json:"operation_id"`
	Name        string   `json:"name,omitempty"`
	Command     string   `json:"command,omitempty"`
	Status      string   `json:"status"`
	ExitCode    *int     `json:"exit_code,omitempty"`
	OutputTail  string   `json:"output_tail,omitempty"`
	StartedAt   string   `json:"started_at,omitempty"`
	FinishedAt  string   `json:"finished_at,omitempty"`
	MandateID   string   `json:"mandate_id,omitempty"`
	TargetID    string   `json:"target_id,omitempty"`
	EventIDs    []string `json:"event_ids"`
}

// execEvidenceArtifact — полученный артефакт из workspace-хранилища.
type execEvidenceArtifact struct {
	ArtifactID string `json:"artifact_id"`
	RunID      string `json:"run_id,omitempty"`
	Title      string `json:"title,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Status     string `json:"status,omitempty"`
	Version    int    `json:"version,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	OriginType string `json:"origin_type,omitempty"`
	OriginUser string `json:"origin_user,omitempty"`
	ProjectID  string `json:"project_id,omitempty"`
	// Relation: created (origin_run = ран) | referenced (ссылка события).
	Relation  string   `json:"relation"`
	CreatedAt string   `json:"created_at,omitempty"`
	EventIDs  []string `json:"event_ids"`
}

// execEvidenceUserDecision — решение пользователя: HITL (human_request и его
// ответы) или Intervention (с фактическим применением).
type execEvidenceUserDecision struct {
	Kind             string `json:"kind"`
	RunID            string `json:"run_id"`
	At               string `json:"at,omitempty"`
	Actor            string `json:"actor,omitempty"`
	Question         string `json:"question,omitempty"`
	Response         string `json:"response,omitempty"`
	Status           string `json:"status,omitempty"`
	OperationID      string `json:"operation_id,omitempty"`
	RequestID        string `json:"request_id,omitempty"`
	MandateID        string `json:"mandate_id,omitempty"`
	TargetID         string `json:"target_id,omitempty"`
	InterventionID   string `json:"intervention_id,omitempty"`
	InterventionType string `json:"intervention_type,omitempty"`
	Reason           string `json:"reason,omitempty"`
	Understanding    string `json:"understanding,omitempty"`
	PlanChanges      string `json:"plan_changes,omitempty"`
	Applied          bool   `json:"applied,omitempty"`
	AppliedAt        string `json:"applied_at,omitempty"`
	AppliedEvidence  string `json:"applied_evidence,omitempty"`
	// Source: events | human_request | events+human_request | intervention.
	Source   string   `json:"source"`
	EventIDs []string `json:"event_ids"`
}

// execEvidenceVerification — результат проверки (алерт Alert Engine §12).
type execEvidenceVerification struct {
	AlertID           string   `json:"alert_id"`
	RuleID            string   `json:"rule_id,omitempty"`
	Severity          string   `json:"severity,omitempty"`
	Title             string   `json:"title,omitempty"`
	Detail            string   `json:"detail,omitempty"`
	Status            string   `json:"status,omitempty"`
	Basis             string   `json:"basis,omitempty"`
	Confidence        float64  `json:"confidence,omitempty"`
	Assessment        string   `json:"assessment,omitempty"`
	Impact            string   `json:"impact,omitempty"`
	RecommendedAction string   `json:"recommended_action,omitempty"`
	RunID             string   `json:"run_id"`
	MandateID         string   `json:"mandate_id,omitempty"`
	OperationID       string   `json:"operation_id,omitempty"`
	TargetID          string   `json:"target_id,omitempty"`
	FirstSeenAt       string   `json:"first_seen_at,omitempty"`
	LastSeenAt        string   `json:"last_seen_at,omitempty"`
	ResolvedAt        string   `json:"resolved_at,omitempty"`
	EvidenceRefs      []string `json:"evidence_refs,omitempty"`
	EventIDs          []string `json:"event_ids"`
}

// execEvidenceLinks — связки одного мандата/операции (§12.4 «связать
// конкретное изменение с Run, Mandate и выполненными действиями»).
type execEvidenceLinks struct {
	RunID       string   `json:"run_id"`
	MandateID   string   `json:"mandate_id,omitempty"`
	OperationID string   `json:"operation_id,omitempty"`
	TargetID    string   `json:"target_id,omitempty"`
	WorkspaceID string   `json:"workspace_id,omitempty"`
	EventIDs    []string `json:"event_ids"`
	FileChanges []string `json:"file_changes,omitempty"`
	Operations  []string `json:"operations,omitempty"`
	Mandates    []string `json:"mandates,omitempty"`
	Artifacts   []string `json:"artifacts,omitempty"`
	Alerts      []string `json:"alerts,omitempty"`
	Decisions   []string `json:"decisions,omitempty"`
}

// execEvidenceIndex — индекс связки изменений по мандатам и операциям.
type execEvidenceIndex struct {
	ByMandate   map[string]execEvidenceLinks `json:"by_mandate"`
	ByOperation map[string]execEvidenceLinks `json:"by_operation"`
}

// ---------------------------------------------------------------------------
// HTTP-поверхность
// ---------------------------------------------------------------------------

// RegisterExecutionEvidenceRoutes монтирует пакет свидетельств (§12.4).
// Точка подключения — registerDesktopRoutesWith (desktopapi.go):
//
//	RegisterExecutionEvidenceRoutes(mux, ExecutionEvidenceDeps{
//		Gate: gate, Events: store, Store: store, Users: store, Log: log,
//	})
//
// Без Gate/Events маршруты не монтируются (fail-closed, §17.5).
func RegisterExecutionEvidenceRoutes(mux *http.ServeMux, deps ExecutionEvidenceDeps) {
	if deps.Gate == nil || deps.Events == nil {
		return
	}
	svc := newExecEvidenceService(deps)
	gate := deps.Gate

	mux.HandleFunc("GET /v1/desktop/runs/{id}/evidence-package", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewRun) {
			return
		}
		if requestUserID(req) == "" {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		runID := strings.TrimSpace(req.PathValue("id"))
		events, truncated, err := svc.loadRunEvents(req, runID)
		if err != nil {
			if errors.Is(err, errExecEvidenceRunNotFound) {
				writeError(w, http.StatusNotFound, errExecEvidenceRunNotFound)
				return
			}
			svc.log.Warn("execution evidence: run events load failed", "run", runID, "err", err)
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		format := strings.TrimSpace(req.URL.Query().Get("format"))
		switch format {
		case "", "json":
		case "markdown":
		default:
			writeError(w, http.StatusBadRequest, &desktopAPIError{
				Code: "invalid_format", Message: `format must be "json" or "markdown"`,
			})
			return
		}
		pkg := svc.buildPackage(req.Context(), runID, events, truncated)
		// §5.5: экспорт не обходит право — секции пакета фильтруются до
		// форматирования: диффы — View Changes, вывод операций — View Sensitive
		// Output, детали мандатов — View Mandates.
		perms := execEvidenceRequestPermissions(req, gate)
		pkg = execEvidenceApplyPermissions(pkg, perms)
		execEvidenceAuditView(req.Context(), req, svc, runID, pkg, format, perms)
		if format == "markdown" {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, execEvidenceMarkdown(pkg))
			return
		}
		writeJSON(w, http.StatusOK, pkg)
	})
}

// execEvidencePermissions — права читателя пакета свидетельств (§5.1).
type execEvidencePermissions struct {
	Mandates  bool
	Changes   bool
	Sensitive bool
}

// execEvidenceRequestPermissions — фактические права запроса; выключенный
// gate (anonymous admin) видит всё, как и остальные маршруты.
func execEvidenceRequestPermissions(req *http.Request, gate *controlplane.Gate) execEvidencePermissions {
	return execEvidencePermissions{
		Mandates:  requestHasPermission(req, gate, PermViewMandates),
		Changes:   requestHasPermission(req, gate, PermViewChanges),
		Sensitive: requestHasPermission(req, gate, PermViewSensitiveOutput),
	}
}

// execEvidenceApplyPermissions — разделение «наличие события / факт события /
// чтение содержимого» (§5.4) внутри пакета: без View Changes пакет не отдаёт
// файловые изменения и diff, без View Sensitive Output — вывод операций и
// хвосты команд, без View Mandates — детали мандатов. Маскирование секретов —
// до передачи клиенту в любом случае.
func execEvidenceApplyPermissions(pkg execEvidencePackage, perms execEvidencePermissions) execEvidencePackage {
	if !perms.Mandates {
		pkg.Sections.Mandates = nil
	}
	if !perms.Changes {
		pkg.Sections.FileChanges = nil
		pkg.Sections.Git.DiffSummary = ""
	}
	for i := range pkg.Sections.Operations {
		pkg.Sections.Operations[i].Error = redactSensitiveText(pkg.Sections.Operations[i].Error)
		pkg.Sections.Operations[i].Output = redactSensitiveText(pkg.Sections.Operations[i].Output)
		if !perms.Sensitive {
			pkg.Sections.Operations[i].Output = ""
		}
	}
	for i := range pkg.Sections.BuildTest {
		pkg.Sections.BuildTest[i].OutputTail = redactSensitiveText(pkg.Sections.BuildTest[i].OutputTail)
		if !perms.Sensitive {
			pkg.Sections.BuildTest[i].OutputTail = ""
		}
	}
	for i := range pkg.Sections.Git.Operations {
		pkg.Sections.Git.Operations[i].OutputTail = redactSensitiveText(pkg.Sections.Git.Operations[i].OutputTail)
		if !perms.Sensitive {
			pkg.Sections.Git.Operations[i].OutputTail = ""
		}
	}
	pkg.Sections.Git.DiffSummary = redactSensitiveText(pkg.Sections.Git.DiffSummary)
	return pkg
}

// execEvidenceAuditView — аудит фактического чтения пакета (§5.3):
// execution_evidence.viewed на каждый отвёрнутый пакет (открытие/экспорт),
// плюс file_diff.viewed / operation_output.viewed / mandate_details.viewed —
// только когда соответствующее содержимое действительно отдано.
func execEvidenceAuditView(ctx context.Context, req *http.Request, svc *execEvidenceService, runID string, pkg execEvidencePackage, format string, perms execEvidencePermissions) {
	recorder := execEvidenceAuditor(svc.deps)
	readType := sensitiveReadType(req)
	if format == "markdown" {
		readType = workspace.AccessReadExport
	}
	auditSensitiveView(ctx, recorder, req, workspace.AuditExecutionEvidenceViewed, workspace.SensitiveViewAccess{
		DataType: "evidence", EntityKind: "run", EntityID: runID, RunID: runID, ReadType: readType,
	}, sensitiveFingerprint("evidence", runID, format))
	if perms.Mandates {
		for _, mandate := range pkg.Sections.Mandates {
			if !execEvidenceMandateLimited(mandate) {
				continue
			}
			auditSensitiveView(ctx, recorder, req, workspace.AuditMandateDetailsViewed, workspace.SensitiveViewAccess{
				DataType: "mandate_details", EntityKind: "mandate", EntityID: mandate.MandateID,
				RunID: runID, TargetID: mandate.TargetID, ReadType: readType,
			}, sensitiveFingerprint("evidence-mandate", runID, mandate.MandateID))
		}
	}
	if perms.Changes && (len(pkg.Sections.FileChanges) > 0 || pkg.Sections.Git.DiffSummary != "") {
		auditSensitiveView(ctx, recorder, req, workspace.AuditFileDiffViewed, workspace.SensitiveViewAccess{
			DataType: "file_diff", EntityKind: "run", EntityID: runID, RunID: runID, ReadType: readType,
		}, sensitiveFingerprint("evidence-diff", runID, fmt.Sprint(len(pkg.Sections.FileChanges)), pkg.Sections.Git.DiffSummary))
	}
	if perms.Sensitive {
		parts := []string{}
		for _, op := range pkg.Sections.Operations {
			if op.Output != "" {
				parts = append(parts, op.OperationID, op.Output)
			}
		}
		for _, build := range pkg.Sections.BuildTest {
			if build.OutputTail != "" {
				parts = append(parts, build.OperationID, build.OutputTail)
			}
		}
		for _, op := range pkg.Sections.Git.Operations {
			if op.OutputTail != "" {
				parts = append(parts, op.OperationID, op.OutputTail)
			}
		}
		if len(parts) > 0 {
			auditSensitiveView(ctx, recorder, req, workspace.AuditOperationOutputViewed, workspace.SensitiveViewAccess{
				DataType: "operation_output", EntityKind: "run", EntityID: runID, RunID: runID, ReadType: readType,
			}, sensitiveFingerprint(parts...))
		}
	}
}

// execEvidenceMandateLimited — мандат ограниченной области доступа (§5.3):
// его детали (лимиты/ограничения) читаются под аудитом.
func execEvidenceMandateLimited(m execEvidenceMandate) bool {
	return m.ScopeKind != "" || m.ScopeID != "" || len(m.Constraints) > 0
}

// execEvidenceAuditor — носитель аудита пакета: хранилище в проде —
// *workspace.Store (RecordAccessAudit); в тестах может отсутствовать.
func execEvidenceAuditor(deps ExecutionEvidenceDeps) any {
	if auditor, ok := any(deps.Store).(accessAuditor); ok {
		return auditor
	}
	if auditor, ok := any(deps.Events).(accessAuditor); ok {
		return auditor
	}
	return nil
}

// loadRunEvents — цепочка событий рана и владельческая проверка (как у
// execution_analytics.go): владельцем считается актор run.started; ран без
// run.started или чужой ран — errExecEvidenceRunNotFound (404, не раскрывая
// существование). Второй результат — признак усечения потолком событий.
func (s *execEvidenceService) loadRunEvents(req *http.Request, runID string) ([]execstream.ExecutionEvent, bool, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, false, errExecEvidenceRunNotFound
	}
	query := execstream.Query{RunID: runID}
	// Видимость — правило desktop-канала событий: событие без project видно
	// всем, событие с project — только в рамках проектов principal'а.
	if allowed, all := desktopAllowedProjects(req); !all {
		query.AllowedProjects = allowed
	}
	events, truncated, err := execEvidenceReadRun(req.Context(), s.deps.Events, query)
	if err != nil {
		return nil, truncated, err
	}
	started := -1
	for i, ev := range events {
		if ev.EventType == execstream.TypeRunStarted {
			started = i
			break
		}
	}
	if started < 0 {
		return nil, truncated, errExecEvidenceRunNotFound
	}
	owners := execEvidenceRunActors(req, s.deps.Users)
	owner := events[started].Actor.ID
	for _, candidate := range owners {
		if candidate != "" && candidate == owner {
			return events, truncated, nil
		}
	}
	return nil, truncated, errExecEvidenceRunNotFound
}

// execEvidenceReadRun — курсорное чтение цепочки событий рана с потолком.
func execEvidenceReadRun(ctx context.Context, reader execstream.EventReader, query execstream.Query) ([]execstream.ExecutionEvent, bool, error) {
	events := []execstream.ExecutionEvent{}
	cursor := ""
	truncated := false
	for {
		page := query
		page.Cursor = cursor
		page.Limit = execEvidencePageSize
		result, err := execstream.List(ctx, reader, page)
		if err != nil {
			return nil, truncated, err
		}
		events = append(events, result.Events...)
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
		if len(events) >= execEvidenceMaxRunEvents {
			truncated = true
			break
		}
	}
	if len(events) > execEvidenceMaxRunEvents {
		events = events[:execEvidenceMaxRunEvents]
		truncated = true
	}
	return events, truncated, nil
}

// execEvidenceRunActors — кандидаты владельца ранов для токена запроса (та же
// лестница, что у desktopRunActors/execAnalyticsRunActors: principal, затем
// пользователь БД по bearer-токену и по логину).
func execEvidenceRunActors(req *http.Request, users desktopUserResolver) []string {
	owners := []string{}
	seen := map[string]bool{}
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		owners = append(owners, id)
	}
	principalID := requestUserID(req)
	add(principalID)
	if users != nil {
		if token, _ := controlplane.BearerToken(req); token != "" {
			if user, err := users.GetUserByToken(req.Context(), token); err == nil {
				add(user.ID)
			}
		}
		if principalID != "" {
			if user, err := users.GetUserByLogin(req.Context(), principalID); err == nil {
				add(user.ID)
			}
		}
	}
	return owners
}

// ---------------------------------------------------------------------------
// Сборка пакета
// ---------------------------------------------------------------------------

// buildPackage собирает пакет свидетельств по цепочке событий рана и
// workspace-хранилищу (read-only).
func (s *execEvidenceService) buildPackage(ctx context.Context, runID string, events []execstream.ExecutionEvent, truncated bool) execEvidencePackage {
	assignment := execEvidenceAssignmentOf(runID, events)
	mandates := execEvidenceMandateSection(ctx, s.deps.Store, events, runID)
	operations := execstream.BuildOperationReport(events).Operations
	if operations == nil {
		operations = []execstream.OperationSummary{}
	}
	targets := execEvidenceTargetSection(ctx, s.deps.Store, events, mandates, operations)
	fileChanges := execEvidenceFileChangeSection(runID, events, operations)
	git := execEvidenceGitSection(events, operations)
	buildTest, commandsMissing := execEvidenceBuildTestSection(runID, operations)
	artifacts := execEvidenceArtifactSection(ctx, s.deps.Store, events, runID)
	decisions := execEvidenceUserDecisionSection(ctx, s.deps.Store, events, runID)
	verifications := execEvidenceVerificationSection(ctx, s.deps.Store, events, runID)

	pkg := execEvidencePackage{
		RunID:       runID,
		Task:        execEvidenceTaskOf(runID, assignment),
		GeneratedAt: s.now().Format(time.RFC3339Nano),
		Sections: execEvidenceSections{
			Assignment:    assignment,
			Mandates:      mandates,
			Targets:       targets,
			Operations:    operations,
			FileChanges:   fileChanges,
			Git:           git,
			BuildTest:     buildTest,
			Artifacts:     artifacts,
			UserDecisions: decisions,
			Verifications: verifications,
		},
		CorrelationIndex: execEvidenceIndexSection(events, mandates, operations, fileChanges, artifacts, decisions, verifications),
	}
	pkg.Observability = execEvidenceObservability(len(events), truncated, s.deps.Store == nil,
		assignment, mandates, targets, operations, fileChanges, git, buildTest,
		artifacts, decisions, verifications, commandsMissing)
	return pkg
}

// execEvidenceTaskOf — «задача» пакета: лестница task_id → title → run_id.
func execEvidenceTaskOf(runID string, assignment execEvidenceAssignment) string {
	if assignment.TaskID != "" {
		return assignment.TaskID
	}
	if assignment.Title != "" {
		return assignment.Title
	}
	return runID
}

// execEvidenceAssignmentOf — исходное поручение из run.started.
func execEvidenceAssignmentOf(runID string, events []execstream.ExecutionEvent) execEvidenceAssignment {
	out := execEvidenceAssignment{RunID: runID}
	for _, ev := range events {
		if ev.EventType != execstream.TypeRunStarted {
			continue
		}
		out.Known = true
		out.Request = execEvidenceClip(execEvidenceString(ev.Payload, "request"), execEvidenceTextClip)
		out.Title = execEvidenceString(ev.Payload, "title")
		out.TaskID = execEvidenceString(ev.Payload, "task_id")
		out.AgentID = execEvidenceString(ev.Payload, "agent_id")
		out.ActorID = ev.Actor.ID
		out.StartedAt = execEvidenceAt(ev.Timestamp)
		out.EventID = ev.EventID
		break
	}
	return out
}

// execEvidenceMandateSection — выданные полномочия: mandate.* события +
// мандаты, упомянутые в корреляции событий/операций, + обогащение
// хранилищем (subject/operations/constraints/статус).
func execEvidenceMandateSection(ctx context.Context, store execEvidenceStore, events []execstream.ExecutionEvent, runID string) []execEvidenceMandate {
	byID := map[string]*execEvidenceMandate{}
	order := []string{}
	add := func(id string) *execEvidenceMandate {
		if m, ok := byID[id]; ok {
			return m
		}
		m := &execEvidenceMandate{
			MandateID: id, RunID: runID,
			Transitions: []execEvidenceMandateTransition{},
			EventIDs:    []string{},
		}
		byID[id] = m
		order = append(order, id)
		return m
	}
	for _, ev := range events {
		family := execstream.FamilyOf(ev.EventType)
		id := ev.Correlation.MandateID
		if id == "" && family == execstream.FamilyMandate {
			id = execEvidenceEventEntity(ev.EventID, ev.EventType)
		}
		if id == "" {
			continue
		}
		m := add(id)
		if family != execstream.FamilyMandate {
			continue
		}
		m.EventIDs = execEvidenceAppend(m.EventIDs, ev.EventID)
		if v := execEvidenceString(ev.Payload, "issued_by"); v != "" {
			m.IssuedBy = v
		}
		if v := execEvidenceString(ev.Payload, "scope_kind"); v != "" {
			m.ScopeKind = v
		}
		if v := execEvidenceString(ev.Payload, "scope_id"); v != "" {
			m.ScopeID = v
		}
		if execEvidenceBool(ev.Payload, "implicit") {
			m.Implicit = true
		}
		if ev.Correlation.TargetID != "" {
			m.TargetID = ev.Correlation.TargetID
		}
		if ev.Correlation.WorkspaceID != "" {
			m.WorkspaceID = ev.Correlation.WorkspaceID
		}
		m.Transitions = append(m.Transitions, execEvidenceMandateTransition{
			At:        execEvidenceAt(ev.Timestamp),
			From:      execEvidenceString(ev.Payload, "from"),
			To:        execEvidenceString(ev.Payload, "to"),
			EventType: ev.EventType,
			Decision:  execEvidenceString(ev.Payload, "decision"),
			EventID:   ev.EventID,
		})
		if to := execEvidenceString(ev.Payload, "to"); to != "" {
			m.Status = to
		}
	}
	// Обогащение хранилищем (§12.4: subject, operations, constraints).
	if store != nil {
		for _, id := range order {
			m := byID[id]
			stored, err := store.GetMandate(ctx, id)
			if err != nil {
				continue
			}
			m.StoreKnown = true
			m.Subject = stored.Subject
			m.UserID = stored.UserID
			m.Status = firstNonEmptyText(stored.Status, m.Status)
			if m.ScopeKind == "" {
				m.ScopeKind = stored.ScopeKind
			}
			if m.ScopeID == "" {
				m.ScopeID = stored.ScopeID
			}
			if m.IssuedBy == "" {
				m.IssuedBy = stored.IssuedBy
			}
			if m.TargetID == "" {
				m.TargetID = stored.TargetID
			}
			if m.WorkspaceID == "" {
				m.WorkspaceID = stored.WorkspaceID
			}
			if stored.ExpiresAt != nil {
				m.ExpiresAt = execEvidenceAt(*stored.ExpiresAt)
			}
			if !stored.CreatedAt.IsZero() {
				m.CreatedAt = execEvidenceAt(stored.CreatedAt)
			}
			m.Operations, m.Constraints, m.Implicit = execEvidenceMandateLimits(stored.Limits, m.Implicit)
		}
	}
	out := make([]execEvidenceMandate, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out
}

// execEvidenceMandateLimits разбирает Limits мандата на заявленные операции
// (§6.2 «operations») и ограничения («constraints»); implicit — признак
// мандата-зонтика.
func execEvidenceMandateLimits(limits map[string]any, implicit bool) ([]string, map[string]any, bool) {
	if len(limits) == 0 {
		return nil, nil, implicit
	}
	operations := execEvidenceStrings(limits, "operations")
	constraints := map[string]any{}
	for key, value := range limits {
		switch key {
		case "operations", "implicit":
			continue
		}
		constraints[key] = value
	}
	if execEvidenceBool(limits, "implicit") {
		implicit = true
	}
	if len(constraints) == 0 {
		constraints = nil
	}
	return operations, constraints, implicit
}

// execEvidenceTargetSection — использованные среды: target_id/workspace_id из
// корреляции событий и мандатов, обогащение из реестра сред.
func execEvidenceTargetSection(ctx context.Context, store execEvidenceStore, events []execstream.ExecutionEvent, mandates []execEvidenceMandate, operations []execstream.OperationSummary) []execEvidenceTarget {
	byID := map[string]*execEvidenceTarget{}
	order := []string{}
	add := func(id string) *execEvidenceTarget {
		if t, ok := byID[id]; ok {
			return t
		}
		t := &execEvidenceTarget{TargetID: id, EventIDs: []string{}, MandateIDs: []string{}}
		byID[id] = t
		order = append(order, id)
		return t
	}
	source := func(t *execEvidenceTarget, name string) {
		for _, existing := range strings.Split(t.Source, "+") {
			if existing == name {
				return
			}
		}
		if t.Source == "" {
			t.Source = name
		} else {
			t.Source += "+" + name
		}
	}
	for _, ev := range events {
		if ev.Correlation.TargetID == "" {
			continue
		}
		t := add(ev.Correlation.TargetID)
		source(t, "events")
		t.EventIDs = execEvidenceAppend(t.EventIDs, ev.EventID)
		if t.WorkspaceID == "" {
			t.WorkspaceID = ev.Correlation.WorkspaceID
		}
		at := execEvidenceAt(ev.Timestamp)
		if t.FirstSeenAt == "" {
			t.FirstSeenAt = at
		}
		t.LastSeenAt = at
	}
	for _, m := range mandates {
		if m.TargetID == "" {
			continue
		}
		t := add(m.TargetID)
		source(t, "mandate")
		t.MandateIDs = execEvidenceAppend(t.MandateIDs, m.MandateID)
		if t.WorkspaceID == "" {
			t.WorkspaceID = m.WorkspaceID
		}
	}
	for _, op := range operations {
		if op.TargetID == "" {
			continue
		}
		t := add(op.TargetID)
		source(t, "operations")
		t.OperationCount++
	}
	if store != nil {
		for _, id := range order {
			stored, err := store.GetExecutionTarget(ctx, id)
			if err != nil {
				continue
			}
			t := byID[id]
			t.StoreKnown = true
			t.Name = stored.Name
			t.Type = stored.Type
			t.Adapter = stored.Adapter
			t.TrustLevel = stored.TrustLevel
			t.NodeID = stored.NodeID
		}
	}
	out := make([]execEvidenceTarget, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out
}

// execEvidenceFileChangeSection — изменения файлов: события file.changed
// (kernel/agent и storage API — реально эмитятся) и file.created/modified/
// deleted/renamed словаря ECP (сегодня не эмитятся, но читаются, если
// появятся). Прямой mandate_id/target_id берётся из корреляции события;
// недостающие связки заполняются из цепочки операции (§12.4).
func execEvidenceFileChangeSection(runID string, events []execstream.ExecutionEvent, operations []execstream.OperationSummary) []execEvidenceFileChange {
	operationBy := map[string]execstream.OperationSummary{}
	for _, op := range operations {
		operationBy[op.OperationID] = op
	}
	out := []execEvidenceFileChange{}
	for _, ev := range events {
		if !execEvidenceIsFileChange(ev.EventType) {
			continue
		}
		change := execEvidenceFileChange{
			RunID:       runID,
			EventID:     ev.EventID,
			EventType:   ev.EventType,
			At:          execEvidenceAt(ev.Timestamp),
			Area:        execEvidenceString(ev.Payload, "area"),
			Path:        firstNonEmptyText(execEvidenceString(ev.Payload, "path"), execEvidenceString(ev.Payload, "file")),
			Op:          execEvidenceFileOp(ev),
			Bytes:       execEvidenceInt(ev.Payload, "bytes"),
			OperationID: execEvidenceEventOperationID(ev),
			MandateID:   ev.Correlation.MandateID,
			TargetID:    ev.Correlation.TargetID,
			Actor:       ev.Actor.ID,
			Confidence:  ev.Observation.Confidence,
		}
		if op, ok := operationBy[change.OperationID]; ok {
			change.MandateID = firstNonEmptyText(change.MandateID, op.MandateID)
			change.TargetID = firstNonEmptyText(change.TargetID, op.TargetID)
		}
		out = append(out, change)
	}
	return out
}

// execEvidenceIsFileChange — событие фиксирует изменение файла.
func execEvidenceIsFileChange(eventType string) bool {
	switch eventType {
	case "file.changed", execstream.TypeFileCreated, execstream.TypeFileModified,
		execstream.TypeFileDeleted, execstream.TypeFileRenamed:
		return true
	}
	return false
}

// execEvidenceFileOp — операция изменения: payload.op либо производная из
// типа события.
func execEvidenceFileOp(ev execstream.ExecutionEvent) string {
	if op := execEvidenceString(ev.Payload, "op"); op != "" {
		return op
	}
	switch ev.EventType {
	case execstream.TypeFileCreated:
		return "create"
	case execstream.TypeFileModified:
		return "modify"
	case execstream.TypeFileDeleted:
		return "delete"
	case execstream.TypeFileRenamed:
		return "rename"
	}
	return "change"
}

// execEvidenceGitSection — Git diff и commit, если применимо (§12.4):
// структурированные события git.* (если эмитятся) и вывод git-команд в
// цепочках операций. Ничего не выдумывается: извлечённое помечается
// source=command_output (§2.5).
func execEvidenceGitSection(events []execstream.ExecutionEvent, operations []execstream.OperationSummary) execEvidenceGit {
	git := execEvidenceGit{Commits: []execEvidenceGitCommit{}, Operations: []execEvidenceGitOperation{}}
	gitEvents := 0
	for _, ev := range events {
		if execstream.FamilyOf(ev.EventType) != execstream.FamilyGit {
			continue
		}
		gitEvents++
		switch ev.EventType {
		case execstream.TypeGitCommitCreated:
			git.Commits = append(git.Commits, execEvidenceGitCommit{
				Hash:        firstNonEmptyText(execEvidenceString(ev.Payload, "hash"), execEvidenceString(ev.Payload, "sha")),
				Branch:      execEvidenceString(ev.Payload, "branch"),
				Subject:     firstNonEmptyText(execEvidenceString(ev.Payload, "subject"), execEvidenceString(ev.Payload, "message")),
				At:          execEvidenceAt(ev.Timestamp),
				OperationID: ev.Correlation.OperationID,
				EventID:     ev.EventID,
				Source:      "event",
			})
		case execstream.TypeGitDiffAvailable:
			if git.DiffSummary == "" {
				git.DiffSummary = execEvidenceClip(
					firstNonEmptyText(execEvidenceString(ev.Payload, "summary"),
						firstNonEmptyText(execEvidenceString(ev.Payload, "diff"), execEvidenceString(ev.Payload, "output"))),
					execEvidenceGitDiffClip)
			}
		default:
			git.Operations = append(git.Operations, execEvidenceGitOperation{
				OperationID: ev.Correlation.OperationID,
				Kind:        execEvidenceGitKindOfEvent(ev.EventType),
				At:          execEvidenceAt(ev.Timestamp),
				MandateID:   ev.Correlation.MandateID,
				TargetID:    ev.Correlation.TargetID,
				EventIDs:    []string{ev.EventID},
			})
		}
	}
	// Git-команды в цепочках операций: вывод — источник commit/diff.
	gitOps := 0
	commandsSeen := 0
	for _, op := range operations {
		command := execEvidenceCommandLine(op.Command)
		if command != "" {
			commandsSeen++
		}
		kind := execEvidenceGitKind(command)
		if kind == "" {
			continue
		}
		gitOps++
		tail := execEvidenceClipTail(op.Output, execEvidenceTextClip)
		git.Operations = append(git.Operations, execEvidenceGitOperation{
			OperationID: op.OperationID,
			Command:     execEvidenceClip(command, execEvidenceTextClip),
			Kind:        kind,
			ExitCode:    op.ExitCode,
			OutputTail:  tail,
			At:          firstNonEmptyText(op.FinishedAt, op.StartedAt),
			MandateID:   op.MandateID,
			TargetID:    op.TargetID,
			EventIDs:    op.EventIDs,
		})
		switch kind {
		case "commit":
			if commit, ok := execEvidenceParseCommitOutput(op.Output, op); ok {
				git.Commits = append(git.Commits, commit)
			}
		case "diff":
			if git.DiffSummary == "" {
				git.DiffSummary = execEvidenceClip(op.Output, execEvidenceGitDiffClip)
			}
		}
	}
	switch {
	case len(git.Commits) > 0 || git.DiffSummary != "":
		git.Status = "ok"
		if gitEvents == 0 {
			git.Notes = append(git.Notes,
				"структурированные события git.* не зафиксированы: commit/diff извлечены из вывода git-команд в событиях операций (source=command_output)")
		}
	case gitEvents > 0 || gitOps > 0:
		git.Status = "no_data"
		git.Notes = append(git.Notes,
			"git-активность зафиксирована, но commit и diff извлечь не удалось (вывод команд отсутствует или пуст)")
	case len(operations) == 0 || commandsSeen > 0:
		git.Status = "not_applicable"
	default:
		// Операции есть, но ни одна команда не записана: отсутствие событий не
		// означает отсутствия действия (§2.5).
		git.Status = "no_data"
		git.Notes = append(git.Notes,
			"команды операций в событиях не зафиксированы: применимость git определить нельзя (§2.5)")
	}
	return git
}

// execEvidenceGitKindOfEvent — тип события git.* в вид секции.
func execEvidenceGitKindOfEvent(eventType string) string {
	switch eventType {
	case execstream.TypeGitCommitCreated:
		return "commit"
	case execstream.TypeGitDiffAvailable:
		return "diff"
	case execstream.TypeGitPush:
		return "push"
	}
	return "other"
}

// execEvidenceGitCommandPattern — git-команда в командной строке операции:
// глагол обязан быть известным («git is nice» — не команда), глобальные флаги
// («git --no-pager diff») пропускаются до глагола.
var execEvidenceGitCommandPattern = regexp.MustCompile(`(^|[\s"'` + "`" + `;|&(=])git\s+(?:-[^\s]+\s+)*(commit|diff|show|push|status|log|add|checkout|branch|merge|rebase|fetch|pull|clone|stash|reset|tag|rev-parse|cherry-pick|restore|switch|init|remote|bisect|blame|worktree|submodule|config)`)

// execEvidenceGitKind — вид git-команды ("", если команда не git).
func execEvidenceGitKind(commandLine string) string {
	match := execEvidenceGitCommandPattern.FindStringSubmatch(strings.ToLower(commandLine))
	if match == nil {
		return ""
	}
	switch match[2] {
	case "commit":
		return "commit"
	case "diff", "show":
		return "diff"
	case "push":
		return "push"
	}
	return "other"
}

// execEvidenceGitCommitLine — строка результата git commit:
// «[branch hash] subject» / «[branch (root-commit) hash] subject».
var execEvidenceGitCommitLine = regexp.MustCompile(`(?m)^\[([^\]]+)\]\s*(.*)$`)

// execEvidenceGitHashPattern — короткий/полный hash в скобках результата.
var execEvidenceGitHashPattern = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

// execEvidenceParseCommitOutput извлекает commit из вывода git commit.
func execEvidenceParseCommitOutput(output string, op execstream.OperationSummary) (execEvidenceGitCommit, bool) {
	match := execEvidenceGitCommitLine.FindStringSubmatch(output)
	if match == nil {
		return execEvidenceGitCommit{}, false
	}
	inside := strings.TrimSpace(match[1])
	commit := execEvidenceGitCommit{
		Subject:     strings.TrimSpace(match[2]),
		At:          firstNonEmptyText(op.FinishedAt, op.StartedAt),
		OperationID: op.OperationID,
		Source:      "command_output",
	}
	if len(op.EventIDs) > 0 {
		commit.EventID = op.EventIDs[0]
	}
	if hash := execEvidenceGitHashPattern.FindString(inside); hash != "" {
		commit.Hash = hash
		inside = strings.TrimSpace(strings.Replace(inside, hash, "", 1))
	}
	commit.Branch = strings.TrimSpace(strings.ReplaceAll(inside, "(root-commit)", ""))
	return commit, true
}

// execEvidenceBuildTestPatterns — команды тестирования (по зафиксированной
// командной строке операции).
var execEvidenceBuildTestPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\bgo test\b`),
	regexp.MustCompile(`\b(npm|yarn|pnpm|bun)\s+(run\s+)?test[a-z0-9:_-]*\b`),
	regexp.MustCompile(`\bcargo test\b`),
	regexp.MustCompile(`\b(pytest|py\.test|unittest|nose2|nosetests)\b`),
	regexp.MustCompile(`\b(jest|vitest|mocha|karma|cypress|playwright|rspec|phpunit|ginkgo)\b`),
	regexp.MustCompile(`\bpython\s+-m\s+(unittest|pytest)\b`),
	regexp.MustCompile(`\bmvn\b[^\n|;&]*\btest\b`),
	regexp.MustCompile(`\b(gradle|gradlew)\b[^\n|;&]*\b(test|check)\b`),
	regexp.MustCompile(`\bmake\s+(test|check)\b`),
	regexp.MustCompile(`\bdotnet test\b`),
}

// execEvidenceBuildPatterns — команды сборки.
var execEvidenceBuildPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\bgo build\b`),
	regexp.MustCompile(`\bgo vet\b`),
	regexp.MustCompile(`\btsc\b`),
	regexp.MustCompile(`\b(npm|yarn|pnpm|bun)\s+(run\s+)?build[a-z0-9:_-]*\b`),
	regexp.MustCompile(`\bcargo (build|check)\b`),
	regexp.MustCompile(`\bmake\b`),
	regexp.MustCompile(`\bmvn\b[^\n|;&]*\b(compile|package|install|verify)\b`),
	regexp.MustCompile(`\b(gradle|gradlew)\b[^\n|;&]*\b(build|assemble|compile)\b`),
	regexp.MustCompile(`\bdotnet build\b`),
	regexp.MustCompile(`\bdocker build\b`),
	regexp.MustCompile(`\b(webpack|vite|rollup|esbuild|parcel)\b`),
	regexp.MustCompile(`\b(gcc|g\+\+|clang|clang\+\+|cmake)\b`),
}

// execEvidenceBuildTestSection — результаты сборки и тестирования: операции с
// распознанными build/test командами. Второй результат — число операций без
// зафиксированной команды (честная пометка неполноты классификации).
func execEvidenceBuildTestSection(runID string, operations []execstream.OperationSummary) ([]execEvidenceBuildTest, int) {
	out := []execEvidenceBuildTest{}
	commandsMissing := 0
	for _, op := range operations {
		command := execEvidenceCommandLine(op.Command)
		if command == "" {
			commandsMissing++
			continue
		}
		kind := ""
		if execEvidenceMatches(execEvidenceBuildTestPatterns, command) {
			kind = "test"
		} else if execEvidenceMatches(execEvidenceBuildPatterns, command) {
			kind = "build"
		}
		if kind == "" {
			continue
		}
		out = append(out, execEvidenceBuildTest{
			Kind:        kind,
			RunID:       runID,
			OperationID: op.OperationID,
			Name:        op.Name,
			Command:     execEvidenceClip(command, execEvidenceTextClip),
			Status:      op.Status,
			ExitCode:    op.ExitCode,
			OutputTail:  execEvidenceClipTail(op.Output, execEvidenceTextClip),
			StartedAt:   op.StartedAt,
			FinishedAt:  op.FinishedAt,
			MandateID:   op.MandateID,
			TargetID:    op.TargetID,
			EventIDs:    op.EventIDs,
		})
	}
	return out, commandsMissing
}

// execEvidenceArtifactSection — полученные артефакты из workspace-хранилища
// (созданные раном и упомянутые в событиях).
func execEvidenceArtifactSection(ctx context.Context, store execEvidenceStore, events []execstream.ExecutionEvent, runID string) []execEvidenceArtifact {
	out := []execEvidenceArtifact{}
	if store == nil {
		return out
	}
	// Ссылки событий на артефакты (evidence_refs) → event_id для связки.
	refs := map[string][]string{}
	for _, ev := range events {
		for _, ref := range ev.EvidenceRefs {
			refs[ref.Ref] = execEvidenceAppend(refs[ref.Ref], ev.EventID)
		}
	}
	seen := map[string]bool{}
	rows, err := store.ListArtifactsByRun(ctx, runID)
	if err != nil {
		rows = nil
	}
	for _, artifact := range rows {
		seen[artifact.ID] = true
		entry := execEvidenceArtifact{
			ArtifactID: artifact.ID,
			RunID:      runID,
			Title:      artifact.Title,
			Kind:       artifact.Kind,
			Status:     artifact.Status,
			Version:    artifact.Version,
			MimeType:   artifact.MimeType,
			SizeBytes:  artifact.SizeBytes,
			OriginType: artifact.OriginType,
			OriginUser: artifact.OriginUser,
			ProjectID:  artifact.ProjectID,
			Relation:   "created",
			CreatedAt:  execEvidenceAt(artifact.CreatedAt),
			EventIDs:   []string{},
		}
		entry.EventIDs = execEvidenceArtifactEventIDs(entry.EventIDs, artifact.ID, refs)
		out = append(out, entry)
	}
	// Упомянутые в событиях, но созданные вне этого рана.
	referenced := []string{}
	for _, ev := range events {
		for _, ref := range ev.EvidenceRefs {
			id := execEvidenceArtifactIDOf(ref.Ref)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			referenced = append(referenced, id)
		}
	}
	if len(referenced) == 0 {
		return out
	}
	byID := map[string]workspace.Artifact{}
	if rows, err := store.ArtifactsByIDs(ctx, referenced); err == nil {
		for _, stored := range rows {
			byID[stored.ID] = stored
		}
	}
	for _, id := range referenced {
		entry := execEvidenceArtifact{
			ArtifactID: id,
			RunID:      runID,
			Relation:   "referenced",
			EventIDs:   []string{},
		}
		// Метаданные — только если строка найдена; неизвестный id остаётся
		// честной ссылкой события без выдуманных полей (§2.5).
		if stored, ok := byID[id]; ok {
			entry.Title = stored.Title
			entry.Kind = stored.Kind
			entry.Status = stored.Status
			entry.Version = stored.Version
			entry.MimeType = stored.MimeType
			entry.SizeBytes = stored.SizeBytes
			entry.OriginType = stored.OriginType
			entry.OriginUser = stored.OriginUser
			entry.ProjectID = stored.ProjectID
			entry.CreatedAt = execEvidenceAt(stored.CreatedAt)
		}
		entry.EventIDs = execEvidenceArtifactEventIDs(entry.EventIDs, id, refs)
		out = append(out, entry)
	}
	return out
}

// execEvidenceArtifactIDOf — идентификатор артефакта в ссылке события
// («artifact:<id>», «artifact/<id>» или сам id).
func execEvidenceArtifactIDOf(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if _, id, ok := strings.Cut(ref, ":"); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	if _, id, ok := strings.Cut(ref, "/"); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	return ""
}

// execEvidenceArtifactEventIDs — event_id событий, сославшихся на артефакт.
func execEvidenceArtifactEventIDs(list []string, artifactID string, refs map[string][]string) []string {
	for ref, eventIDs := range refs {
		if execEvidenceArtifactIDOf(ref) != artifactID && ref != artifactID {
			continue
		}
		for _, id := range eventIDs {
			list = execEvidenceAppend(list, id)
		}
	}
	return list
}

// execEvidenceUserDecisionSection — решения пользователя: группы human.* /
// approval.* / hitl.* событий, строки human_request и Intervention из
// хранилища (§12.4 «решения пользователя»).
func execEvidenceUserDecisionSection(ctx context.Context, store execEvidenceStore, events []execstream.ExecutionEvent, runID string) []execEvidenceUserDecision {
	out := []execEvidenceUserDecision{}
	byKey := map[string]*execEvidenceUserDecision{}
	index := map[int]string{}
	add := func(key string) *execEvidenceUserDecision {
		if d, ok := byKey[key]; ok {
			return d
		}
		d := &execEvidenceUserDecision{RunID: runID, Kind: "hitl", EventIDs: []string{}, Source: "events"}
		byKey[key] = d
		index[len(out)] = key
		out = append(out, *d)
		return d
	}
	// Группы событий HITL по operation_id (= id human_request): operation_id —
	// зарезервированный ключ корреляции и живёт в Correlation, не в payload.
	for _, ev := range events {
		if !execEvidenceIsDecisionEvent(ev.EventType) {
			continue
		}
		key := execEvidenceEventOperationID(ev)
		if key == "" {
			key = execEvidenceString(ev.Payload, "arguments_hash")
		}
		if key == "" {
			key = ev.EventID
		}
		d := add(key)
		d.EventIDs = execEvidenceAppend(d.EventIDs, ev.EventID)
		if d.OperationID == "" {
			d.OperationID = execEvidenceEventOperationID(ev)
		}
		if d.At == "" {
			d.At = execEvidenceAt(ev.Timestamp)
		}
		if d.Question == "" {
			d.Question = execEvidenceClip(execEvidenceString(ev.Payload, "question"), execEvidenceTextClip)
		}
		if d.MandateID == "" {
			d.MandateID = ev.Correlation.MandateID
		}
		if d.TargetID == "" {
			d.TargetID = ev.Correlation.TargetID
		}
		execEvidenceApplyDecisionEvent(d, ev)
	}
	// Синхронизация out с byKey (группы обновлялись по указателю).
	for i := 0; i < len(out); i++ {
		if key, ok := index[i]; ok {
			out[i] = *byKey[key]
		}
	}
	// Строки human_request: авторитетный статус/ответ, связка по id
	// (= operation_id событий human.*).
	if store != nil {
		if rows, err := store.ListHumanRequestsByRun(ctx, runID); err == nil {
			for _, row := range rows {
				if d, ok := byKey[row.ID]; ok {
					execEvidenceMergeHumanRequest(d, row)
					continue
				}
				entry := execEvidenceUserDecision{
					Kind:        "hitl",
					RunID:       runID,
					At:          execEvidenceAt(row.CreatedAt),
					Actor:       row.AnsweredBy,
					Question:    execEvidenceClip(row.Question, execEvidenceTextClip),
					Response:    execEvidenceClip(row.Response, execEvidenceTextClip),
					Status:      row.Status,
					OperationID: row.ID,
					RequestID:   row.ID,
					Source:      "human_request",
					EventIDs:    []string{},
				}
				out = append(out, entry)
			}
			for i := 0; i < len(out); i++ {
				if key, ok := index[i]; ok {
					out[i] = *byKey[key]
				}
			}
		}
		// Intervention (события intervention.* не эмитятся — данные из
		// хранилища; статус применения — из Result/статуса).
		if rows, err := store.ListInterventions(ctx, workspace.InterventionFilter{RunID: runID}); err == nil {
			for _, it := range rows {
				entry := execEvidenceUserDecision{
					Kind:             "intervention",
					RunID:            runID,
					At:               execEvidenceAt(it.CreatedAt),
					Actor:            it.CreatedBy,
					Status:           it.Status,
					Reason:           execEvidenceClip(it.Reason, execEvidenceTextClip),
					MandateID:        it.MandateID,
					TargetID:         it.TargetID,
					OperationID:      it.OperationID,
					InterventionID:   it.ID,
					InterventionType: it.Type,
					Understanding:    execEvidenceClip(it.Understanding, execEvidenceTextClip),
					PlanChanges:      execEvidenceClip(it.PlanChanges, execEvidenceTextClip),
					Applied:          it.Status == workspace.InterventionStatusApplied,
					AppliedEvidence:  it.AppliedEvidence,
					Source:           "intervention",
					EventIDs:         []string{},
				}
				if it.AppliedAt != nil {
					entry.AppliedAt = execEvidenceAt(*it.AppliedAt)
				}
				out = append(out, entry)
			}
		}
	}
	return out
}

// execEvidenceIsDecisionEvent — событие фиксирует решение пользователя (HITL,
// согласование).
func execEvidenceIsDecisionEvent(eventType string) bool {
	family := execstream.FamilyOf(eventType)
	return family == "human" || family == "approval" || family == "hitl"
}

// execEvidenceApplyDecisionEvent переносит данные события решения в запись.
func execEvidenceApplyDecisionEvent(d *execEvidenceUserDecision, ev execstream.ExecutionEvent) {
	setStatus := func(status string) {
		// Терминальные решения не перетираются последующими событиями цикла.
		switch d.Status {
		case "answered", "cancelled", "timed_out", "rejected", "denied", "granted":
			return
		}
		d.Status = status
	}
	switch ev.EventType {
	case "human.requested":
		setStatus("pending")
		if d.Actor == "" {
			d.Actor = execEvidenceString(ev.Payload, "recipient")
		}
	case "human.reasked":
		setStatus("pending")
	case "human.answered":
		d.Response = execEvidenceClip(execEvidenceString(ev.Payload, "response"), execEvidenceTextClip)
		d.Actor = firstNonEmptyText(execEvidenceString(ev.Payload, "actor"), d.Actor)
		setStatus("answered")
	case "human.cancelled":
		d.Reason = execEvidenceClip(execEvidenceString(ev.Payload, "reason"), execEvidenceTextClip)
		d.Actor = firstNonEmptyText(execEvidenceString(ev.Payload, "actor"), d.Actor)
		setStatus("cancelled")
	case "human.timed_out":
		setStatus("timed_out")
	case "human.rejected":
		d.Reason = execEvidenceClip(execEvidenceString(ev.Payload, "reason"), execEvidenceTextClip)
		setStatus("rejected")
	case "approval.granted":
		setStatus("granted")
	case "approval.denied":
		setStatus("denied")
	default:
		if status := execEvidenceString(ev.Payload, "status"); status != "" {
			setStatus(status)
		}
	}
}

// execEvidenceMergeHumanRequest — строка human_request авторитетна для
// статуса/ответа; события дают event_id связки.
func execEvidenceMergeHumanRequest(d *execEvidenceUserDecision, row workspace.HumanRequest) {
	if row.ID != "" {
		d.RequestID = row.ID
		d.OperationID = firstNonEmptyText(d.OperationID, row.ID)
	}
	if row.Question != "" {
		d.Question = execEvidenceClip(row.Question, execEvidenceTextClip)
	}
	if row.Response != "" {
		d.Response = execEvidenceClip(row.Response, execEvidenceTextClip)
	}
	if row.AnsweredBy != "" {
		d.Actor = row.AnsweredBy
	}
	if row.Status != "" {
		d.Status = row.Status
	}
	d.Source = "events+human_request"
}

// execEvidenceVerificationSection — результаты проверок: алерты рана
// (§12 «результаты проверок») из хранилища и событий alert.* Alert Engine.
func execEvidenceVerificationSection(ctx context.Context, store execEvidenceStore, events []execstream.ExecutionEvent, runID string) []execEvidenceVerification {
	out := []execEvidenceVerification{}
	byID := map[string]*execEvidenceVerification{}
	index := map[int]string{}
	add := func(id string) *execEvidenceVerification {
		if id == "" {
			id = "alert-unknown"
		}
		if v, ok := byID[id]; ok {
			return v
		}
		v := &execEvidenceVerification{AlertID: id, RunID: runID, EventIDs: []string{}, EvidenceRefs: []string{}}
		byID[id] = v
		index[len(out)] = id
		out = append(out, *v)
		return v
	}
	if store != nil {
		if rows, err := store.ListAlerts(ctx, workspace.AlertFilter{RunID: runID}); err == nil {
			for _, alert := range rows {
				v := add(alert.ID)
				v.RuleID = alert.RuleID
				v.Severity = alert.Severity
				v.Title = alert.Title
				v.Detail = execEvidenceClip(alert.Detail, execEvidenceTextClip)
				v.Status = alert.Status
				v.Basis = alert.Basis
				v.Confidence = alert.Confidence
				v.Assessment = execEvidenceClip(alert.Assessment, execEvidenceTextClip)
				v.Impact = execEvidenceClip(alert.Impact, execEvidenceTextClip)
				v.RecommendedAction = execEvidenceClip(alert.RecommendedAction, execEvidenceTextClip)
				v.MandateID = alert.MandateID
				v.OperationID = alert.OperationID
				v.TargetID = alert.TargetID
				v.FirstSeenAt = execEvidenceAt(alert.FirstSeenAt)
				v.LastSeenAt = execEvidenceAt(alert.LastSeenAt)
				if alert.ResolvedAt != nil {
					v.ResolvedAt = execEvidenceAt(*alert.ResolvedAt)
				}
				v.EvidenceRefs = alert.EvidenceRefs
			}
		}
	}
	for _, ev := range events {
		if execstream.FamilyOf(ev.EventType) != execstream.FamilyAlert {
			continue
		}
		id := execEvidenceEventEntity(ev.EventID, ev.EventType)
		v := add(id)
		v.EventIDs = execEvidenceAppend(v.EventIDs, ev.EventID)
		if v.RuleID == "" {
			v.RuleID = execEvidenceString(ev.Payload, "rule_id")
		}
		if v.Severity == "" {
			v.Severity = execEvidenceString(ev.Payload, "severity")
		}
		if v.Title == "" {
			v.Title = execEvidenceString(ev.Payload, "title")
		}
		if v.Status == "" {
			v.Status = execEvidenceString(ev.Payload, "status")
		}
		if v.Basis == "" {
			v.Basis = execEvidenceString(ev.Payload, "basis")
		}
		if v.MandateID == "" {
			v.MandateID = ev.Correlation.MandateID
		}
		if v.OperationID == "" {
			v.OperationID = ev.Correlation.OperationID
		}
		if v.TargetID == "" {
			v.TargetID = ev.Correlation.TargetID
		}
		if v.FirstSeenAt == "" {
			v.FirstSeenAt = execEvidenceAt(ev.Timestamp)
		}
		v.LastSeenAt = execEvidenceAt(ev.Timestamp)
	}
	for i := 0; i < len(out); i++ {
		if id, ok := index[i]; ok {
			out[i] = *byID[id]
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Индекс связки (§12.4)
// ---------------------------------------------------------------------------

// execEvidenceIndexSection — связка изменений с Run, Mandate и выполненными
// действиями: каждый мандат и каждая операция видят свои события, изменения
// файлов, артефакты, алерты и решения.
func execEvidenceIndexSection(events []execstream.ExecutionEvent, mandates []execEvidenceMandate,
	operations []execstream.OperationSummary, fileChanges []execEvidenceFileChange,
	artifacts []execEvidenceArtifact, decisions []execEvidenceUserDecision,
	verifications []execEvidenceVerification) execEvidenceIndex {

	index := execEvidenceIndex{
		ByMandate:   map[string]execEvidenceLinks{},
		ByOperation: map[string]execEvidenceLinks{},
	}
	// Корреляция события → мандат/операция (для связки артефактов).
	eventCorrelation := map[string][2]string{}
	for _, ev := range events {
		eventCorrelation[ev.EventID] = [2]string{
			ev.Correlation.MandateID, execEvidenceEventOperationID(ev),
		}
	}
	appendMandate := func(id, field, value string) {
		if id == "" || value == "" {
			return
		}
		links := index.ByMandate[id]
		links.MandateID = id
		switch field {
		case "event":
			links.EventIDs = execEvidenceAppend(links.EventIDs, value)
		case "file":
			links.FileChanges = execEvidenceAppend(links.FileChanges, value)
		case "operation":
			links.Operations = execEvidenceAppend(links.Operations, value)
		case "artifact":
			links.Artifacts = execEvidenceAppend(links.Artifacts, value)
		case "alert":
			links.Alerts = execEvidenceAppend(links.Alerts, value)
		case "decision":
			links.Decisions = execEvidenceAppend(links.Decisions, value)
		}
		index.ByMandate[id] = links
	}
	appendOperation := func(id, field, value string) {
		if id == "" || value == "" {
			return
		}
		links := index.ByOperation[id]
		links.OperationID = id
		switch field {
		case "event":
			links.EventIDs = execEvidenceAppend(links.EventIDs, value)
		case "file":
			links.FileChanges = execEvidenceAppend(links.FileChanges, value)
		case "mandate":
			links.Mandates = execEvidenceAppend(links.Mandates, value)
		case "artifact":
			links.Artifacts = execEvidenceAppend(links.Artifacts, value)
		case "alert":
			links.Alerts = execEvidenceAppend(links.Alerts, value)
		case "decision":
			links.Decisions = execEvidenceAppend(links.Decisions, value)
		}
		index.ByOperation[id] = links
	}
	fillMandate := func(id string, fill func(*execEvidenceLinks)) {
		if id == "" {
			return
		}
		links := index.ByMandate[id]
		links.MandateID = id
		fill(&links)
		index.ByMandate[id] = links
	}
	fillOperation := func(id string, fill func(*execEvidenceLinks)) {
		if id == "" {
			return
		}
		links := index.ByOperation[id]
		links.OperationID = id
		fill(&links)
		index.ByOperation[id] = links
	}

	for _, ev := range events {
		mandateID := ev.Correlation.MandateID
		operationID := execEvidenceEventOperationID(ev)
		appendMandate(mandateID, "event", ev.EventID)
		appendOperation(operationID, "event", ev.EventID)
		fillMandate(mandateID, func(links *execEvidenceLinks) {
			links.RunID = firstNonEmptyText(links.RunID, ev.Correlation.RunID)
			links.TargetID = firstNonEmptyText(links.TargetID, ev.Correlation.TargetID)
			links.WorkspaceID = firstNonEmptyText(links.WorkspaceID, ev.Correlation.WorkspaceID)
		})
		fillOperation(operationID, func(links *execEvidenceLinks) {
			links.RunID = firstNonEmptyText(links.RunID, ev.Correlation.RunID)
			links.TargetID = firstNonEmptyText(links.TargetID, ev.Correlation.TargetID)
			links.WorkspaceID = firstNonEmptyText(links.WorkspaceID, ev.Correlation.WorkspaceID)
			if mandateID != "" {
				links.MandateID = firstNonEmptyText(links.MandateID, mandateID)
				links.Mandates = execEvidenceAppend(links.Mandates, mandateID)
			}
		})
		if mandateID != "" && operationID != "" {
			appendMandate(mandateID, "operation", operationID)
		}
	}
	for _, m := range mandates {
		fillMandate(m.MandateID, func(links *execEvidenceLinks) {
			links.RunID = firstNonEmptyText(links.RunID, m.RunID)
			links.TargetID = firstNonEmptyText(links.TargetID, m.TargetID)
			links.WorkspaceID = firstNonEmptyText(links.WorkspaceID, m.WorkspaceID)
		})
	}
	for _, op := range operations {
		fillOperation(op.OperationID, func(links *execEvidenceLinks) {
			links.MandateID = firstNonEmptyText(links.MandateID, op.MandateID)
			links.TargetID = firstNonEmptyText(links.TargetID, op.TargetID)
			links.WorkspaceID = firstNonEmptyText(links.WorkspaceID, op.WorkspaceID)
		})
		appendMandate(op.MandateID, "operation", op.OperationID)
	}
	for _, change := range fileChanges {
		appendMandate(change.MandateID, "file", change.EventID)
		appendOperation(change.OperationID, "file", change.EventID)
		// Изменение без прямого mandate_id связывается с мандатом через
		// операцию: «связать конкретное изменение с Run, Mandate» (§12.4).
		if change.MandateID == "" && change.OperationID != "" {
			for _, mid := range index.ByOperation[change.OperationID].Mandates {
				appendMandate(mid, "file", change.EventID)
			}
		}
	}
	for _, artifact := range artifacts {
		// Связка артефакта — через события, на которые он ссылается: событие
		// несёт mandate_id/operation_id корреляции (§12.4).
		for _, eventID := range artifact.EventIDs {
			correlation := eventCorrelation[eventID]
			appendMandate(correlation[0], "artifact", artifact.ArtifactID)
			appendOperation(correlation[1], "artifact", artifact.ArtifactID)
		}
	}
	for _, decision := range decisions {
		ref := firstNonEmptyText(decision.InterventionID, decision.RequestID)
		if ref == "" {
			ref = decision.OperationID
		}
		if ref == "" && len(decision.EventIDs) > 0 {
			ref = decision.EventIDs[0]
		}
		appendMandate(decision.MandateID, "decision", ref)
		appendOperation(decision.OperationID, "decision", ref)
	}
	for _, verification := range verifications {
		appendMandate(verification.MandateID, "alert", verification.AlertID)
		appendOperation(verification.OperationID, "alert", verification.AlertID)
	}
	// Пустые списки в JSON — [] (не null).
	for id, links := range index.ByMandate {
		links.EventIDs = ensureList(links.EventIDs)
		index.ByMandate[id] = links
	}
	for id, links := range index.ByOperation {
		links.EventIDs = ensureList(links.EventIDs)
		index.ByOperation[id] = links
	}
	return index
}

// ---------------------------------------------------------------------------
// Наблюдаемость (§2.5)
// ---------------------------------------------------------------------------

// execEvidenceObservability — честные ограничения наблюдаемости пакета:
// события и хранилище фиксируют не всё, пустые секции объясняются явно.
func execEvidenceObservability(eventsTotal int, truncated, storeMissing bool,
	assignment execEvidenceAssignment, mandates []execEvidenceMandate, targets []execEvidenceTarget,
	operations []execstream.OperationSummary, fileChanges []execEvidenceFileChange, git execEvidenceGit,
	buildTest []execEvidenceBuildTest, artifacts []execEvidenceArtifact, decisions []execEvidenceUserDecision,
	verifications []execEvidenceVerification, commandsMissing int) execstream.Observability {

	notes := []string{}
	if storeMissing {
		notes = append(notes,
			"workspace-хранилище не подключено: секции mandates/targets/artifacts/user_decisions/verifications построены только по журналу событий")
	}
	if !assignment.Known {
		notes = append(notes, "assignment: событие run.started не зафиксировано — поручение неизвестно")
	} else if assignment.Request == "" && assignment.Title == "" {
		notes = append(notes, "assignment: run.started без request/title — текст поручения не зафиксирован")
	}
	if len(mandates) == 0 {
		notes = append(notes, "sections.mandates: полномочия не зафиксированы (события mandate.* отсутствуют)")
	}
	if len(targets) == 0 {
		notes = append(notes, "sections.targets: использованные среды не зафиксированы (target_id в корреляции событий отсутствует)")
	}
	if len(operations) == 0 {
		notes = append(notes, "sections.operations: цепочки operation.*/tool.* не зафиксированы")
	}
	if len(fileChanges) == 0 {
		notes = append(notes,
			"sections.file_changes: изменения файлов не зафиксированы (§2.5: отсутствие события не означает отсутствия действия)")
	} else {
		notes = append(notes,
			"sections.file_changes: источник — события file.changed (kernel/agent, storage API); структурированные события file.* словаря ECP не эмитятся")
	}
	notes = append(notes, git.Notes...)
	if len(buildTest) == 0 {
		notes = append(notes, "sections.build_test: операции сборки/тестирования не распознаны")
	}
	if commandsMissing > 0 {
		notes = append(notes,
			"команды не зафиксированы в "+itoa(commandsMissing)+" операции(ях): классификация build/test и git по этим операциям невозможна (§2.5)")
	}
	if len(artifacts) == 0 {
		notes = append(notes, "sections.artifacts: артефакты рана в workspace-хранилище не найдены")
	}
	if len(decisions) == 0 {
		notes = append(notes, "sections.user_decisions: решения пользователя (HITL/Intervention) не зафиксированы")
	}
	if len(verifications) == 0 {
		notes = append(notes, "sections.verifications: алерты рана не зафиксированы")
	}
	return execstream.Observability{EventsTotal: eventsTotal, Truncated: truncated, Notes: notes}
}

// ---------------------------------------------------------------------------
// Markdown-отчёт
// ---------------------------------------------------------------------------

// execEvidenceMarkdown — связный markdown-отчёт по пакету (для выгрузки и
// вставки в отчёт): те же данные, без дополнительных выводов.
func execEvidenceMarkdown(pkg execEvidencePackage) string {
	var b strings.Builder
	sections := pkg.Sections
	b.WriteString("# Пакет свидетельств — " + execEvidenceMDText(pkg.Task) + "\n\n")
	b.WriteString("- Run: `" + pkg.RunID + "`\n")
	b.WriteString("- Сформирован: " + pkg.GeneratedAt + "\n")
	b.WriteString("- Событий журнала: " + itoa(pkg.Observability.EventsTotal))
	if pkg.Observability.Truncated {
		b.WriteString(" (усечено)")
	}
	b.WriteString("\n\n")

	b.WriteString("## 1. Исходное поручение\n\n")
	if !sections.Assignment.Known {
		b.WriteString("_Нет данных: событие run.started не зафиксировано._\n\n")
	} else {
		a := sections.Assignment
		if a.Title != "" {
			b.WriteString("**Заголовок:** " + execEvidenceMDText(a.Title) + "\n\n")
		}
		if a.Request != "" {
			b.WriteString("**Задание:**\n\n> " + execEvidenceMDQuote(a.Request) + "\n\n")
		}
		b.WriteString("- Задача: " + execEvidenceMDOrNone(a.TaskID) + "\n")
		b.WriteString("- Агент: " + execEvidenceMDOrNone(a.AgentID) + "\n")
		b.WriteString("- Начало: " + execEvidenceMDOrNone(a.StartedAt) + "\n")
		b.WriteString("- Источник: событие `" + a.EventID + "`\n\n")
	}

	b.WriteString("## 2. Выданные полномочия\n\n")
	if len(sections.Mandates) == 0 {
		b.WriteString("_Нет данных: полномочия не зафиксированы._\n\n")
	}
	for _, m := range sections.Mandates {
		title := m.MandateID
		if m.Subject != "" {
			title += " — " + m.Subject
		}
		b.WriteString("### " + execEvidenceMDText(title) + "\n\n")
		b.WriteString("- Статус: " + execEvidenceMDOrNone(m.Status) + "\n")
		if len(m.Operations) > 0 {
			b.WriteString("- Операции: " + strings.Join(m.Operations, ", ") + "\n")
		}
		if len(m.Constraints) > 0 {
			raw, _ := json.Marshal(m.Constraints)
			b.WriteString("- Ограничения: `" + execEvidenceMDText(string(raw)) + "`\n")
		}
		if m.Implicit {
			b.WriteString("- Неявный мандат-зонтик Run\n")
		}
		for _, t := range m.Transitions {
			line := "- " + t.At + ": " + t.EventType
			if t.From != "" || t.To != "" {
				line += " (" + t.From + " → " + t.To + ")"
			}
			if t.Decision != "" {
				line += " [" + t.Decision + "]"
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("- События: " + strings.Join(m.EventIDs, ", ") + "\n\n")
	}

	b.WriteString("## 3. Использованные среды\n\n")
	if len(sections.Targets) == 0 {
		b.WriteString("_Нет данных: использованные среды не зафиксированы._\n\n")
	}
	for _, t := range sections.Targets {
		name := t.TargetID
		if t.Name != "" {
			name += " — " + t.Name
		}
		b.WriteString("- **" + execEvidenceMDText(name) + "**")
		b.WriteString(" (источник: " + t.Source + ", операций: " + itoa(t.OperationCount) + ")")
		if t.Adapter != "" {
			b.WriteString(", адаптер: " + t.Adapter)
		}
		if len(t.MandateIDs) > 0 {
			b.WriteString(", мандаты: " + strings.Join(t.MandateIDs, ", "))
		}
		b.WriteString("\n")
	}
	if len(sections.Targets) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 4. История операций\n\n")
	if len(sections.Operations) == 0 {
		b.WriteString("_Нет данных: операции не зафиксированы._\n\n")
	}
	for _, op := range sections.Operations {
		line := "- `" + op.OperationID + "`"
		if op.Title != "" {
			line += " — " + execEvidenceMDText(op.Title)
		} else if op.Name != "" {
			line += " — " + execEvidenceMDText(op.Name)
		}
		line += " [" + op.Status
		if op.Decision != "" {
			line += ", " + op.Decision
		}
		if op.ExitCode != nil {
			line += ", exit " + itoa(*op.ExitCode)
		}
		line += "]"
		if op.MandateID != "" {
			line += " (мандат: " + op.MandateID + ")"
		}
		b.WriteString(line + "\n")
	}
	if len(sections.Operations) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 5. Изменения файлов\n\n")
	if len(sections.FileChanges) == 0 {
		b.WriteString("_Нет данных: изменения файлов не зафиксированы._\n\n")
	}
	for _, change := range sections.FileChanges {
		line := "- " + change.At + " — " + change.Op + " `" + execEvidenceMDText(change.Path) + "`"
		if change.Bytes > 0 {
			line += " (" + itoa(change.Bytes) + " bytes)"
		}
		if change.OperationID != "" {
			line += ", операция: " + change.OperationID
		}
		if change.MandateID != "" {
			line += ", мандат: " + change.MandateID
		}
		b.WriteString(line + " — событие `" + change.EventID + "`\n")
	}
	if len(sections.FileChanges) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 6. Git\n\n")
	switch sections.Git.Status {
	case "ok":
		b.WriteString("_Статус: данные извлечены._\n\n")
	case "not_applicable":
		b.WriteString("_Статус: git-активность не зафиксирована (не применимо)._\n\n")
	default:
		b.WriteString("_Статус: нет данных._\n\n")
	}
	if len(sections.Git.Commits) > 0 {
		b.WriteString("**Коммиты:**\n\n")
		for _, commit := range sections.Git.Commits {
			line := "- "
			if commit.Hash != "" {
				line += "`" + commit.Hash + "` "
			}
			if commit.Subject != "" {
				line += execEvidenceMDText(commit.Subject)
			}
			if commit.Branch != "" {
				line += " (" + commit.Branch + ")"
			}
			line += " — " + commit.Source
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}
	if sections.Git.DiffSummary != "" {
		b.WriteString("**Diff:**\n\n```\n" + sections.Git.DiffSummary + "\n```\n\n")
	}
	for _, note := range sections.Git.Notes {
		b.WriteString("> " + note + "\n")
	}
	if len(sections.Git.Notes) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 7. Сборка и тестирование\n\n")
	if len(sections.BuildTest) == 0 {
		b.WriteString("_Нет данных: операции сборки/тестирования не распознаны._\n\n")
	}
	for _, run := range sections.BuildTest {
		line := "- [" + run.Kind + "] `" + execEvidenceMDText(run.Command) + "` [" + run.Status
		if run.ExitCode != nil {
			line += ", exit " + itoa(*run.ExitCode)
		}
		line += "]"
		b.WriteString(line + "\n")
		if run.OutputTail != "" {
			b.WriteString("  ```\n  " + execEvidenceMDIndent(run.OutputTail) + "\n  ```\n")
		}
	}
	if len(sections.BuildTest) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 8. Артефакты\n\n")
	if len(sections.Artifacts) == 0 {
		b.WriteString("_Нет данных: артефакты не найдены._\n\n")
	}
	for _, artifact := range sections.Artifacts {
		line := "- `" + artifact.ArtifactID + "`"
		if artifact.Title != "" {
			line += " — " + execEvidenceMDText(artifact.Title)
		}
		line += " (" + artifact.Relation
		if artifact.Status != "" {
			line += ", " + artifact.Status
		}
		line += ")"
		b.WriteString(line + "\n")
	}
	if len(sections.Artifacts) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 9. Решения пользователя\n\n")
	if len(sections.UserDecisions) == 0 {
		b.WriteString("_Нет данных: решения пользователя не зафиксированы._\n\n")
	}
	for _, decision := range sections.UserDecisions {
		if decision.Kind == "intervention" {
			line := "- [вмешательство] `" + decision.InterventionID + "`"
			if decision.InterventionType != "" {
				line += " — " + decision.InterventionType
			}
			line += " [" + decision.Status
			if decision.Applied {
				line += ", применено"
			}
			line += "]"
			if decision.Reason != "" {
				line += ": " + execEvidenceMDText(execEvidenceClip(decision.Reason, 200))
			}
			b.WriteString(line + "\n")
			continue
		}
		line := "- [HITL] " + execEvidenceMDText(execEvidenceClip(decision.Question, 200))
		line += " [" + decision.Status + "]"
		if decision.Response != "" {
			line += " → " + execEvidenceMDText(execEvidenceClip(decision.Response, 200))
		}
		if decision.Actor != "" {
			line += " (решение: " + decision.Actor + ")"
		}
		b.WriteString(line + "\n")
	}
	if len(sections.UserDecisions) > 0 {
		b.WriteString("\n")
	}

	b.WriteString("## 10. Результаты проверок\n\n")
	if len(sections.Verifications) == 0 {
		b.WriteString("_Нет данных: проверки не зафиксированы._\n\n")
	}
	for _, verification := range sections.Verifications {
		line := "- `" + verification.AlertID + "`"
		if verification.Title != "" {
			line += " — " + execEvidenceMDText(verification.Title)
		}
		line += " [" + verification.Severity + ", " + verification.Status + "]"
		b.WriteString(line + "\n")
	}

	b.WriteString("## Связки (correlation)\n\n")
	b.WriteString("- Мандаты: " + execEvidenceMDIndexKeys(pkg.CorrelationIndex.ByMandate) + "\n")
	b.WriteString("- Операции: " + execEvidenceMDIndexKeys(pkg.CorrelationIndex.ByOperation) + "\n\n")

	b.WriteString("## Наблюдаемость\n\n")
	for _, note := range pkg.Observability.Notes {
		b.WriteString("- " + note + "\n")
	}
	return b.String()
}

// execEvidenceMDIndexKeys — ключи индекса связки для отчёта.
func execEvidenceMDIndexKeys[V any](index map[string]V) string {
	keys := make([]string, 0, len(index))
	for key := range index {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "нет"
	}
	return "`" + strings.Join(keys, "`, `") + "`"
}

// execEvidenceMDQuote — многострочная цитата markdown.
func execEvidenceMDQuote(text string) string {
	return strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ")
}

// execEvidenceMDIndent — отступ многострочного текста под списком.
func execEvidenceMDIndent(text string) string {
	return strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n  ")
}

// execEvidenceMDOrNone — значение или явное «нет данных».
func execEvidenceMDOrNone(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return value
}

// execEvidenceMDText — текст внутрь markdown-структуры: обратные кавычки и
// заголовки не должны ломать отчёт.
func execEvidenceMDText(text string) string {
	text = strings.ReplaceAll(text, "`", "'")
	return strings.ReplaceAll(text, "\n", " ")
}

// ---------------------------------------------------------------------------
// Мелкие помощники (префикс execEvidence*, без коллизий)
// ---------------------------------------------------------------------------

// execEvidenceString — строковое поле payload.
func execEvidenceString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return strings.TrimSpace(value)
}

// execEvidenceInt — целое поле payload (журнал сериализует числа float64).
func execEvidenceInt(data map[string]any, key string) int {
	switch value := data[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	}
	return 0
}

// execEvidenceBool — булево поле payload.
func execEvidenceBool(data map[string]any, key string) bool {
	value, _ := data[key].(bool)
	return value
}

// execEvidenceStrings — список строк payload ([]any строк или одна строка).
func execEvidenceStrings(data map[string]any, key string) []string {
	switch value := data[key].(type) {
	case []any:
		out := []string{}
		for _, item := range value {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []string:
		return value
	case string:
		if strings.TrimSpace(value) != "" {
			return []string{strings.TrimSpace(value)}
		}
	}
	return nil
}

// execEvidenceAt — момент времени в RFC3339Nano (нулевой — пусто).
func execEvidenceAt(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// execEvidenceAppend — append без дубликатов.
func execEvidenceAppend(list []string, value string) []string {
	if value == "" {
		return list
	}
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

// ensureList — пустой список вместо null в JSON.
func ensureList(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// execEvidenceClip — обрезка текста по руне с маркером (обзор, не архив).
func execEvidenceClip(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// execEvidenceClipTail — хвост текста (ошибки и итог в конце информативнее).
func execEvidenceClipTail(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return "…" + string(runes[len(runes)-limit:])
}

// execEvidenceEventEntity — идентификатор сущности из детерминированного id
// события (execstream.EventID: «ecp/<тип>/<сущность>/<момент>»).
func execEvidenceEventEntity(eventID, eventType string) string {
	prefix := "ecp/" + eventType + "/"
	if !strings.HasPrefix(eventID, prefix) {
		return ""
	}
	rest := eventID[len(prefix):]
	if cut := strings.LastIndex(rest, "/"); cut > 0 {
		return rest[:cut]
	}
	return rest
}

// execEvidenceEventOperationID — операция события: корреляция либо поле
// operation/operation_id payload (file.changed несёт operation_id в «operation»).
func execEvidenceEventOperationID(ev execstream.ExecutionEvent) string {
	if ev.Correlation.OperationID != "" {
		return ev.Correlation.OperationID
	}
	if ev.EventType == "file.changed" {
		return execEvidenceString(ev.Payload, "operation")
	}
	return firstNonEmptyText(execEvidenceString(ev.Payload, "operation_id"), execEvidenceString(ev.Payload, "operation"))
}

// execEvidenceCommandLine — командная строка операции: payload.arguments
// (компактный JSON с «command»/«cmd»/«argv»/«script») либо строка команды
// целиком. JSON без командного ключа командой не является — возвращается
// пусто (§2.5: не выдаём аргументы за команду).
func execEvidenceCommandLine(raw string) string {
	command := strings.TrimSpace(raw)
	if command == "" {
		return ""
	}
	if strings.HasPrefix(command, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(command), &obj) == nil {
			for _, key := range []string{"command", "cmd", "argv", "script"} {
				switch value := obj[key].(type) {
				case string:
					if strings.TrimSpace(value) != "" {
						return strings.TrimSpace(value)
					}
				case []any:
					parts := []string{}
					for _, item := range value {
						if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
							parts = append(parts, s)
						}
					}
					if len(parts) > 0 {
						return strings.Join(parts, " ")
					}
				}
			}
			return ""
		}
	}
	return command
}

// execEvidenceMatches — есть ли совпадение среди образцов.
func execEvidenceMatches(patterns []*regexp.Regexp, text string) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}
