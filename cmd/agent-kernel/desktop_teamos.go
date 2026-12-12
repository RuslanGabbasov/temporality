package main

// Team OS API (docs/team-os.md §4–§16): серверные маршруты командной работы
// поверх Personal Work OS. Рабочая модель — workspace-таблицы (work_goal,
// work_stage, work_discussion, work_activity, work_budget, work_project_member,
// work_task_artifact); десктоп-представление — проекция, не отдельная модель
// (§2.2). Прогресс целей, агрегаты стоимости и сводная статистика считаются
// только на сервере (§5.2, §12.2, §14.4) — клиент не собирает цифры из
// неполных выборок.
//
// Доступ (§15): чтение — владелец workspace или участник (work_project_member);
// мутации workspace/goal/stage/budget — владелец (или владелец цели для
// goal-маршрутов); обсуждения — командная поверхность, писать могут участники.
// Каждая мутация оставляет аудит (RecordAccessAudit) и запись в activity;
// значимые — событие в durable outbox (emitDesktopEvent).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/cost"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Поверхности хранилища
// ---------------------------------------------------------------------------

// teamOSStore — Team OS-часть workspace.Store. Подключается опционально
// (type-assertion, как desktopRecurrenceLister): сторы без Team OS (тестовые
// фейки) продолжают работать, команды отвечают 501.
type teamOSStore interface {
	CreateWorkGoal(ctx context.Context, g *workspace.WorkGoal) error
	GetWorkGoal(ctx context.Context, id string) (*workspace.WorkGoal, error)
	UpdateWorkGoal(ctx context.Context, g *workspace.WorkGoal) error
	ListWorkGoals(ctx context.Context, f workspace.WorkGoalFilter) ([]workspace.WorkGoal, error)
	WorkGoalTaskStats(ctx context.Context, goalID string) (done, total int, err error)

	CreateWorkStage(ctx context.Context, st *workspace.WorkStage) error
	GetWorkStage(ctx context.Context, id string) (*workspace.WorkStage, error)
	UpdateWorkStage(ctx context.Context, st *workspace.WorkStage) error
	ListWorkStages(ctx context.Context, projectID string, includeArchived bool) ([]workspace.WorkStage, error)

	AddWorkProjectMember(ctx context.Context, m *workspace.WorkProjectMember) error
	RemoveWorkProjectMember(ctx context.Context, projectID, userID string) error
	ListWorkProjectMembers(ctx context.Context, projectID string) ([]workspace.WorkProjectMember, error)
	IsWorkProjectMember(ctx context.Context, projectID, userID string) (bool, error)

	CreateWorkDiscussion(ctx context.Context, dd *workspace.WorkDiscussion) error
	GetWorkDiscussion(ctx context.Context, id string) (*workspace.WorkDiscussion, error)
	UpdateWorkDiscussion(ctx context.Context, dd *workspace.WorkDiscussion) error
	ListWorkDiscussions(ctx context.Context, f workspace.WorkDiscussionFilter) ([]workspace.WorkDiscussion, error)
	CreateWorkDiscussionMessage(ctx context.Context, m *workspace.WorkDiscussionMessage) error
	ListWorkDiscussionMessages(ctx context.Context, discussionID string, limit int, beforeID int64) ([]workspace.WorkDiscussionMessage, error)
	CountWorkDiscussionMessages(ctx context.Context, discussionID string) (int, error)

	RecordWorkActivity(ctx context.Context, a *workspace.WorkActivity) error
	ListWorkActivity(ctx context.Context, f workspace.WorkActivityFilter) ([]workspace.WorkActivity, int64, error)

	CreateWorkBudget(ctx context.Context, b *workspace.WorkBudget) error
	GetWorkBudget(ctx context.Context, id string) (*workspace.WorkBudget, error)
	UpdateWorkBudget(ctx context.Context, b *workspace.WorkBudget) error
	ListWorkBudgets(ctx context.Context, scopeKind, scopeID string) ([]workspace.WorkBudget, error)

	LinkWorkTaskArtifact(ctx context.Context, taskID, artifactID, userID string) error
	UnlinkWorkTaskArtifact(ctx context.Context, taskID, artifactID string) error
	ListArtifactsForTask(ctx context.Context, taskID string) ([]string, error)
	ListTasksForArtifact(ctx context.Context, artifactID string) ([]string, error)

	SetArtifactAnnotationResolved(ctx context.Context, artifactID, annotationID, userID string, resolved bool) (workspace.ArtifactAnnotation, error)

	SetHumanRequestContext(ctx context.Context, id, project, goalID, taskID, artifactID string) (workspace.HumanRequest, error)
	ListHumanRequestsByContext(ctx context.Context, f workspace.HumanRequestContextFilter) ([]workspace.HumanRequest, error)
}

var _ teamOSStore = (*workspace.Store)(nil)

// desktopCostSource — источник фактических затрат (§12.2): журнал стоимости.
// Опционален: без него cost/summary отвечает complete:false с пояснением.
type desktopCostSource interface {
	ProjectBudgetData(ctx context.Context, project string) (cost.ProjectBudget, error)
}

var _ desktopCostSource = (*cost.CostAPI)(nil)

// desktopDependencyStore — связи задач (§7.3): опциональная поверхность.
type desktopDependencyStore interface {
	AddWorkTaskDependency(ctx context.Context, dd *workspace.WorkTaskDependency) error
	RemoveWorkTaskDependency(ctx context.Context, taskID, linkedTaskID, kind string) error
	ListWorkTaskDependencies(ctx context.Context, taskID string) ([]workspace.WorkTaskDependency, error)
}

// desktopProjectMemberLister — персистентный состав workspace (§4.2);
// collectWorkspaces предпочитает его производному списку.
type desktopProjectMemberLister interface {
	ListWorkProjectMembers(ctx context.Context, projectID string) ([]workspace.WorkProjectMember, error)
}

// desktopWorkProjectWriter — создание/изменение workspace (§4.3);
// запись недоступна у read-only фейков, маршруты отвечают 501.
type desktopWorkProjectWriter interface {
	CreateWorkProject(ctx context.Context, p *workspace.WorkProject) error
	UpdateWorkProject(ctx context.Context, p *workspace.WorkProject) error
}

// teamOS возвращает Team OS-поверхность хранилища, если она подключена.
func (d *desktopAPI) teamOS() (teamOSStore, bool) {
	st, ok := d.store.(teamOSStore)
	return st, ok
}

// ---------------------------------------------------------------------------
// Хелперы
// ---------------------------------------------------------------------------

// newTeamOSID генерирует id с префиксом; crypto/rand, не timestamp — id
// не должны сортироваться по времени.
func newTeamOSID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(buf[:])
}

// canReadWorkspace — владелец или участник workspace (§15).
func (d *desktopAPI) canReadWorkspace(ctx context.Context, projectID, userID string) bool {
	project, err := d.store.GetWorkProject(ctx, projectID)
	if err != nil {
		return false
	}
	if project.OwnerID == userID {
		return true
	}
	st, ok := d.teamOS()
	if !ok {
		return false
	}
	member, err := st.IsWorkProjectMember(ctx, projectID, userID)
	return err == nil && member
}

// visibleWorkspace загружает workspace с проверкой чтения; нет доступа —
// 404 как отсутствующая строка (та же маскировка, что visibleTask).
func (d *desktopAPI) visibleWorkspace(ctx context.Context, projectID, userID string) (*workspace.WorkProject, bool) {
	project, err := d.store.GetWorkProject(ctx, projectID)
	if err != nil || !d.canReadWorkspace(ctx, projectID, userID) {
		return nil, false
	}
	return project, true
}

// canWriteWorkspace — мутации workspace-объектов (§15): владелец.
func (d *desktopAPI) canWriteWorkspace(ctx context.Context, projectID, userID string) bool {
	project, err := d.store.GetWorkProject(ctx, projectID)
	if err != nil {
		return false
	}
	return project.OwnerID == userID
}

// teamOSUnavailable — 501 для сторов без Team OS-поверхности.
func teamOSUnavailable() error {
	return errors.New("team os is not supported by this store")
}

// parseTeamOSLimit разбирает limit с разумным потолком.
func parseTeamOSLimit(raw string, def, max int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

// recordTeamActivity пишет запись в ленту (§10). Best-effort: активность не
// ломает основную операцию, но отсутствие записи — ошибка наблюдаемости.
func (d *desktopAPI) recordTeamActivity(ctx context.Context, a *workspace.WorkActivity) {
	st, ok := d.teamOS()
	if !ok {
		return
	}
	if a.ActorKind != "agent" && a.ActorKind != "system" {
		a.ActorKind = "human"
	}
	if err := st.RecordWorkActivity(ctx, a); err != nil {
		d.log.Warn("teamos: activity record failed", "kind", a.Kind, "err", err)
	}
}

// ---------------------------------------------------------------------------
// Проекции на десктоп-контракт
// ---------------------------------------------------------------------------

// desktopGoalView — work_goal → представление протокола. Прогресс заполняется
// вызывающей стороной (goalProgress) — здесь только сохранённые значения.
func desktopGoalView(g *workspace.WorkGoal) desktopGoal {
	view := desktopGoal{
		ID:           g.ID,
		WorkspaceID:  g.ProjectID,
		Title:        g.Title,
		Description:  g.Description,
		Status:       g.Status,
		DueAt:        g.DueAt,
		OwnerID:      g.OwnerID,
		Priority:     desktopTaskPriority(g.Priority),
		ParentGoalID: g.ParentGoalID,
		SagaID:       g.SagaID,
		ProgressKind: g.ProgressKind,
		UpdatedAt:    g.UpdatedAt,
		TaskIDs:      []string{},
	}
	if !g.CreatedAt.IsZero() {
		created := g.CreatedAt
		view.CreatedAt = &created
	}
	if g.Progress != nil {
		pct := float32(*g.Progress) * 100
		view.Progress = &pct
	}
	view.Criteria = make([]desktopGoalCriterion, 0, len(g.Criteria))
	for _, c := range g.Criteria {
		dc := desktopGoalCriterion{
			ID:     c.ID,
			Kind:   c.Kind,
			Title:  c.Title,
			Weight: 1,
			Done:   c.Done,
		}
		if c.Weight != nil && *c.Weight > 0 {
			dc.Weight = *c.Weight
		}
		if c.Current != nil {
			dc.Current = *c.Current
		}
		if c.Target != nil {
			dc.Target = *c.Target
		}
		view.Criteria = append(view.Criteria, dc)
	}
	return view
}

// goalProgress считает прогресс цели на сервере (§5.2/§14.4). nil = нет
// формального источника — клиент показывает «—», не выдуманный процент.
func (d *desktopAPI) goalProgress(ctx context.Context, st teamOSStore, g *workspace.WorkGoal) *float32 {
	done, total, err := st.WorkGoalTaskStats(ctx, g.ID)
	if err != nil {
		return nil
	}
	p := workspace.ComputeGoalProgress(g.ProgressKind, g.Criteria, g.Progress, done, total)
	if p == nil {
		return nil
	}
	pct := float32(*p) * 100
	return &pct
}

// desktopGoalViewFilled — view + серверный прогресс + id задач цели.
func (d *desktopAPI) desktopGoalViewFilled(ctx context.Context, st teamOSStore, g *workspace.WorkGoal) desktopGoal {
	view := desktopGoalView(g)
	view.Progress = d.goalProgress(ctx, st, g)
	if tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{
		UserID: g.OwnerID, GoalID: g.ID, WorkspaceScope: true,
	}); err == nil {
		view.TaskIDs = make([]string, 0, len(tasks))
		for i := range tasks {
			view.TaskIDs = append(view.TaskIDs, tasks[i].ID)
		}
	}
	return view
}

// ---------------------------------------------------------------------------
// Маршруты
// ---------------------------------------------------------------------------

func (d *desktopAPI) registerTeamOSRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	d.registerTeamOSWorkspaceRoutes(mux, gate)
	d.registerTeamOSGoalRoutes(mux, gate)
	d.registerTeamOSStageRoutes(mux, gate)
	d.registerTeamOSDiscussionRoutes(mux, gate)
	d.registerTeamOSActivityRoutes(mux, gate)
	d.registerTeamOSBudgetRoutes(mux, gate)
	d.registerTeamOSCostRoutes(mux, gate)
	d.registerTeamOSTaskRoutes(mux, gate)
	d.registerTeamOSArtifactRoutes(mux, gate)
	d.registerTeamOSHitlRoutes(mux, gate)
}

// ---- Workspace (§4.3) ----

func (d *desktopAPI) registerTeamOSWorkspaceRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Список доступных workspace: владелец или участник.
	mux.HandleFunc("GET /v1/desktop/workspaces", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		st, hasTeam := d.teamOS()
		projects, err := d.store.ListWorkProjects(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]desktopWorkspace, 0, len(projects))
		for i := range projects {
			p := &projects[i]
			if p.Archived {
				continue
			}
			if p.OwnerID != userID && !(hasTeam && d.canReadWorkspace(ctx, p.ID, userID)) {
				continue
			}
			tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, ProjectID: p.ID, WorkspaceScope: true})
			if err != nil {
				continue
			}
			ws := desktopWorkspace{
				ID: p.ID, Name: p.Name, Purpose: p.Description, OwnerID: p.OwnerID,
				Status: "active", GoalIDs: []string{}, TaskIDs: []string{},
				CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
			}
			done, total := 0, 0
			for j := range tasks {
				ws.TaskIDs = append(ws.TaskIDs, tasks[j].ID)
				if tasks[j].Status != workspace.WorkStatusCancelled && tasks[j].Status != workspace.WorkStatusArchived {
					total++
					if tasks[j].Status == workspace.WorkStatusDone {
						done++
					}
				}
			}
			if total > 0 {
				pct := float32(done) / float32(total) * 100
				ws.Progress = &pct
			}
			if hasTeam {
				if stages, err := st.ListWorkStages(ctx, p.ID, false); err == nil {
					ws.StageIDs = []string{}
					for _, s := range stages {
						ws.StageIDs = append(ws.StageIDs, s.ID)
					}
				}
				if goals, err := st.ListWorkGoals(ctx, workspace.WorkGoalFilter{ProjectID: p.ID}); err == nil {
					for _, g := range goals {
						ws.GoalIDs = append(ws.GoalIDs, g.ID)
					}
				}
			}
			ws.Members = d.projectMembers(ctx, p, tasks)
			out = append(out, ws)
		}
		writeJSON(w, http.StatusOK, map[string]any{"workspaces": out})
	})

	// Создание workspace: создатель — владелец.
	mux.HandleFunc("POST /v1/desktop/workspaces", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd struct {
			Name        string   `json:"name"`
			Description string   `json:"description,omitempty"`
			Tags        []string `json:"tags,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		cmd.Name = strings.TrimSpace(cmd.Name)
		if cmd.Name == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("name is required"))
			return
		}
		writer, hasWriter := d.store.(desktopWorkProjectWriter)
		if !hasWriter {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		project := &workspace.WorkProject{
			ID:          "proj-" + shortID(),
			Name:        cmd.Name,
			Description: cmd.Description,
			OwnerID:     userID,
			Tags:        workspace.NormalizeWorkTags(cmd.Tags),
		}
		if err := writer.CreateWorkProject(req.Context(), project); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(req.Context(), userID, "work_project.created", "work_project", project.ID, map[string]any{"name": project.Name})
		d.recordTeamActivity(req.Context(), &workspace.WorkActivity{
			Kind: "workspace.created", Actor: userID, ProjectID: project.ID,
			Summary: "создан workspace: " + project.Name,
			Payload: mustJSON(map[string]any{"workspace_id": project.ID, "title": project.Name}),
		})
		d.emitDesktopEvent(req.Context(), userID, "workspaces.changed", project.ID, map[string]any{
			"entity": "workspace", "workspace_id": project.ID, "action": "created",
		})
		// P1 (docs/entity-model.md §9): warn when the workspace name collides
		// with an existing classic project (the «two Omni» stand incident).
		warnings := projectNameConflictWarnings(req.Context(), d.store, cmd.Name)
		resp := map[string]any{"workspace_id": project.ID, "name": project.Name}
		if len(warnings) > 0 {
			resp["warnings"] = warnings
		}
		writeJSON(w, http.StatusCreated, resp)
	})

	// Изменение метаданных / архивирование: владелец (§4.3).
	mux.HandleFunc("PATCH /v1/desktop/workspaces/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		project, ok := d.visibleWorkspace(ctx, req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if !d.canWriteWorkspace(ctx, project.ID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can modify it"))
			return
		}
		var cmd struct {
			Name        string `json:"name,omitempty"`
			Description string `json:"description,omitempty"`
			Archived    *bool  `json:"archived,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		changed := false
		if name := strings.TrimSpace(cmd.Name); name != "" && name != project.Name {
			project.Name = name
			changed = true
		}
		if cmd.Description != "" && cmd.Description != project.Description {
			project.Description = cmd.Description
			changed = true
		}
		if cmd.Archived != nil && *cmd.Archived != project.Archived {
			project.Archived = *cmd.Archived
			changed = true
		}
		if !changed {
			writeJSON(w, http.StatusOK, map[string]any{"workspace_id": project.ID, "unchanged": true})
			return
		}
		writer, hasWriter := d.store.(desktopWorkProjectWriter)
		if !hasWriter {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		if err := writer.UpdateWorkProject(ctx, project); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_project.updated", "work_project", project.ID, map[string]any{"archived": project.Archived})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "workspace.updated", Actor: userID, ProjectID: project.ID,
			Summary: "изменён workspace: " + project.Name,
			Payload: mustJSON(map[string]any{"workspace_id": project.ID, "archived": project.Archived}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", project.ID, map[string]any{
			"entity": "workspace", "workspace_id": project.ID, "action": "updated",
		})
		writeJSON(w, http.StatusOK, map[string]any{"workspace_id": project.ID, "archived": project.Archived})
	})

	// Состав участников (§4.2): чтение — владелец/участник.
	mux.HandleFunc("GET /v1/desktop/workspaces/{id}/members", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		roster, err := st.ListWorkProjectMembers(ctx, projectID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		names := d.userNames(ctx)
		out := make([]desktopWorkspaceMember, 0, len(roster))
		for _, m := range roster {
			m.DisplayName = names[m.UserID]
			out = append(out, desktopWorkspaceMember{PersonID: m.UserID, Role: m.Role, DisplayName: m.DisplayName})
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": out})
	})

	// Добавление участника: владелец.
	mux.HandleFunc("POST /v1/desktop/workspaces/{id}/members", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if !d.canWriteWorkspace(ctx, projectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can manage members"))
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		var cmd struct {
			UserID string `json:"user_id"`
			Role   string `json:"role,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		cmd.UserID = strings.TrimSpace(cmd.UserID)
		if cmd.UserID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("user_id is required"))
			return
		}
		if _, err := d.store.GetUser(ctx, cmd.UserID); err != nil {
			writeError(w, workOSErrStatus(err), workOSInvalid("user_id: user not found"))
			return
		}
		m := &workspace.WorkProjectMember{ProjectID: projectID, UserID: cmd.UserID, Role: cmd.Role, CreatedBy: userID}
		if err := st.AddWorkProjectMember(ctx, m); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_project.member_added", "work_project", projectID, map[string]any{"user_id": cmd.UserID, "role": m.Role})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "workspace.member_added", Actor: userID, ProjectID: projectID,
			Summary: "участник добавлен в workspace: " + cmd.UserID,
			Payload: mustJSON(map[string]any{"workspace_id": projectID, "user_id": cmd.UserID, "role": m.Role}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", projectID, map[string]any{
			"entity": "workspace", "workspace_id": projectID, "action": "member_added", "user_id": cmd.UserID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"member": m})
	})

	// Удаление участника: владелец.
	mux.HandleFunc("DELETE /v1/desktop/workspaces/{id}/members/{userID}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		project, ok := d.visibleWorkspace(ctx, projectID, userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if !d.canWriteWorkspace(ctx, projectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can manage members"))
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		member := req.PathValue("userID")
		if member == project.OwnerID {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("the workspace owner cannot be removed"))
			return
		}
		if err := st.RemoveWorkProjectMember(ctx, projectID, member); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_project.member_removed", "work_project", projectID, map[string]any{"user_id": member})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "workspace.member_removed", Actor: userID, ProjectID: projectID,
			Summary: "участник исключён из workspace: " + member,
			Payload: mustJSON(map[string]any{"workspace_id": projectID, "user_id": member}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", projectID, map[string]any{
			"entity": "workspace", "workspace_id": projectID, "action": "member_removed", "user_id": member,
		})
		writeJSON(w, http.StatusOK, map[string]any{"removed": true})
	})

	// Сводная проекция workspace (§14.1).
	mux.HandleFunc("GET /v1/desktop/workspaces/{id}/overview", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		overview, status, err := d.workspaceOverview(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, overview)
	})

	// Граф зависимостей задач workspace (§7.3).
	mux.HandleFunc("GET /v1/desktop/workspaces/{id}/dependencies", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		deps, ok := d.store.(desktopDependencyStore)
		if !ok {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, ProjectID: projectID, WorkspaceScope: true})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		edges := []workspace.WorkTaskDependency{}
		seen := map[string]bool{}
		for i := range tasks {
			rows, err := deps.ListWorkTaskDependencies(ctx, tasks[i].ID)
			if err != nil {
				continue
			}
			for _, e := range rows {
				key := e.TaskID + "\x00" + e.LinkedTaskID + "\x00" + e.Kind
				if seen[key] {
					continue
				}
				seen[key] = true
				edges = append(edges, e)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"edges": edges})
	})

	// Этапы workspace (§8.3): список и создание.
	mux.HandleFunc("GET /v1/desktop/workspaces/{id}/stages", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		includeArchived := req.URL.Query().Get("include_archived") == "true"
		stages, err := st.ListWorkStages(ctx, projectID, includeArchived)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"stages": stages})
	})

	mux.HandleFunc("POST /v1/desktop/workspaces/{id}/stages", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if !d.canWriteWorkspace(ctx, projectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can create stages"))
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		var cmd struct {
			Title         string     `json:"title"`
			Description   string     `json:"description,omitempty"`
			GoalID        string     `json:"goal_id,omitempty"`
			Position      int        `json:"position,omitempty"`
			EntryCriteria []string   `json:"entry_criteria,omitempty"`
			ExitCriteria  []string   `json:"exit_criteria,omitempty"`
			StartsAt      *time.Time `json:"starts_at,omitempty"`
			EndsAt        *time.Time `json:"ends_at,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		cmd.Title = strings.TrimSpace(cmd.Title)
		if cmd.Title == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("title is required"))
			return
		}
		goalID := strings.TrimSpace(cmd.GoalID)
		if goalID != "" {
			goal, err := st.GetWorkGoal(ctx, goalID)
			if err != nil || goal.ProjectID != projectID {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid("goal_id: goal not found in this workspace"))
				return
			}
		}
		stage := &workspace.WorkStage{
			ID:            newTeamOSID("stage"),
			ProjectID:     projectID,
			GoalID:        goalID,
			Title:         cmd.Title,
			Description:   cmd.Description,
			Position:      cmd.Position,
			Status:        "planned",
			EntryCriteria: cmd.EntryCriteria,
			ExitCriteria:  cmd.ExitCriteria,
			StartsAt:      cmd.StartsAt,
			EndsAt:        cmd.EndsAt,
			CreatedBy:     userID,
		}
		if err := st.CreateWorkStage(ctx, stage); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_stage.created", "work_stage", stage.ID, map[string]any{"workspace_id": projectID, "title": stage.Title})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "stage.created", Actor: userID, ProjectID: projectID, TaskID: "", GoalID: goalID,
			Summary: "создан этап: " + stage.Title,
			Payload: mustJSON(map[string]any{"stage_id": stage.ID, "title": stage.Title}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", projectID, map[string]any{
			"entity": "stage", "workspace_id": projectID, "stage_id": stage.ID, "action": "created",
		})
		writeJSON(w, http.StatusCreated, map[string]any{"stage": stage})
	})

	// Изменение порядка этапов (§8.3): порядок = позиция в списке id.
	mux.HandleFunc("POST /v1/desktop/workspaces/{id}/stages/reorder", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		projectID := req.PathValue("id")
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if !d.canWriteWorkspace(ctx, projectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can reorder stages"))
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		var cmd struct {
			StageIDs []string `json:"stage_ids"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		if len(cmd.StageIDs) == 0 {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("stage_ids is required"))
			return
		}
		for i, id := range cmd.StageIDs {
			stage, err := st.GetWorkStage(ctx, strings.TrimSpace(id))
			if err != nil || stage.ProjectID != projectID {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid("stage_ids: stage not found in this workspace"))
				return
			}
			stage.Position = i
			if err := st.UpdateWorkStage(ctx, stage); err != nil {
				writeError(w, workOSErrStatus(err), err)
				return
			}
		}
		stages, _ := st.ListWorkStages(ctx, projectID, false)
		_ = d.store.RecordAccessAudit(ctx, userID, "work_stage.reordered", "work_stage", projectID, map[string]any{"count": len(cmd.StageIDs)})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", projectID, map[string]any{
			"entity": "stage", "workspace_id": projectID, "action": "reordered",
		})
		writeJSON(w, http.StatusOK, map[string]any{"stages": stages})
	})
}

// workOSInvalidStatus удалён: для отсутствующих сущностей используется
// workOSErrStatus (workspace.ErrNotFound → 404).

// ---- Goals (§5.3) ----

func (d *desktopAPI) registerTeamOSGoalRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Список целей workspace.
	mux.HandleFunc("GET /v1/desktop/goals", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		q := req.URL.Query()
		projectID := strings.TrimSpace(q.Get("workspace_id"))
		if projectID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("workspace_id is required"))
			return
		}
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			// Стор без Team OS: легаси saga-only цели.
			goals := []desktopGoal{}
			if d.sagas != nil {
				for _, saga := range d.sagas(ctx, projectID) {
					if saga.ID == "" {
						continue
					}
					goals = append(goals, desktopGoal{
						ID: saga.ID, WorkspaceID: projectID, Title: saga.Title,
						Description: saga.Goal, Status: "active", SagaID: saga.ID,
						UpdatedAt: time.Now().UTC(),
					})
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"goals": goals})
			return
		}
		filter := workspace.WorkGoalFilter{ProjectID: projectID}
		if status := strings.TrimSpace(q.Get("status")); status != "" {
			filter.Statuses = strings.Split(status, ",")
		}
		if q.Get("include_archived") == "true" {
			filter.IncludeArchived = true
		}
		goals, err := st.ListWorkGoals(ctx, filter)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]desktopGoal, 0, len(goals))
		for i := range goals {
			out = append(out, d.desktopGoalViewFilled(ctx, st, &goals[i]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"goals": out})
	})

	// Создание цели (§5.3): рабочая модель work_goal + событие saga.registered
	// для исполнительного представления (обратная совместимость с легаси-клиентами).
	mux.HandleFunc("POST /v1/desktop/goals", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		var cmd struct {
			WorkspaceID  string                       `json:"workspace_id"`
			Title        string                       `json:"title"`
			Description  string                       `json:"description,omitempty"`
			OwnerID      string                       `json:"owner_id,omitempty"`
			Priority     string                       `json:"priority,omitempty"`
			DueAt        *time.Time                   `json:"due_at,omitempty"`
			ParentGoalID string                       `json:"parent_goal_id,omitempty"`
			TaskID       string                       `json:"task_id,omitempty"`
			ProgressKind string                       `json:"progress_kind,omitempty"`
			Progress     *float64                     `json:"progress,omitempty"`
			Criteria     []workspace.WorkGoalCriterion `json:"criteria,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		cmd.Title = strings.TrimSpace(cmd.Title)
		cmd.WorkspaceID = strings.TrimSpace(cmd.WorkspaceID)
		if cmd.Title == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("title is required"))
			return
		}
		if cmd.WorkspaceID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("workspace_id is required"))
			return
		}
		project, ok := d.visibleWorkspace(ctx, cmd.WorkspaceID, userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		// Мутации workspace-объектов — владелец (§15); владелец цели по
		// умолчанию — создатель.
		if !d.canWriteWorkspace(ctx, project.ID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can create goals"))
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			d.legacyCreateGoal(w, req, userID, cmd.Title, cmd.Description, project.ID, cmd.TaskID)
			return
		}
		criteria, err := workspace.NormalizeGoalCriteria(cmd.Criteria)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid(err.Error()))
			return
		}
		ownerID := strings.TrimSpace(cmd.OwnerID)
		if ownerID == "" {
			ownerID = userID
		}
		if _, err := d.store.GetUser(ctx, ownerID); err != nil {
			writeError(w, workOSErrStatus(err), workOSInvalid("owner_id: user not found"))
			return
		}
		goalID := newTeamOSID("goal")
		// Саг-идентификатор исполнительного представления: детерминированный
		// от названия и сида (как легаси-путь).
		seed := strings.TrimSpace(cmd.TaskID)
		if seed == "" {
			seed = goalID
		}
		sagaID := agent.SagaID(cmd.Title, seed)
		goal := &workspace.WorkGoal{
			ID:           goalID,
			ProjectID:    project.ID,
			ParentGoalID: strings.TrimSpace(cmd.ParentGoalID),
			SagaID:       sagaID,
			Title:        cmd.Title,
			Description:  cmd.Description,
			OwnerID:      ownerID,
			Status:       workspace.NormalizeGoalStatus(""),
			Priority:     cmd.Priority,
			DueAt:        cmd.DueAt,
			ProgressKind: cmd.ProgressKind,
			Progress:     cmd.Progress,
			Criteria:     criteria,
			CreatedBy:    userID,
		}
		if goal.ParentGoalID != "" {
			parent, err := st.GetWorkGoal(ctx, goal.ParentGoalID)
			if err != nil || parent.ProjectID != project.ID {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid("parent_goal_id: goal not found in this workspace"))
				return
			}
		}
		if err := st.CreateWorkGoal(ctx, goal); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		data := map[string]any{"saga_id": sagaID, "title": cmd.Title, "origin": "human-ui", "actor_id": userID, "goal_id": goalID}
		if cmd.Description != "" {
			data["goal"] = cmd.Description
		}
		if cmd.TaskID != "" {
			data["task_id"] = cmd.TaskID
		}
		if err := emitSagaLifecycleEvent(ctx, d.events, "saga.registered", sagaID, project.ID, cmd.TaskID, userID, data); err != nil {
			d.log.Warn("teamos: saga.registered failed", "goal_id", goalID, "err", err)
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_goal.created", "work_goal", goalID, map[string]any{"workspace_id": project.ID, "title": goal.Title})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "goal.created", Actor: userID, ProjectID: project.ID, GoalID: goalID,
			Summary: "создана цель: " + goal.Title,
			Payload: mustJSON(map[string]any{"goal_id": goalID, "title": goal.Title, "saga_id": sagaID}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", project.ID, map[string]any{
			"entity": "goal", "workspace_id": project.ID, "goal_id": goalID, "action": "created",
		})
		writeJSON(w, http.StatusCreated, map[string]any{"goal": d.desktopGoalViewFilled(ctx, st, goal)})
	})

	// Чтение цели.
	mux.HandleFunc("GET /v1/desktop/goals/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		goal, st, status, err := d.visibleGoal(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"goal": d.desktopGoalViewFilled(req.Context(), st, goal)})
	})

	// Изменение цели: владелец workspace или владелец цели.
	mux.HandleFunc("PATCH /v1/desktop/goals/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		goal, st, status, err := d.visibleGoal(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, goal.ProjectID, userID) && goal.OwnerID != userID {
			writeError(w, http.StatusForbidden, errors.New("only the workspace or goal owner can modify it"))
			return
		}
		var cmd struct {
			Title        string                       `json:"title,omitempty"`
			Description  *string                      `json:"description,omitempty"`
			OwnerID      string                       `json:"owner_id,omitempty"`
			Priority     string                       `json:"priority,omitempty"`
			DueAt        *time.Time                   `json:"due_at,omitempty"`
			ParentGoalID *string                      `json:"parent_goal_id,omitempty"`
			ProgressKind string                       `json:"progress_kind,omitempty"`
			Progress     *float64                     `json:"progress,omitempty"`
			Criteria     *[]workspace.WorkGoalCriterion `json:"criteria,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		if title := strings.TrimSpace(cmd.Title); title != "" {
			goal.Title = title
		}
		if cmd.Description != nil {
			goal.Description = *cmd.Description
		}
		if owner := strings.TrimSpace(cmd.OwnerID); owner != "" {
			if _, err := d.store.GetUser(ctx, owner); err != nil {
				writeError(w, workOSErrStatus(err), workOSInvalid("owner_id: user not found"))
				return
			}
			goal.OwnerID = owner
		}
		if cmd.Priority != "" {
			goal.Priority = cmd.Priority
		}
		if cmd.DueAt != nil {
			goal.DueAt = cmd.DueAt
		}
		if cmd.ParentGoalID != nil {
			parent := strings.TrimSpace(*cmd.ParentGoalID)
			if parent == goal.ID {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid("parent_goal_id: a goal cannot be its own parent"))
				return
			}
			if parent != "" {
				p, err := st.GetWorkGoal(ctx, parent)
				if err != nil || p.ProjectID != goal.ProjectID {
					writeError(w, http.StatusUnprocessableEntity, workOSInvalid("parent_goal_id: goal not found in this workspace"))
					return
				}
			}
			goal.ParentGoalID = parent
		}
		if cmd.ProgressKind != "" {
			goal.ProgressKind = cmd.ProgressKind
		}
		if cmd.Progress != nil {
			goal.Progress = cmd.Progress
		}
		if cmd.Criteria != nil {
			criteria, err := workspace.NormalizeGoalCriteria(*cmd.Criteria)
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid(err.Error()))
				return
			}
			goal.Criteria = criteria
		}
		if err := st.UpdateWorkGoal(ctx, goal); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_goal.updated", "work_goal", goal.ID, map[string]any{"title": goal.Title})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "goal.updated", Actor: userID, ProjectID: goal.ProjectID, GoalID: goal.ID,
			Summary: "изменена цель: " + goal.Title,
			Payload: mustJSON(map[string]any{"goal_id": goal.ID, "title": goal.Title}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", goal.ProjectID, map[string]any{
			"entity": "goal", "workspace_id": goal.ProjectID, "goal_id": goal.ID, "action": "updated",
		})
		writeJSON(w, http.StatusOK, map[string]any{"goal": d.desktopGoalViewFilled(ctx, st, goal)})
	})

	// Архивирование цели.
	mux.HandleFunc("DELETE /v1/desktop/goals/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		goal, st, status, err := d.visibleGoal(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, goal.ProjectID, userID) && goal.OwnerID != userID {
			writeError(w, http.StatusForbidden, errors.New("only the workspace or goal owner can archive it"))
			return
		}
		goal.Archived = true
		if err := st.UpdateWorkGoal(ctx, goal); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_goal.archived", "work_goal", goal.ID, nil)
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "goal.archived", Actor: userID, ProjectID: goal.ProjectID, GoalID: goal.ID,
			Summary: "архивирована цель: " + goal.Title,
			Payload: mustJSON(map[string]any{"goal_id": goal.ID}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", goal.ProjectID, map[string]any{
			"entity": "goal", "workspace_id": goal.ProjectID, "goal_id": goal.ID, "action": "archived",
		})
		writeJSON(w, http.StatusOK, map[string]any{"archived": true})
	})

	// Смена состояния цели (§5.3): валидный переход или 422.
	mux.HandleFunc("POST /v1/desktop/goals/{id}/status", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		goal, st, status, err := d.visibleGoal(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, goal.ProjectID, userID) && goal.OwnerID != userID {
			writeError(w, http.StatusForbidden, errors.New("only the workspace or goal owner can change its status"))
			return
		}
		var cmd struct {
			Status string `json:"status"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		to := workspace.NormalizeGoalStatus(cmd.Status)
		if !workspace.GoalStatusTransition(goal.Status, to) {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid(
				"transition "+goal.Status+" → "+to+" is not allowed"))
			return
		}
		old := goal.Status
		goal.Status = to
		if err := st.UpdateWorkGoal(ctx, goal); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_goal.status_changed", "work_goal", goal.ID, map[string]any{"from": old, "to": to})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "goal.status_changed", Actor: userID, ProjectID: goal.ProjectID, GoalID: goal.ID,
			Summary: "статус цели: " + old + " → " + to,
			Payload: mustJSON(map[string]any{"goal_id": goal.ID, "from": old, "to": to}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", goal.ProjectID, map[string]any{
			"entity": "goal", "workspace_id": goal.ProjectID, "goal_id": goal.ID, "action": "status_changed",
			"from": old, "to": to,
		})
		writeJSON(w, http.StatusOK, map[string]any{"goal": d.desktopGoalViewFilled(ctx, st, goal)})
	})

	// История изменений цели (§5.3): лента активности по цели.
	mux.HandleFunc("GET /v1/desktop/goals/{id}/history", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		goal, _, status, err := d.visibleGoal(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		items, _, err := d.activityPage(ctx, workspace.WorkActivityFilter{
			GoalID: goal.ID, BeforeID: workspace.ParseActivityCursor(req.URL.Query().Get("cursor")),
			Limit: parseTeamOSLimit(req.URL.Query().Get("limit"), 50, 200),
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})

	// Сводная проекция цели (§14.2).
	mux.HandleFunc("GET /v1/desktop/goals/{id}/overview", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		overview, status, err := d.goalOverview(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, overview)
	})
}

// visibleGoal — чтение цели с проверкой доступа к workspace (§15).
func (d *desktopAPI) visibleGoal(ctx context.Context, userID, goalID string) (*workspace.WorkGoal, teamOSStore, int, error) {
	st, hasTeam := d.teamOS()
	if !hasTeam {
		return nil, nil, http.StatusNotImplemented, teamOSUnavailable()
	}
	goal, err := st.GetWorkGoal(ctx, goalID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return nil, nil, http.StatusNotFound, workspace.ErrNotFound
		}
		return nil, nil, http.StatusInternalServerError, err
	}
	if !d.canReadWorkspace(ctx, goal.ProjectID, userID) {
		return nil, nil, http.StatusNotFound, workspace.ErrNotFound
	}
	return goal, st, http.StatusOK, nil
}

// legacyCreateGoal — легаси-путь (только сага) для сторов без Team OS.
// Сохранён со старого POST /v1/desktop/goals, чтобы существующие клиенты и
// тесты не ломались.
func (d *desktopAPI) legacyCreateGoal(w http.ResponseWriter, req *http.Request, userID, title, description, projectID, taskID string) {
	ctx := req.Context()
	seed := strings.TrimSpace(taskID)
	if seed == "" {
		seed = fmt.Sprintf("%s\x00%s\x00%d", title, userID, time.Now().UnixNano())
	}
	sagaID := agent.SagaID(title, seed)
	data := map[string]any{"saga_id": sagaID, "title": title, "origin": "human-ui", "actor_id": userID}
	if description != "" {
		data["goal"] = description
	}
	if taskID != "" {
		data["task_id"] = taskID
	}
	if err := emitSagaLifecycleEvent(ctx, d.events, "saga.registered", sagaID, projectID, taskID, userID, data); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("recording the goal failed: %w", err))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"goal": desktopGoal{
		ID:          sagaID,
		WorkspaceID: projectID,
		Title:       title,
		Description: description,
		Status:      "active",
		SagaID:      sagaID,
		UpdatedAt:   time.Now().UTC(),
	}})
}

// ---- Stages (§8.3, item-level) ----

func (d *desktopAPI) registerTeamOSStageRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Изменение этапа: владелец workspace.
	mux.HandleFunc("PATCH /v1/desktop/stages/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		stage, st, status, err := d.visibleStage(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, stage.ProjectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can modify stages"))
			return
		}
		var cmd struct {
			Title         string     `json:"title,omitempty"`
			Description   *string    `json:"description,omitempty"`
			GoalID        *string    `json:"goal_id,omitempty"`
			Position      *int       `json:"position,omitempty"`
			Status        string     `json:"status,omitempty"`
			EntryCriteria *[]string  `json:"entry_criteria,omitempty"`
			ExitCriteria  *[]string  `json:"exit_criteria,omitempty"`
			StartsAt      *time.Time `json:"starts_at,omitempty"`
			EndsAt        *time.Time `json:"ends_at,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		if title := strings.TrimSpace(cmd.Title); title != "" {
			stage.Title = title
		}
		if cmd.Description != nil {
			stage.Description = *cmd.Description
		}
		if cmd.GoalID != nil {
			goalID := strings.TrimSpace(*cmd.GoalID)
			if goalID != "" {
				goal, err := st.GetWorkGoal(ctx, goalID)
				if err != nil || goal.ProjectID != stage.ProjectID {
					writeError(w, http.StatusUnprocessableEntity, workOSInvalid("goal_id: goal not found in this workspace"))
					return
				}
			}
			stage.GoalID = goalID
		}
		if cmd.Position != nil {
			stage.Position = *cmd.Position
		}
		if cmd.Status != "" {
			if !workspace.StageStatusTransition(stage.Status, workspace.NormalizeStageStatus(cmd.Status)) {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid(
					"transition "+stage.Status+" → "+workspace.NormalizeStageStatus(cmd.Status)+" is not allowed; use /transition"))
				return
			}
			stage.Status = workspace.NormalizeStageStatus(cmd.Status)
		}
		if cmd.EntryCriteria != nil {
			stage.EntryCriteria = *cmd.EntryCriteria
		}
		if cmd.ExitCriteria != nil {
			stage.ExitCriteria = *cmd.ExitCriteria
		}
		if cmd.StartsAt != nil {
			stage.StartsAt = cmd.StartsAt
		}
		if cmd.EndsAt != nil {
			stage.EndsAt = cmd.EndsAt
		}
		if err := st.UpdateWorkStage(ctx, stage); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_stage.updated", "work_stage", stage.ID, nil)
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "stage.updated", Actor: userID, ProjectID: stage.ProjectID, GoalID: stage.GoalID,
			Summary: "изменён этап: " + stage.Title,
			Payload: mustJSON(map[string]any{"stage_id": stage.ID}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", stage.ProjectID, map[string]any{
			"entity": "stage", "workspace_id": stage.ProjectID, "stage_id": stage.ID, "action": "updated",
		})
		writeJSON(w, http.StatusOK, map[string]any{"stage": stage})
	})

	// Архивирование этапа.
	mux.HandleFunc("DELETE /v1/desktop/stages/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		stage, st, status, err := d.visibleStage(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, stage.ProjectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can archive stages"))
			return
		}
		stage.Archived = true
		if err := st.UpdateWorkStage(ctx, stage); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_stage.archived", "work_stage", stage.ID, nil)
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "stage.archived", Actor: userID, ProjectID: stage.ProjectID,
			Summary: "архивирован этап: " + stage.Title,
			Payload: mustJSON(map[string]any{"stage_id": stage.ID}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", stage.ProjectID, map[string]any{
			"entity": "stage", "workspace_id": stage.ProjectID, "stage_id": stage.ID, "action": "archived",
		})
		writeJSON(w, http.StatusOK, map[string]any{"archived": true})
	})

	// Переход состояния этапа (§8.3).
	mux.HandleFunc("POST /v1/desktop/stages/{id}/transition", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		stage, st, status, err := d.visibleStage(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, stage.ProjectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can transition stages"))
			return
		}
		var cmd struct {
			Status string `json:"status"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		to := workspace.NormalizeStageStatus(cmd.Status)
		if !workspace.StageStatusTransition(stage.Status, to) {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid(
				"transition "+stage.Status+" → "+to+" is not allowed"))
			return
		}
		old := stage.Status
		stage.Status = to
		if err := st.UpdateWorkStage(ctx, stage); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_stage.transitioned", "work_stage", stage.ID, map[string]any{"from": old, "to": to})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "stage.transitioned", Actor: userID, ProjectID: stage.ProjectID, GoalID: stage.GoalID,
			Summary: "переход этапа: " + old + " → " + to,
			Payload: mustJSON(map[string]any{"stage_id": stage.ID, "from": old, "to": to}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", stage.ProjectID, map[string]any{
			"entity": "stage", "workspace_id": stage.ProjectID, "stage_id": stage.ID,
			"action": "transitioned", "from": old, "to": to,
		})
		writeJSON(w, http.StatusOK, map[string]any{"stage": stage})
	})
}

// visibleStage — чтение этапа с проверкой доступа к workspace.
func (d *desktopAPI) visibleStage(ctx context.Context, userID, stageID string) (*workspace.WorkStage, teamOSStore, int, error) {
	st, hasTeam := d.teamOS()
	if !hasTeam {
		return nil, nil, http.StatusNotImplemented, teamOSUnavailable()
	}
	stage, err := st.GetWorkStage(ctx, stageID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return nil, nil, http.StatusNotFound, workspace.ErrNotFound
		}
		return nil, nil, http.StatusInternalServerError, err
	}
	if !d.canReadWorkspace(ctx, stage.ProjectID, userID) {
		return nil, nil, http.StatusNotFound, workspace.ErrNotFound
	}
	return stage, st, http.StatusOK, nil
}

// ---- Discussions (§9.3) ----

func (d *desktopAPI) registerTeamOSDiscussionRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Список обсуждений в контексте объекта: workspace_id обязателен как
	// граница доступа (§15: не ограничиваться проверкой при выдаче списка).
	mux.HandleFunc("GET /v1/desktop/discussions", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		q := req.URL.Query()
		projectID := strings.TrimSpace(q.Get("workspace_id"))
		if projectID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("workspace_id is required"))
			return
		}
		if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		filter := workspace.WorkDiscussionFilter{ProjectID: projectID}
		filter.GoalID = strings.TrimSpace(q.Get("goal_id"))
		filter.TaskID = strings.TrimSpace(q.Get("task_id"))
		filter.ArtifactID = strings.TrimSpace(q.Get("artifact_id"))
		filter.State = strings.TrimSpace(q.Get("state"))
		discussions, err := st.ListWorkDiscussions(ctx, filter)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]workspace.WorkDiscussion, 0, len(discussions))
		for i := range discussions {
			dd := &discussions[i]
			if n, err := st.CountWorkDiscussionMessages(ctx, dd.ID); err == nil {
				dd.MessageCount = n
			}
			out = append(out, *dd)
		}
		writeJSON(w, http.StatusOK, map[string]any{"discussions": out})
	})

	// Создание обсуждения: владелец или участник workspace (§9.3 — командная
	// поверхность; писать могут участники).
	mux.HandleFunc("POST /v1/desktop/discussions", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		var cmd struct {
			WorkspaceID string `json:"workspace_id"`
			GoalID      string `json:"goal_id,omitempty"`
			TaskID      string `json:"task_id,omitempty"`
			ArtifactID  string `json:"artifact_id,omitempty"`
			Title       string `json:"title"`
			Body        string `json:"body,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		cmd.Title = strings.TrimSpace(cmd.Title)
		cmd.WorkspaceID = strings.TrimSpace(cmd.WorkspaceID)
		if cmd.Title == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("title is required"))
			return
		}
		if _, ok := d.visibleWorkspace(ctx, cmd.WorkspaceID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		dd := &workspace.WorkDiscussion{
			ID:         newTeamOSID("disc"),
			ProjectID:  cmd.WorkspaceID,
			GoalID:     strings.TrimSpace(cmd.GoalID),
			TaskID:     strings.TrimSpace(cmd.TaskID),
			ArtifactID: strings.TrimSpace(cmd.ArtifactID),
			Title:      cmd.Title,
			CreatedBy:  userID,
		}
		if err := st.CreateWorkDiscussion(ctx, dd); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		if body := strings.TrimSpace(cmd.Body); body != "" {
			msg := &workspace.WorkDiscussionMessage{
				DiscussionID: dd.ID, AuthorID: userID, AuthorKind: "human", Body: body,
			}
			if err := st.CreateWorkDiscussionMessage(ctx, msg); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			dd.MessageCount = 1
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_discussion.created", "work_discussion", dd.ID, map[string]any{"workspace_id": dd.ProjectID, "title": dd.Title})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "discussion.created", Actor: userID, ProjectID: dd.ProjectID,
			GoalID: dd.GoalID, TaskID: dd.TaskID, ArtifactID: dd.ArtifactID, DiscussionID: dd.ID,
			Summary: "открыто обсуждение: " + dd.Title,
			Payload: mustJSON(map[string]any{"discussion_id": dd.ID, "title": dd.Title}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", dd.ProjectID, map[string]any{
			"entity": "discussion", "workspace_id": dd.ProjectID, "discussion_id": dd.ID, "action": "created",
		})
		writeJSON(w, http.StatusCreated, map[string]any{"discussion": dd})
	})

	// Чтение обсуждения.
	mux.HandleFunc("GET /v1/desktop/discussions/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		dd, st, status, err := d.visibleDiscussion(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if n, err := st.CountWorkDiscussionMessages(ctx, dd.ID); err == nil {
			dd.MessageCount = n
		}
		writeJSON(w, status, map[string]any{"discussion": dd})
	})

	// Переименование: автор или владелец workspace.
	mux.HandleFunc("PATCH /v1/desktop/discussions/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		dd, st, status, err := d.visibleDiscussion(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if dd.CreatedBy != userID && !d.canWriteWorkspace(ctx, dd.ProjectID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the author or workspace owner can rename it"))
			return
		}
		var cmd struct {
			Title string `json:"title"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		title := strings.TrimSpace(cmd.Title)
		if title == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("title is required"))
			return
		}
		dd.Title = title
		if err := st.UpdateWorkDiscussion(ctx, dd); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", dd.ProjectID, map[string]any{
			"entity": "discussion", "workspace_id": dd.ProjectID, "discussion_id": dd.ID, "action": "updated",
		})
		writeJSON(w, http.StatusOK, map[string]any{"discussion": dd})
	})

	// Сообщения обсуждения (§9.3): пагинация назад по before.
	mux.HandleFunc("GET /v1/desktop/discussions/{id}/messages", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		dd, st, status, err := d.visibleDiscussion(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		q := req.URL.Query()
		before, _ := strconv.ParseInt(strings.TrimSpace(q.Get("before")), 10, 64)
		messages, err := st.ListWorkDiscussionMessages(ctx, dd.ID,
			parseTeamOSLimit(q.Get("limit"), 100, 200), before)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
	})

	// Отправка сообщения: владелец или участник workspace.
	mux.HandleFunc("POST /v1/desktop/discussions/{id}/messages", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		dd, st, status, err := d.visibleDiscussion(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		var cmd struct {
			Body       string `json:"body"`
			AuthorKind string `json:"author_kind,omitempty"` // human | agent
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		if dd.State == workspace.DiscussionClosed {
			writeError(w, http.StatusConflict, errors.New("the discussion is closed"))
			return
		}
		body := strings.TrimSpace(cmd.Body)
		if body == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("body is required"))
			return
		}
		authorKind := cmd.AuthorKind
		if authorKind != "agent" {
			authorKind = "human"
		}
		msg := &workspace.WorkDiscussionMessage{
			DiscussionID: dd.ID, AuthorID: userID, AuthorKind: authorKind, Body: body,
		}
		if err := st.CreateWorkDiscussionMessage(ctx, msg); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "discussion.message", Actor: userID, ProjectID: dd.ProjectID,
			GoalID: dd.GoalID, TaskID: dd.TaskID, ArtifactID: dd.ArtifactID, DiscussionID: dd.ID,
			Summary: "сообщение в обсуждении: " + dd.Title,
			Payload: mustJSON(map[string]any{"discussion_id": dd.ID, "message_id": msg.ID}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", dd.ProjectID, map[string]any{
			"entity": "discussion", "workspace_id": dd.ProjectID, "discussion_id": dd.ID, "action": "message",
		})
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
	})

	// Закрытие/переоткрытие: автор или владелец workspace.
	setDiscussionState := func(state string) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			if !gate.Allow(w, req, controlplane.RoleWriter) {
				return
			}
			userID, ok := d.user(req)
			if !ok {
				writeError(w, http.StatusUnauthorized, errUnauthorized)
				return
			}
			ctx := req.Context()
			dd, st, status, err := d.visibleDiscussion(ctx, userID, req.PathValue("id"))
			if err != nil {
				writeError(w, status, err)
				return
			}
			if dd.CreatedBy != userID && !d.canWriteWorkspace(ctx, dd.ProjectID, userID) {
				writeError(w, http.StatusForbidden, errors.New("only the author or workspace owner can change the state"))
				return
			}
			dd.State = state
			if err := st.UpdateWorkDiscussion(ctx, dd); err != nil {
				writeError(w, workOSErrStatus(err), err)
				return
			}
			_ = d.store.RecordAccessAudit(ctx, userID, "work_discussion."+state, "work_discussion", dd.ID, nil)
			kind := "discussion.closed"
			summary := "обсуждение закрыто: " + dd.Title
			if state == workspace.DiscussionOpen {
				kind = "discussion.reopened"
				summary = "обсуждение переоткрыто: " + dd.Title
			}
			d.recordTeamActivity(ctx, &workspace.WorkActivity{
				Kind: kind, Actor: userID, ProjectID: dd.ProjectID,
				GoalID: dd.GoalID, TaskID: dd.TaskID, ArtifactID: dd.ArtifactID, DiscussionID: dd.ID,
				Summary: summary,
				Payload: mustJSON(map[string]any{"discussion_id": dd.ID, "state": state}),
			})
			d.emitDesktopEvent(ctx, userID, "workspaces.changed", dd.ProjectID, map[string]any{
				"entity": "discussion", "workspace_id": dd.ProjectID, "discussion_id": dd.ID, "action": state,
			})
			writeJSON(w, http.StatusOK, map[string]any{"discussion": dd})
		}
	}
	mux.HandleFunc("POST /v1/desktop/discussions/{id}/close", setDiscussionState(workspace.DiscussionClosed))
	mux.HandleFunc("POST /v1/desktop/discussions/{id}/reopen", setDiscussionState(workspace.DiscussionOpen))
}

// visibleDiscussion — чтение обсуждения с проверкой доступа к workspace.
func (d *desktopAPI) visibleDiscussion(ctx context.Context, userID, discussionID string) (*workspace.WorkDiscussion, teamOSStore, int, error) {
	st, hasTeam := d.teamOS()
	if !hasTeam {
		return nil, nil, http.StatusNotImplemented, teamOSUnavailable()
	}
	dd, err := st.GetWorkDiscussion(ctx, discussionID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return nil, nil, http.StatusNotFound, workspace.ErrNotFound
		}
		return nil, nil, http.StatusInternalServerError, err
	}
	if !d.canReadWorkspace(ctx, dd.ProjectID, userID) {
		return nil, nil, http.StatusNotFound, workspace.ErrNotFound
	}
	return dd, st, http.StatusOK, nil
}

// ---- Activity (§10.4) ----

func (d *desktopAPI) registerTeamOSActivityRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/activity", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		q := req.URL.Query()
		projectID := strings.TrimSpace(q.Get("workspace_id"))
		goalID := strings.TrimSpace(q.Get("goal_id"))
		taskID := strings.TrimSpace(q.Get("task_id"))
		if projectID == "" && goalID == "" && taskID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("one of workspace_id, goal_id or task_id is required"))
			return
		}
		// Доступ по самому узкому известному scope: goal/task → их workspace.
		switch {
		case projectID != "":
			if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
		case goalID != "":
			if _, _, status, err := d.visibleGoal(ctx, userID, goalID); err != nil {
				writeError(w, status, err)
				return
			}
		default:
			if _, ok := d.visibleTask(ctx, taskID, userID); !ok {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
		}
		if _, hasTeam := d.teamOS(); !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		filter := workspace.WorkActivityFilter{
			ProjectID: projectID,
			GoalID:    goalID,
			TaskID:    taskID,
			Actor:     strings.TrimSpace(q.Get("actor")),
			BeforeID:  workspace.ParseActivityCursor(q.Get("cursor")),
			SinceID:   workspace.ParseActivityCursor(q.Get("since")),
			Limit:     parseTeamOSLimit(q.Get("limit"), 50, 200),
		}
		if kinds := strings.TrimSpace(q.Get("kinds")); kinds != "" {
			filter.Kinds = strings.Split(kinds, ",")
		}
		if v := strings.TrimSpace(q.Get("from")); v != "" {
			if ts, err := time.Parse(time.RFC3339, v); err == nil {
				filter.From = &ts
			} else {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid("from must be RFC3339"))
				return
			}
		}
		if v := strings.TrimSpace(q.Get("to")); v != "" {
			if ts, err := time.Parse(time.RFC3339, v); err == nil {
				filter.To = &ts
			} else {
				writeError(w, http.StatusUnprocessableEntity, workOSInvalid("to must be RFC3339"))
				return
			}
		}
		items, _, err := d.activityPage(ctx, filter)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})
}

// activityPage — страница ленты в формате ответа {items, next_cursor, has_more}.
func (d *desktopAPI) activityPage(ctx context.Context, filter workspace.WorkActivityFilter) (map[string]any, int64, error) {
	st, hasTeam := d.teamOS()
	if !hasTeam {
		return nil, 0, teamOSUnavailable()
	}
	items, next, err := st.ListWorkActivity(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	resp := map[string]any{
		"items":       items,
		"next_cursor": "",
		"has_more":    false,
	}
	if next > 0 {
		resp["next_cursor"] = strconv.FormatInt(next, 10)
		resp["has_more"] = true
	}
	return resp, next, nil
}

// ---- Budgets (§12.3) ----

func (d *desktopAPI) registerTeamOSBudgetRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Список бюджетов по scope.
	mux.HandleFunc("GET /v1/desktop/budgets", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		q := req.URL.Query()
		scopeKind := strings.TrimSpace(q.Get("scope_kind"))
		scopeID := strings.TrimSpace(q.Get("scope_id"))
		if scopeKind == "" || scopeID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("scope_kind and scope_id are required"))
			return
		}
		workspaceID, status, err := d.scopeWorkspaceID(ctx, scopeKind, scopeID)
		if err != nil {
			writeError(w, status, err)
			return
		}
		if _, ok := d.visibleWorkspace(ctx, workspaceID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		budgets, err := st.ListWorkBudgets(ctx, scopeKind, scopeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"budgets": budgets})
	})

	// Создание бюджета: владелец workspace (стоимостное управление — §12.3).
	mux.HandleFunc("POST /v1/desktop/budgets", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		var cmd struct {
			ScopeKind        string   `json:"scope_kind"`
			ScopeID          string   `json:"scope_id"`
			LimitUSD         *float64 `json:"limit_usd,omitempty"`
			LimitTokens      *int64   `json:"limit_tokens,omitempty"`
			PeriodKind       string   `json:"period_kind,omitempty"`
			WarnThresholdPct int      `json:"warn_threshold_pct,omitempty"`
			OnExceed         string   `json:"on_exceed,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		workspaceID, status, err := d.scopeWorkspaceID(ctx, strings.TrimSpace(cmd.ScopeKind), strings.TrimSpace(cmd.ScopeID))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, workspaceID, userID) {
			writeError(w, http.StatusForbidden, errors.New("only the workspace owner can manage budgets"))
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		b := &workspace.WorkBudget{
			ID:               newTeamOSID("budget"),
			ScopeKind:        cmd.ScopeKind,
			ScopeID:          strings.TrimSpace(cmd.ScopeID),
			LimitUSD:         cmd.LimitUSD,
			LimitTokens:      cmd.LimitTokens,
			PeriodKind:       cmd.PeriodKind,
			OwnerID:          userID,
			WarnThresholdPct: cmd.WarnThresholdPct,
			OnExceed:         cmd.OnExceed,
			CreatedBy:        userID,
		}
		if err := st.CreateWorkBudget(ctx, b); err != nil {
			writeError(w, workOSBudgetErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_budget.created", "work_budget", b.ID, map[string]any{"scope_kind": b.ScopeKind, "scope_id": b.ScopeID})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "budget.created", Actor: userID, ProjectID: workspaceID,
			Summary: "создан бюджет (" + b.ScopeKind + " " + b.ScopeID + ")",
			Payload: mustJSON(map[string]any{"budget_id": b.ID, "scope_kind": b.ScopeKind, "scope_id": b.ScopeID}),
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", workspaceID, map[string]any{
			"entity": "budget", "workspace_id": workspaceID, "budget_id": b.ID, "action": "created",
		})
		writeJSON(w, http.StatusCreated, map[string]any{"budget": b})
	})

	// Изменение бюджета: владелец workspace.
	mux.HandleFunc("PATCH /v1/desktop/budgets/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		b, st, status, err := d.visibleBudget(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, b.OwnerWorkspaceID, userID) && b.OwnerID != userID {
			writeError(w, http.StatusForbidden, errors.New("only the budget owner or workspace owner can modify it"))
			return
		}
		var cmd struct {
			LimitUSD         *float64 `json:"limit_usd,omitempty"`
			LimitTokens      *int64   `json:"limit_tokens,omitempty"`
			PeriodKind       string   `json:"period_kind,omitempty"`
			WarnThresholdPct int      `json:"warn_threshold_pct,omitempty"`
			OnExceed         string   `json:"on_exceed,omitempty"`
			Archived         *bool    `json:"archived,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		if cmd.LimitUSD != nil {
			b.LimitUSD = cmd.LimitUSD
		}
		if cmd.LimitTokens != nil {
			b.LimitTokens = cmd.LimitTokens
		}
		if cmd.PeriodKind != "" {
			b.PeriodKind = cmd.PeriodKind
		}
		if cmd.WarnThresholdPct > 0 {
			b.WarnThresholdPct = cmd.WarnThresholdPct
		}
		if cmd.OnExceed != "" {
			b.OnExceed = cmd.OnExceed
		}
		if cmd.Archived != nil {
			b.Archived = *cmd.Archived
		}
		if err := st.UpdateWorkBudget(ctx, b.WorkBudget); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_budget.updated", "work_budget", b.ID, nil)
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", b.OwnerWorkspaceID, map[string]any{
			"entity": "budget", "workspace_id": b.OwnerWorkspaceID, "budget_id": b.ID, "action": "updated",
		})
		writeJSON(w, http.StatusOK, map[string]any{"budget": b.WorkBudget})
	})

	// Архивирование бюджета.
	mux.HandleFunc("DELETE /v1/desktop/budgets/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		b, st, status, err := d.visibleBudget(ctx, userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		if !d.canWriteWorkspace(ctx, b.OwnerWorkspaceID, userID) && b.OwnerID != userID {
			writeError(w, http.StatusForbidden, errors.New("only the budget owner or workspace owner can archive it"))
			return
		}
		b.Archived = true
		if err := st.UpdateWorkBudget(ctx, b.WorkBudget); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_budget.archived", "work_budget", b.ID, nil)
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", b.OwnerWorkspaceID, map[string]any{
			"entity": "budget", "workspace_id": b.OwnerWorkspaceID, "budget_id": b.ID, "action": "archived",
		})
		writeJSON(w, http.StatusOK, map[string]any{"archived": true})
	})
}

// teamOSBudget is a budget row plus the workspace it belongs to (resolved for
// access checks: scope goal/task → the workspace of that goal/task).
type teamOSBudget struct {
	*workspace.WorkBudget
	OwnerWorkspaceID string
}

func (b *teamOSBudget) MarshalJSON() ([]byte, error) {
	if b.WorkBudget == nil {
		return []byte("null"), nil
	}
	return json.Marshal(b.WorkBudget)
}

// scopeWorkspaceID resolves the workspace behind a budget scope (§12.3):
// workspace → itself, goal → its workspace, task → its project.
func (d *desktopAPI) scopeWorkspaceID(ctx context.Context, scopeKind, scopeID string) (string, int, error) {
	switch workspace.NormalizeBudgetScopeKind(scopeKind) {
	case "workspace":
		return scopeID, http.StatusOK, nil
	case "goal":
		st, hasTeam := d.teamOS()
		if !hasTeam {
			return "", http.StatusNotImplemented, teamOSUnavailable()
		}
		goal, err := st.GetWorkGoal(ctx, scopeID)
		if err != nil {
			return "", http.StatusUnprocessableEntity, workOSInvalid("scope_id: goal not found")
		}
		return goal.ProjectID, http.StatusOK, nil
	case "task":
		task, err := d.store.GetWorkTask(ctx, scopeID)
		if err != nil {
			return "", http.StatusUnprocessableEntity, workOSInvalid("scope_id: task not found")
		}
		if task.ProjectID == "" {
			return "", http.StatusUnprocessableEntity, workOSInvalid("scope_id: task has no workspace")
		}
		return task.ProjectID, http.StatusOK, nil
	default:
		return "", http.StatusUnprocessableEntity, workOSInvalid("scope_kind must be workspace, goal or task")
	}
}

// visibleBudget loads a budget with the workspace resolved and access checked.
func (d *desktopAPI) visibleBudget(ctx context.Context, userID, budgetID string) (*teamOSBudget, teamOSStore, int, error) {
	st, hasTeam := d.teamOS()
	if !hasTeam {
		return nil, nil, http.StatusNotImplemented, teamOSUnavailable()
	}
	b, err := st.GetWorkBudget(ctx, budgetID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return nil, nil, http.StatusNotFound, workspace.ErrNotFound
		}
		return nil, nil, http.StatusInternalServerError, err
	}
	workspaceID, _, wsErr := d.scopeWorkspaceID(ctx, b.ScopeKind, b.ScopeID)
	if wsErr != nil {
		return nil, nil, http.StatusUnprocessableEntity, wsErr
	}
	if !d.canReadWorkspace(ctx, workspaceID, userID) {
		return nil, nil, http.StatusNotFound, workspace.ErrNotFound
	}
	return &teamOSBudget{WorkBudget: b, OwnerWorkspaceID: workspaceID}, st, http.StatusOK, nil
}

// workOSBudgetErrStatus — ошибки валидации бюджета → 422 (CreateWorkBudget
// возвращает простые errors.New, не errWorkOSValidation).
func workOSBudgetErrStatus(err error) int {
	switch {
	case errors.Is(err, workspace.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, workspace.ErrConflict):
		return http.StatusConflict
	default:
		return http.StatusUnprocessableEntity
	}
}

// ---- Cost (§12.4) ----

func (d *desktopAPI) registerTeamOSCostRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/cost/summary", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		q := req.URL.Query()
		scope := strings.TrimSpace(q.Get("scope"))
		scopeID := strings.TrimSpace(q.Get("scope_id"))
		workspaceID, status, err := d.scopeWorkspaceID(ctx, scope, scopeID)
		if err != nil {
			writeError(w, status, err)
			return
		}
		if _, ok := d.visibleWorkspace(ctx, workspaceID, userID); !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		summary, err := d.costSummary(ctx, st, scope, scopeID, workspaceID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, summary)
	})
}

// costSpend — фактические затраты в форме ответа (§12.2: агрегаты считает
// сервер; здесь уже свёрнутые данные журнала стоимости).
type costSpend struct {
	TotalCostUSD          float64    `json:"total_cost_usd"`
	TotalTokens           int        `json:"total_tokens"`
	PromptTokens          int        `json:"prompt_tokens"`
	CompletionTokens      int        `json:"completion_tokens"`
	CachedTokens          int        `json:"cached_tokens"`
	RunCount              int        `json:"run_count"`
	ModelCalls            int        `json:"model_calls"`
	ElapsedMS             int64      `json:"elapsed_ms"`
	ActiveMS              int64      `json:"active_ms"`
	FirstStartedAt        *time.Time `json:"first_started_at,omitempty"`
	LastEndedAt           *time.Time `json:"last_ended_at,omitempty"`
}

func spendFromTotals(prompt, cached, completion, totalTokens int, runCount, modelCalls int, elapsed, active int64, cost float64, first, last *time.Time) costSpend {
	return costSpend{
		TotalCostUSD: cost, TotalTokens: totalTokens, PromptTokens: prompt,
		CompletionTokens: completion, CachedTokens: cached,
		RunCount: runCount, ModelCalls: modelCalls,
		ElapsedMS: elapsed, ActiveMS: active,
		FirstStartedAt: first, LastEndedAt: last,
	}
}

// costSummary собирает фактические затраты + лимиты для scope (§12.4):
// полнота данных — явный complete-флаг, никаких «условных цифр».
func (d *desktopAPI) costSummary(ctx context.Context, st teamOSStore, scope, scopeID, workspaceID string) (map[string]any, error) {
	resp := map[string]any{
		"scope":        scope,
		"scope_id":     scopeID,
		"workspace_id": workspaceID,
		"complete":     false,
		"note":         "",
		"spend":        spendFromTotals(0, 0, 0, 0, 0, 0, 0, 0, 0, nil, nil),
	}
	// Бюджеты — лимитные строки, не зависят от журнала стоимости (§12.4);
	// включаем всегда, даже без данных о тратах.
	if budgets, err := st.ListWorkBudgets(ctx, scope, scopeID); err == nil {
		resp["budgets"] = budgets
	} else {
		resp["budgets"] = []workspace.WorkBudget{}
	}
	if d.cost == nil {
		resp["note"] = "cost journal is not configured"
		return resp, nil
	}
	budget, err := d.cost.ProjectBudgetData(ctx, workspaceID)
	if err != nil {
		resp["note"] = "cost journal query failed: " + err.Error()
		return resp, nil
	}
	switch scope {
	case "workspace":
		resp["complete"] = true
		resp["spend"] = spendFromTotals(
			budget.TotalPromptTokens, budget.TotalCachedTokens, budget.TotalCompletionTokens,
			budget.TotalTokens, budget.RunCount, budget.ModelCalls, budget.ElapsedMS, budget.ActiveMS,
			budget.TotalCostUSD, budget.FirstStartedAt, budget.LastEndedAt)
	case "goal":
		goal, err := st.GetWorkGoal(ctx, scopeID)
		if err != nil {
			return nil, err
		}
		if goal.SagaID != "" {
			for _, saga := range budget.Sagas {
				if saga.SagaID == goal.SagaID {
					resp["complete"] = true
					resp["source"] = "saga"
					resp["spend"] = spendFromTotals(
						saga.TotalPromptTokens, saga.TotalCachedTokens, saga.TotalCompletionTokens,
						saga.TotalTokens, saga.RunCount, saga.ModelCalls, saga.ElapsedMS, saga.ActiveMS,
						saga.TotalCostUSD, saga.FirstStartedAt, saga.LastEndedAt)
					break
				}
			}
		}
		if resp["complete"] != true {
			// Фолбэк: сумма раскаток задач цели (§12.2 — по Task, если сага
			// ещё не создала данных).
			taskIDs := map[string]bool{}
			if tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: goal.OwnerID, GoalID: goal.ID, WorkspaceScope: true}); err == nil {
				for i := range tasks {
					taskIDs[tasks[i].ID] = true
				}
			}
			sum := spendFromTotals(0, 0, 0, 0, 0, 0, 0, 0, 0, nil, nil)
			for _, rollup := range budget.Tasks {
				if taskIDs[rollup.TaskID] {
					resp["complete"] = true
					resp["source"] = "tasks"
					sum.TotalCostUSD += rollup.TotalCostUSD
					sum.TotalTokens += rollup.TotalTokens
					sum.PromptTokens += rollup.TotalPromptTokens
					sum.CompletionTokens += rollup.TotalCompletionTokens
					sum.CachedTokens += rollup.TotalCachedTokens
					sum.RunCount += rollup.RunCount
					sum.ModelCalls += rollup.ModelCalls
					sum.ElapsedMS += rollup.ElapsedMS
					sum.ActiveMS += rollup.ActiveMS
				}
			}
			if resp["complete"] == true {
				resp["spend"] = sum
			}
		}
		if resp["complete"] != true {
			resp["note"] = "no execution data for this goal yet"
			resp["source"] = "none"
		}
	case "task":
		task, err := d.store.GetWorkTask(ctx, scopeID)
		if err != nil {
			return nil, err
		}
		for _, rollup := range budget.Tasks {
			if rollup.TaskID == task.ID {
				resp["complete"] = true
				resp["source"] = "task_rollup"
				resp["spend"] = spendFromTotals(
					rollup.TotalPromptTokens, rollup.TotalCachedTokens, rollup.TotalCompletionTokens,
					rollup.TotalTokens, rollup.RunCount, rollup.ModelCalls, rollup.ElapsedMS, rollup.ActiveMS,
					rollup.TotalCostUSD, rollup.FirstStartedAt, rollup.LastEndedAt)
				break
			}
		}
		if resp["complete"] != true && task.SagaID != "" {
			for _, saga := range budget.Sagas {
				if saga.SagaID == task.SagaID {
					resp["complete"] = true
					resp["source"] = "saga"
					resp["spend"] = spendFromTotals(
						saga.TotalPromptTokens, saga.TotalCachedTokens, saga.TotalCompletionTokens,
						saga.TotalTokens, saga.RunCount, saga.ModelCalls, saga.ElapsedMS, saga.ActiveMS,
						saga.TotalCostUSD, saga.FirstStartedAt, saga.LastEndedAt)
					break
				}
			}
		}
		if resp["complete"] != true {
			resp["note"] = "no execution data for this task yet"
			resp["source"] = "none"
		}
	}
	return resp, nil
}

// ---- Tasks: overview, dependencies, artifact links ----

func (d *desktopAPI) registerTeamOSTaskRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Сводная проекция задачи (§14.3).
	mux.HandleFunc("GET /v1/desktop/tasks/{id}/overview", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		overview, status, err := d.taskOverview(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, overview)
	})

	// Создание связи задач (§7.3): доступ к обеим сущностям, циклы → 409.
	mux.HandleFunc("POST /v1/desktop/tasks/{id}/dependencies", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		task, ok := d.visibleTask(ctx, req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		var cmd struct {
			LinkedTaskID string `json:"linked_task_id"`
			Kind         string `json:"kind"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		linked, ok := d.visibleTask(ctx, strings.TrimSpace(cmd.LinkedTaskID), userID)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("linked_task_id: task not found or not accessible"))
			return
		}
		if linked.ID == task.ID {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("a task cannot depend on itself"))
			return
		}
		deps, hasDeps := d.store.(desktopDependencyStore)
		if !hasDeps {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		dd := &workspace.WorkTaskDependency{
			TaskID:       task.ID,
			LinkedTaskID: linked.ID,
			Kind:         cmd.Kind,
			CreatedBy:    userID,
		}
		if err := deps.AddWorkTaskDependency(ctx, dd); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		d.recordTaskEvent(ctx, userID, task.ID, "task.dependency_created", map[string]any{
			"linked_task_id": linked.ID, "kind": dd.Kind,
		})
		_ = d.store.RecordAccessAudit(ctx, userID, "work_task.dependency_created", "work_task", task.ID, map[string]any{"linked_task_id": linked.ID, "kind": dd.Kind})
		d.emitDesktopEvent(ctx, userID, "task.updated", task.ID, map[string]any{
			"task_id": task.ID, "dependency": map[string]any{"linked_task_id": linked.ID, "kind": dd.Kind},
		})
		writeJSON(w, http.StatusCreated, map[string]any{"dependency": dd})
	})

	// Удаление связи задач.
	mux.HandleFunc("DELETE /v1/desktop/tasks/{id}/dependencies/{linkedID}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		task, ok := d.visibleTask(ctx, req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		deps, hasDeps := d.store.(desktopDependencyStore)
		if !hasDeps {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		linkedID := req.PathValue("linkedID")
		kind := req.URL.Query().Get("kind")
		if err := deps.RemoveWorkTaskDependency(ctx, task.ID, linkedID, kind); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_task.dependency_removed", "work_task", task.ID, map[string]any{"linked_task_id": linkedID, "kind": kind})
		d.emitDesktopEvent(ctx, userID, "task.updated", task.ID, map[string]any{
			"task_id": task.ID, "dependency_removed": map[string]any{"linked_task_id": linkedID, "kind": kind},
		})
		writeJSON(w, http.StatusOK, map[string]any{"removed": true})
	})

	// Связи задачи с артефактами (§13).
	mux.HandleFunc("GET /v1/desktop/tasks/{id}/artifacts", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		task, ok := d.visibleTask(ctx, req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		ids, err := st.ListArtifactsForTask(ctx, task.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"artifact_ids": ids})
	})

	mux.HandleFunc("POST /v1/desktop/tasks/{id}/artifacts", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		task, ok := d.visibleTask(ctx, req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		var cmd struct {
			ArtifactID string `json:"artifact_id"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		artifactID := strings.TrimSpace(cmd.ArtifactID)
		if artifactID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("artifact_id is required"))
			return
		}
		if _, err := d.store.GetArtifactRange(ctx, artifactID, 0, 1); err != nil {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("artifact_id: artifact not found"))
			return
		}
		if err := st.LinkWorkTaskArtifact(ctx, task.ID, artifactID, userID); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_task.artifact_linked", "work_task", task.ID, map[string]any{"artifact_id": artifactID})
		d.recordTeamActivity(ctx, &workspace.WorkActivity{
			Kind: "task.artifact_linked", Actor: userID, ProjectID: task.ProjectID,
			GoalID: task.GoalID, TaskID: task.ID, ArtifactID: artifactID,
			Summary: "артефакт связан с задачей: " + artifactID,
			Payload: mustJSON(map[string]any{"task_id": task.ID, "artifact_id": artifactID}),
		})
		d.emitDesktopEvent(ctx, userID, "task.updated", task.ID, map[string]any{
			"task_id": task.ID, "artifact_linked": artifactID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"linked": true})
	})

	mux.HandleFunc("DELETE /v1/desktop/tasks/{id}/artifacts/{artifactID}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		task, ok := d.visibleTask(ctx, req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		artifactID := req.PathValue("artifactID")
		if err := st.UnlinkWorkTaskArtifact(ctx, task.ID, artifactID); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "work_task.artifact_unlinked", "work_task", task.ID, map[string]any{"artifact_id": artifactID})
		d.emitDesktopEvent(ctx, userID, "task.updated", task.ID, map[string]any{
			"task_id": task.ID, "artifact_unlinked": artifactID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"removed": true})
	})
}

// ---- Artifacts: annotation resolve (§13) ----

func (d *desktopAPI) registerTeamOSArtifactRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Изменение состояния замечания (§13: «изменить его состояние»).
	// Артефакты org-scoped (workspace.Artifact): право — аутентификация,
	// как у существующих annotation-маршрутов; действие остаётся в аудите.
	mux.HandleFunc("POST /v1/desktop/artifacts/{artifactID}/annotations/{annotationID}/resolve", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		artifactID := req.PathValue("artifactID")
		annotationID := req.PathValue("annotationID")
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		var cmd struct {
			Resolved *bool `json:"resolved"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		if cmd.Resolved == nil {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("resolved is required"))
			return
		}
		annotation, err := st.SetArtifactAnnotationResolved(ctx, artifactID, annotationID, userID, *cmd.Resolved)
		if err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "artifact_annotation.resolved", "artifact", artifactID, map[string]any{"annotation_id": annotationID, "resolved": *cmd.Resolved})
		if *cmd.Resolved {
			d.recordTeamActivity(ctx, &workspace.WorkActivity{
				Kind: "annotation.resolved", Actor: userID, ArtifactID: artifactID,
				Summary: "замечание закрыто: " + truncSummary(annotation.Quote, 60),
				Payload: mustJSON(map[string]any{"artifact_id": artifactID, "annotation_id": annotationID}),
			})
		}
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", artifactID, map[string]any{
			"entity": "annotation", "artifact_id": artifactID, "annotation_id": annotationID,
			"action": "resolved", "resolved": *cmd.Resolved,
		})
		writeJSON(w, http.StatusOK, map[string]any{"annotation": annotation})
	})
}

// truncSummary — первая строка цитаты для краткого описания активности.
func truncSummary(s string, max int) string {
	s = strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// ---- HITL context (§11.2/§11.3) ----

func (d *desktopAPI) registerTeamOSHitlRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Привязка запроса к объектам Team OS: заполняются пустые поля
	// (SetHumanRequestContext), решать по-прежнему может адресат.
	mux.HandleFunc("PATCH /v1/desktop/hitl/{id}/context", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		st, hasTeam := d.teamOS()
		if !hasTeam {
			writeError(w, http.StatusNotImplemented, teamOSUnavailable())
			return
		}
		row, err := d.store.GetHumanRequest(ctx, req.PathValue("id"))
		if err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		if !desktopHitlAddressedTo(row, userID) {
			writeError(w, http.StatusForbidden, errors.New("this human request is addressed to another user"))
			return
		}
		var cmd struct {
			WorkspaceID string `json:"workspace_id,omitempty"`
			GoalID      string `json:"goal_id,omitempty"`
			TaskID      string `json:"task_id,omitempty"`
			ArtifactID  string `json:"artifact_id,omitempty"`
		}
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		projectID := strings.TrimSpace(cmd.WorkspaceID)
		if projectID != "" {
			if _, ok := d.visibleWorkspace(ctx, projectID, userID); !ok {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
		}
		updated, err := st.SetHumanRequestContext(ctx, row.ID, projectID,
			strings.TrimSpace(cmd.GoalID), strings.TrimSpace(cmd.TaskID), strings.TrimSpace(cmd.ArtifactID))
		if err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "human_request.context_set", "human_request", row.ID, map[string]any{
			"workspace_id": updated.ProjectID, "goal_id": updated.GoalID,
			"task_id": updated.TaskID, "artifact_id": updated.ArtifactID,
		})
		d.emitDesktopEvent(ctx, userID, "workspaces.changed", updated.ProjectID, map[string]any{
			"entity": "hitl", "request_id": updated.ID, "action": "context_set",
			"workspace_id": updated.ProjectID, "goal_id": updated.GoalID,
			"task_id": updated.TaskID, "artifact_id": updated.ArtifactID,
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"request": desktopHitlRequestCtx{Request: desktopHitlRequestFrom(updated), State: desktopHitlState(updated.Status)},
		})
	})
}

// ---- Сводные проекции (§14) ----

// workspaceOverview — §14.1: workspace + цели + задачи + этапы + активность +
// ожидающие решения + бюджеты + затраты. Части, упавшие с ошибкой, не роняют
// проекцию (fail-soft, как buildSnapshot) — пишутся в partial_errors.
func (d *desktopAPI) workspaceOverview(ctx context.Context, userID, projectID string) (map[string]any, int, error) {
	project, ok := d.visibleWorkspace(ctx, projectID, userID)
	if !ok {
		return nil, http.StatusNotFound, workspace.ErrNotFound
	}
	st, hasTeam := d.teamOS()
	if !hasTeam {
		return nil, http.StatusNotImplemented, teamOSUnavailable()
	}
	resp := map[string]any{
		"schema":       "teamos.workspace_overview/1",
		"generated_at": time.Now().UTC(),
		"workspace_id": project.ID,
	}
	var partial []string

	tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, ProjectID: projectID, WorkspaceScope: true})
	if err != nil {
		partial = append(partial, "tasks")
	}
	visible := []desktopTask{}
	if tasks != nil {
		for i := range tasks {
			if tasks[i].Status == workspace.WorkStatusArchived {
				continue
			}
			visible = append(visible, desktopTaskView(&tasks[i]))
		}
	}
	resp["tasks"] = visible

	ws := desktopWorkspace{
		ID: project.ID, Name: project.Name, Purpose: project.Description,
		OwnerID: project.OwnerID, Status: "active",
		GoalIDs: []string{}, TaskIDs: []string{},
		CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt,
	}
	done, total := 0, 0
	for i := range tasks {
		ws.TaskIDs = append(ws.TaskIDs, tasks[i].ID)
		if tasks[i].Status != workspace.WorkStatusCancelled && tasks[i].Status != workspace.WorkStatusArchived {
			total++
			if tasks[i].Status == workspace.WorkStatusDone {
				done++
			}
		}
	}
	if total > 0 {
		pct := float32(done) / float32(total) * 100
		ws.Progress = &pct
	}
	ws.Members = d.projectMembers(ctx, project, tasks)
	resp["workspace"] = ws

	goals, err := st.ListWorkGoals(ctx, workspace.WorkGoalFilter{ProjectID: projectID})
	if err != nil {
		partial = append(partial, "goals")
	}
	goalViews := []desktopGoal{}
	if goals != nil {
		for i := range goals {
			goalViews = append(goalViews, d.desktopGoalViewFilled(ctx, st, &goals[i]))
			ws.GoalIDs = append(ws.GoalIDs, goals[i].ID)
		}
	}
	resp["goals"] = goalViews

	stages, err := st.ListWorkStages(ctx, projectID, false)
	if err != nil {
		partial = append(partial, "stages")
	}
	if stages == nil {
		stages = []workspace.WorkStage{}
	}
	resp["stages"] = stages

	activity, _, err := st.ListWorkActivity(ctx, workspace.WorkActivityFilter{ProjectID: projectID, Limit: 20})
	if err != nil {
		partial = append(partial, "activity")
	}
	if activity == nil {
		activity = []workspace.WorkActivity{}
	}
	resp["activity"] = activity

	if requests, err := st.ListHumanRequestsByContext(ctx, workspace.HumanRequestContextFilter{Project: projectID, OnlyOpen: true}); err == nil {
		out := make([]desktopHitlRequestCtx, 0, len(requests))
		for _, row := range requests {
			out = append(out, desktopHitlRequestCtx{Request: desktopHitlRequestFrom(row), State: desktopHitlState(row.Status)})
		}
		resp["pending_decisions"] = out
	} else {
		partial = append(partial, "pending_decisions")
		resp["pending_decisions"] = []desktopHitlRequestCtx{}
	}

	budgets, err := st.ListWorkBudgets(ctx, "workspace", projectID)
	if err != nil {
		partial = append(partial, "budgets")
		budgets = []workspace.WorkBudget{}
	}
	resp["budgets"] = budgets

	if summary, err := d.costSummary(ctx, st, "workspace", projectID, projectID); err == nil {
		resp["cost"] = summary
	} else {
		partial = append(partial, "cost")
	}
	if len(partial) > 0 {
		resp["partial_errors"] = partial
	}
	return resp, http.StatusOK, nil
}

// goalOverview — §14.2.
func (d *desktopAPI) goalOverview(ctx context.Context, userID, goalID string) (map[string]any, int, error) {
	goal, st, status, err := d.visibleGoal(ctx, userID, goalID)
	if err != nil {
		return nil, status, err
	}
	resp := map[string]any{
		"schema":       "teamos.goal_overview/1",
		"generated_at": time.Now().UTC(),
		"goal":         d.desktopGoalViewFilled(ctx, st, goal),
	}
	var partial []string

	if tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: goal.OwnerID, GoalID: goal.ID, WorkspaceScope: true}); err == nil {
		out := []desktopTask{}
		for i := range tasks {
			if tasks[i].Status == workspace.WorkStatusArchived {
				continue
			}
			out = append(out, desktopTaskView(&tasks[i]))
		}
		resp["tasks"] = out
		artifactIDs := []string{}
		seen := map[string]bool{}
		for i := range tasks {
			if ids, err := st.ListArtifactsForTask(ctx, tasks[i].ID); err == nil {
				for _, id := range ids {
					if !seen[id] {
						seen[id] = true
						artifactIDs = append(artifactIDs, id)
					}
				}
			}
		}
		resp["artifact_ids"] = artifactIDs
	} else {
		partial = append(partial, "tasks")
		resp["tasks"] = []desktopTask{}
	}

	if discussions, err := st.ListWorkDiscussions(ctx, workspace.WorkDiscussionFilter{GoalID: goal.ID, State: workspace.DiscussionOpen}); err == nil {
		resp["open_discussions"] = discussions
	} else {
		partial = append(partial, "discussions")
		resp["open_discussions"] = []workspace.WorkDiscussion{}
	}

	if requests, err := st.ListHumanRequestsByContext(ctx, workspace.HumanRequestContextFilter{GoalID: goal.ID, OnlyOpen: true}); err == nil {
		out := make([]desktopHitlRequestCtx, 0, len(requests))
		for _, row := range requests {
			out = append(out, desktopHitlRequestCtx{Request: desktopHitlRequestFrom(row), State: desktopHitlState(row.Status)})
		}
		resp["pending_decisions"] = out
	} else {
		partial = append(partial, "pending_decisions")
		resp["pending_decisions"] = []desktopHitlRequestCtx{}
	}

	if activity, _, err := st.ListWorkActivity(ctx, workspace.WorkActivityFilter{GoalID: goal.ID, Limit: 20}); err == nil {
		resp["activity"] = activity
	} else {
		partial = append(partial, "activity")
		resp["activity"] = []workspace.WorkActivity{}
	}

	if summary, err := d.costSummary(ctx, st, "goal", goal.ID, goal.ProjectID); err == nil {
		resp["cost"] = summary
	} else {
		partial = append(partial, "cost")
	}
	if len(partial) > 0 {
		resp["partial_errors"] = partial
	}
	return resp, http.StatusOK, nil
}

// taskOverview — §14.3.
func (d *desktopAPI) taskOverview(ctx context.Context, userID, taskID string) (map[string]any, int, error) {
	task, ok := d.visibleTask(ctx, taskID, userID)
	if !ok {
		return nil, http.StatusNotFound, workspace.ErrNotFound
	}
	resp := map[string]any{
		"schema":       "teamos.task_overview/1",
		"generated_at": time.Now().UTC(),
		"task":         desktopTaskView(task),
	}
	var partial []string
	st, hasTeam := d.teamOS()

	if hasTeam {
		if task.GoalID != "" {
			if goal, err := st.GetWorkGoal(ctx, task.GoalID); err == nil && d.canReadWorkspace(ctx, goal.ProjectID, userID) {
				resp["goal"] = desktopGoalView(goal)
			}
		} else {
			resp["goal"] = nil
		}
		if task.StageID != "" {
			if stage, err := st.GetWorkStage(ctx, task.StageID); err == nil && d.canReadWorkspace(ctx, stage.ProjectID, userID) {
				resp["stage"] = stage
			}
		} else {
			resp["stage"] = nil
		}
		if artifactIDs, err := st.ListArtifactsForTask(ctx, task.ID); err == nil {
			resp["artifact_ids"] = artifactIDs
		} else {
			partial = append(partial, "artifact_ids")
			resp["artifact_ids"] = []string{}
		}
		if discussions, err := st.ListWorkDiscussions(ctx, workspace.WorkDiscussionFilter{TaskID: task.ID, State: workspace.DiscussionOpen}); err == nil {
			resp["open_discussions"] = discussions
		} else {
			partial = append(partial, "discussions")
			resp["open_discussions"] = []workspace.WorkDiscussion{}
		}
		if requests, err := st.ListHumanRequestsByContext(ctx, workspace.HumanRequestContextFilter{TaskID: task.ID, OnlyOpen: true}); err == nil {
			out := make([]desktopHitlRequestCtx, 0, len(requests))
			for _, row := range requests {
				out = append(out, desktopHitlRequestCtx{Request: desktopHitlRequestFrom(row), State: desktopHitlState(row.Status)})
			}
			resp["pending_decisions"] = out
		} else {
			partial = append(partial, "pending_decisions")
			resp["pending_decisions"] = []desktopHitlRequestCtx{}
		}
		if activity, _, err := st.ListWorkActivity(ctx, workspace.WorkActivityFilter{TaskID: task.ID, Limit: 20}); err == nil {
			resp["activity"] = activity
		} else {
			partial = append(partial, "activity")
			resp["activity"] = []workspace.WorkActivity{}
		}
		if task.ProjectID != "" {
			if summary, err := d.costSummary(ctx, st, "task", task.ID, task.ProjectID); err == nil {
				resp["cost"] = summary
			} else {
				partial = append(partial, "cost")
			}
		}
	} else {
		resp["goal"], resp["stage"] = nil, nil
		resp["artifact_ids"] = []string{}
		resp["open_discussions"] = []workspace.WorkDiscussion{}
		resp["pending_decisions"] = []desktopHitlRequestCtx{}
		resp["activity"] = []workspace.WorkActivity{}
	}

	if deps, hasDeps := d.store.(desktopDependencyStore); hasDeps {
		if rows, err := deps.ListWorkTaskDependencies(ctx, task.ID); err == nil {
			resp["dependencies"] = rows
		} else {
			partial = append(partial, "dependencies")
			resp["dependencies"] = []workspace.WorkTaskDependency{}
		}
	} else {
		resp["dependencies"] = []workspace.WorkTaskDependency{}
	}
	if len(partial) > 0 {
		resp["partial_errors"] = partial
	}
	return resp, http.StatusOK, nil
}

// ---------------------------------------------------------------------------
// Прочее
// ---------------------------------------------------------------------------

// mustJSON — кодирует payload активности; при ошибке кодирования (не должен
// возникать для map[string]any) — пустой объект.
func mustJSON(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return encoded
}
