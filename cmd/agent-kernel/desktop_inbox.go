package main

// Desktop inbox (§3.4): the supervisor inbox (workspace.WorkInboxItem) and its
// triage state machine. The item text survives every outcome; the proposal is
// optional — a fresh item is triageable without any LLM analysis, and the
// supervisor proposal lands later on the same row.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopCreateInboxCommand is the body of POST /v1/desktop/inbox (the same
// fields as the workOS inbox intake).
type desktopCreateInboxCommand struct {
	Text        string `json:"text"`
	SourceKind  string `json:"source_kind"`
	SourceRef   string `json:"source_ref"`
	SourceTitle string `json:"source_title"`
	GroupKey    string `json:"group_key"`
}

func (d *desktopAPI) registerDesktopInboxRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/inbox", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopCreateInboxCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		item, status, err := d.createDesktopInboxItem(req.Context(), userID, &cmd)
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"item": desktopInboxItemView(item)})
	})

	mux.HandleFunc("POST /v1/desktop/inbox/{id}/triage", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopTriageCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		item, task, status, err := d.triageInboxItem(req.Context(), userID, req.PathValue("id"), &cmd)
		if err != nil {
			writeError(w, status, err)
			return
		}
		response := map[string]any{"item": desktopInboxItemView(item)}
		if task != nil {
			response["task"] = desktopTaskView(task)
		}
		writeJSON(w, status, response)
	})
}

// createDesktopInboxItem is POST /v1/desktop/inbox: a plain capture. No LLM
// analysis is started here (§3.4 «быстрый ручной разбор»), the supervisor
// proposal may fill the row later.
func (d *desktopAPI) createDesktopInboxItem(ctx context.Context, userID string, cmd *desktopCreateInboxCommand) (*workspace.WorkInboxItem, int, error) {
	text := strings.TrimSpace(cmd.Text)
	if text == "" {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("text is required")
	}
	sourceKind := strings.TrimSpace(cmd.SourceKind)
	if sourceKind == "" {
		sourceKind = "manual"
	}
	item := &workspace.WorkInboxItem{
		ID: "wi-" + shortID(), UserID: userID, Text: text,
		State:       workspace.WorkInboxProcessing,
		SourceKind:  workTruncate(sourceKind, 64),
		SourceRef:   workTruncate(cmd.SourceRef, workCapRef),
		SourceTitle: workTruncate(cmd.SourceTitle, workCapTitle),
		GroupKey:    workTruncate(cmd.GroupKey, 128),
	}
	if err := d.store.CreateWorkInboxItem(ctx, item); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	d.emitDesktopEvent(ctx, userID, "inbox.created", item.ID,
		map[string]any{"item_id": item.ID, "item": desktopInboxItemView(item)})
	return item, http.StatusCreated, nil
}

// triageInboxItem runs the desktop triage actions over the workOS inbox state
// machine: accept applies the supervisor proposal as a task, create_task
// links (or creates) a plain task, reject/dismiss/defer decide the item.
func (d *desktopAPI) triageInboxItem(ctx context.Context, userID, itemID string, cmd *desktopTriageCommand) (*workspace.WorkInboxItem, *workspace.WorkTask, int, error) {
	item, err := d.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.UserID != userID {
		return nil, nil, http.StatusNotFound, workspace.ErrNotFound
	}
	var task *workspace.WorkTask
	var status int
	switch strings.ToLower(strings.TrimSpace(cmd.Action)) {
	case "accept":
		task, status, err = d.acceptInboxItem(ctx, userID, item)
	case "create_task":
		task, status, err = d.triageCreateTask(ctx, userID, item, strings.TrimSpace(cmd.TaskID))
	case "reject", "dismiss":
		status, err = d.decideInboxItem(ctx, item, workspace.WorkInboxRejected,
			workTruncate(strings.TrimSpace(cmd.Reason), workCapValue))
		if err == nil && item.Classification == "delegation_offer" {
			d.applyDelegationRejection(ctx, userID, item)
		}
	case "defer":
		status, err = d.decideInboxItem(ctx, item, workspace.WorkInboxDeferred,
			workTruncate(strings.TrimSpace(cmd.Until), workCapValue))
	default:
		return nil, nil, http.StatusUnprocessableEntity,
			workOSInvalid("action must be accept, create_task, reject, dismiss or defer")
	}
	if err != nil {
		return nil, nil, status, err
	}
	data := map[string]any{
		"item_id": item.ID, "action": cmd.Action, "state": item.State,
		"item": desktopInboxItemView(item),
	}
	if task != nil {
		data["task_id"] = task.ID
	}
	d.emitDesktopEvent(ctx, userID, "inbox.triaged", item.ID, data)
	return item, task, status, nil
}

// acceptInboxItem applies the stored proposal as a task (the workOS accept):
// a proposal that recommends an existing task updates it instead of creating a
// duplicate; a delegation offer hands the task to the target.
func (d *desktopAPI) acceptInboxItem(ctx context.Context, userID string, item *workspace.WorkInboxItem) (*workspace.WorkTask, int, error) {
	if item.State == workspace.WorkInboxApplied {
		if item.AppliedTaskID != "" {
			if task, err := d.store.GetWorkTask(ctx, item.AppliedTaskID); err == nil {
				return task, http.StatusOK, nil
			}
		}
		return nil, http.StatusOK, nil
	}
	if item.State == workspace.WorkInboxRejected {
		return nil, http.StatusConflict, fmt.Errorf("%w: item is rejected", workspace.ErrConflict)
	}
	proposal := decodeWorkProposal(item.Proposal)
	delegationOffer := item.Classification == "delegation_offer"
	if proposal.DedupeTaskID != "" {
		task, taskErr := d.store.GetWorkTask(ctx, proposal.DedupeTaskID)
		if taskErr != nil && delegationOffer {
			// A delegation offer without its task is not a new task to create.
			return nil, http.StatusConflict, fmt.Errorf("%w: делегированная задача не найдена", workspace.ErrConflict)
		}
		// The delegation target is authorized through the offer itself: before
		// accept the task is not yet visible to them.
		if taskErr == nil && (delegationOffer || d.taskVisibleBy(ctx, task, userID)) {
			task.SourceRefs = appendUniqueRef(task.SourceRefs, desktopInboxSourceRef(item))
			if delegationOffer {
				applyDelegationAccept(task, proposal)
			}
			if err := d.store.UpdateWorkTask(ctx, task); err != nil {
				return nil, workOSErrStatus(err), err
			}
			if delegationOffer {
				d.recordTaskEvent(ctx, userID, task.ID, "task.assigned",
					map[string]any{"to": task.OwnerID, "delegation_status": workDelegationAccepted})
				d.recordTaskEvent(ctx, userID, task.ID, "task.delegated",
					map[string]any{"kind": "human", "user_id": item.UserID, "delegation_status": workDelegationAccepted})
			} else {
				d.recordTaskEvent(ctx, userID, task.ID, "task.updated",
					map[string]any{"fields": []string{"source_refs"}, "merged_inbox": item.ID})
			}
			if status, err := d.markInboxApplied(ctx, item, task.ID); err != nil {
				return nil, status, err
			}
			_ = d.store.RecordAccessAudit(ctx, userID, "work_inbox.accepted", "work_inbox", item.ID,
				map[string]any{"task_id": task.ID, "mode": "dedupe"})
			d.emitDesktopEvent(ctx, userID, "task.updated", task.ID,
				map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
			return task, http.StatusOK, nil
		}
	}

	task := &workspace.WorkTask{
		ID: "task-" + shortID(), Status: workspace.WorkStatusReady, Priority: "medium",
		OwnerID: userID, CreatedBy: userID,
		Tags: []string{}, ContextRefs: []workspace.WorkContextRef{}, SourceRefs: []workspace.WorkContextRef{},
	}
	fillWorkTaskFromProposal(task, proposal)
	if strings.TrimSpace(task.Title) == "" {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("title is required")
	}
	if task.Status == workspace.WorkStatusProposed {
		task.Status = workspace.WorkStatusReady
	}
	task.SourceRefs = appendUniqueRef(task.SourceRefs, desktopInboxSourceRef(item))
	if err := d.store.CreateWorkTask(ctx, task); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	d.recordTaskEvent(ctx, userID, task.ID, "task.created",
		map[string]any{"title": task.Title, "inbox": item.ID})
	if status, err := d.markInboxApplied(ctx, item, task.ID); err != nil {
		return nil, status, err
	}
	_ = d.store.RecordAccessAudit(ctx, userID, "work_inbox.accepted", "work_inbox", item.ID,
		map[string]any{"task_id": task.ID})
	d.emitDesktopEvent(ctx, userID, "task.created", task.ID,
		map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
	return task, http.StatusOK, nil
}

// triageCreateTask turns the item into a task without the proposal (§3.4: the
// fast manual sort). With a task_id the task already exists (created through
// POST /v1/desktop/tasks) and the item is glued onto it as its source; without
// one a plain task is cut out of the raw text.
func (d *desktopAPI) triageCreateTask(ctx context.Context, userID string, item *workspace.WorkInboxItem, taskID string) (*workspace.WorkTask, int, error) {
	if item.State == workspace.WorkInboxApplied {
		if item.AppliedTaskID != "" {
			if task, err := d.store.GetWorkTask(ctx, item.AppliedTaskID); err == nil {
				return task, http.StatusOK, nil
			}
		}
		return nil, http.StatusOK, nil
	}
	if item.State == workspace.WorkInboxRejected {
		return nil, http.StatusConflict, fmt.Errorf("%w: item is rejected", workspace.ErrConflict)
	}
	if taskID != "" {
		task, ok := d.visibleTask(ctx, taskID, userID)
		if !ok {
			return nil, http.StatusNotFound, workspace.ErrNotFound
		}
		task.SourceRefs = appendUniqueRef(task.SourceRefs, desktopInboxSourceRef(item))
		if err := d.store.UpdateWorkTask(ctx, task); err != nil {
			return nil, workOSErrStatus(err), err
		}
		d.recordTaskEvent(ctx, userID, task.ID, "task.updated",
			map[string]any{"fields": []string{"source_refs"}, "merged_inbox": item.ID})
		if status, err := d.markInboxApplied(ctx, item, task.ID); err != nil {
			return nil, status, err
		}
		d.emitDesktopEvent(ctx, userID, "task.updated", task.ID,
			map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
		return task, http.StatusOK, nil
	}

	task := &workspace.WorkTask{
		ID: "task-" + shortID(), Title: desktopInboxTitle(item),
		Description: workTruncate(strings.TrimSpace(item.Text), workCapDescription),
		Status:      workspace.WorkStatusReady, Priority: "medium",
		OwnerID: userID, CreatedBy: userID,
		Tags: []string{}, ContextRefs: []workspace.WorkContextRef{},
		SourceRefs: []workspace.WorkContextRef{desktopInboxSourceRef(item)},
	}
	if strings.TrimSpace(task.Title) == "" {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("title is required")
	}
	if err := d.store.CreateWorkTask(ctx, task); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	d.recordTaskEvent(ctx, userID, task.ID, "task.created",
		map[string]any{"title": task.Title, "inbox": item.ID})
	if status, err := d.markInboxApplied(ctx, item, task.ID); err != nil {
		return nil, status, err
	}
	_ = d.store.RecordAccessAudit(ctx, userID, "work_inbox.accepted", "work_inbox", item.ID,
		map[string]any{"task_id": task.ID})
	d.emitDesktopEvent(ctx, userID, "task.created", task.ID,
		map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
	return task, http.StatusOK, nil
}

// decideInboxItem covers reject/dismiss/defer: terminal decisions with
// decided_at. The reason/until text is preserved on the item (the error column
// is the only free-text slot); the original message text is untouched.
func (d *desktopAPI) decideInboxItem(ctx context.Context, item *workspace.WorkInboxItem, state, note string) (int, error) {
	if item.State == state {
		return http.StatusOK, nil // idempotent
	}
	if item.State == workspace.WorkInboxApplied || item.State == workspace.WorkInboxRejected {
		return http.StatusConflict, fmt.Errorf("%w: item is already decided", workspace.ErrConflict)
	}
	now := time.Now().UTC()
	item.State = state
	item.Error = note
	item.DecidedAt = &now
	if err := d.store.UpdateWorkInboxItem(ctx, item); err != nil {
		return workOSErrStatus(err), err
	}
	return http.StatusOK, nil
}

// markInboxApplied closes the item with the task it produced (extract_task_id
// on the wire).
func (d *desktopAPI) markInboxApplied(ctx context.Context, item *workspace.WorkInboxItem, taskID string) (int, error) {
	now := time.Now().UTC()
	item.State = workspace.WorkInboxApplied
	item.AppliedTaskID = taskID
	item.DecidedAt = &now
	item.Error = ""
	if err := d.store.UpdateWorkInboxItem(ctx, item); err != nil {
		return workOSErrStatus(err), err
	}
	return http.StatusOK, nil
}

// applyDelegationRejection hands a rejected delegation offer's task back to
// the delegator (the workOS §7.4 handback): the task returns to ready and the
// outcome lands in its history as `delegation_status: rejected`.
func (d *desktopAPI) applyDelegationRejection(ctx context.Context, userID string, item *workspace.WorkInboxItem) {
	proposal := decodeWorkProposal(item.Proposal)
	taskID := proposal.DedupeTaskID
	if taskID == "" {
		taskID = item.SourceRef
	}
	if taskID == "" {
		return
	}
	task, err := d.store.GetWorkTask(ctx, taskID)
	if err != nil {
		return
	}
	task.Status = workspace.WorkStatusReady
	task.Expectation = nil
	if err := d.store.UpdateWorkTask(ctx, task); err != nil {
		if d.log != nil {
			d.log.Warn("desktop: delegation reject", "task", taskID, "err", err)
		}
		return
	}
	d.recordTaskEvent(ctx, userID, task.ID, "task.updated", map[string]any{
		"fields":            []string{"status", "expectation", "delegation"},
		"delegation_status": workDelegationRejected, "rejected_by": userID,
	})
}

// taskVisibleBy is the visibility half of visibleTask for rows already loaded.
func (d *desktopAPI) taskVisibleBy(ctx context.Context, task *workspace.WorkTask, userID string) bool {
	if task.OwnerID == userID || task.CreatedBy == userID {
		return true
	}
	lister, ok := d.store.(desktopTaskParticipantLister)
	if !ok {
		return false
	}
	participants, err := lister.ListWorkTaskParticipants(ctx, task.ID)
	if err != nil {
		return false
	}
	for _, p := range participants {
		if p.UserID == userID {
			return true
		}
	}
	return false
}

// ---- WorkInboxItem → desktopInboxItem ----

func (d *desktopAPI) collectInbox(ctx context.Context, userID string) ([]desktopInboxItem, error) {
	items, err := d.store.ListWorkInboxItems(ctx, userID, "")
	if err != nil {
		return nil, err
	}
	out := make([]desktopInboxItem, 0, len(items))
	for i := range items {
		out = append(out, desktopInboxItemView(&items[i]))
	}
	return out, nil
}

// desktopInboxItemView is the read projection of one item. The title is the
// first line of the captured text; the full text survives in the body.
func desktopInboxItemView(item *workspace.WorkInboxItem) desktopInboxItem {
	return desktopInboxItem{
		ID:              item.ID,
		Source:          desktopInboxSourceFrom(item.SourceKind, item.SourceRef),
		SourceKind:      item.SourceKind,
		SourceRef:       item.SourceRef,
		SourceTitle:     item.SourceTitle,
		Title:           desktopInboxTitle(item),
		Body:            item.Text,
		Classification:  item.Classification,
		ReceivedAt:      item.CreatedAt,
		State:           desktopInboxState(item.State),
		TriageHints:     desktopTriageHints(item),
		ExtractedTaskID: item.AppliedTaskID,
	}
}

// desktopInboxSourceFrom складывает источник в форму протокола (serde tag =
// kind); неизвестные источники сводятся к note — клиентский enum закрытый.
func desktopInboxSourceFrom(kind, ref string) desktopInboxSource {
	src := desktopInboxSource{Kind: kind}
	switch kind {
	case "agent_dialog":
		src.AgentID = ref
	case "workspace":
		src.WorkspaceID = ref
	case "email", "calendar_event", "external_task_system", "meeting", "note", "manual":
		// unit-варианты клиента: только kind
	default:
		src.Kind = "note"
	}
	return src
}

// desktopInboxState maps the work inbox states onto the desktop enum. A
// deferred item is postponed but still open (the workOS «open» set includes
// it), so it keeps reading as mid-triage; rejected reads as dismissed.
func desktopInboxState(state string) string {
	switch state {
	case workspace.WorkInboxProcessing:
		return "new"
	case workspace.WorkInboxApplied:
		return "processed"
	case workspace.WorkInboxRejected:
		return "dismissed"
	default: // proposal_ready, needs_clarification, failed, deferred
		return "triaging"
	}
}

func desktopInboxTitle(item *workspace.WorkInboxItem) string {
	text := strings.TrimSpace(item.Text)
	if line, _, ok := strings.Cut(text, "\n"); ok {
		text = strings.TrimSpace(line)
	}
	if text == "" {
		return workTruncate(item.SourceTitle, workCapTitle)
	}
	return workTruncate(text, workCapTitle)
}

// desktopInboxSourceRef is the desktop-side provenance of a task born from an
// inbox item. The wire shape is source = {system: "inbox", external_id: item
// id} — protocol::api CreateTaskCommand.source_inbox_item_id — so collectTasks
// can round-trip it back into task.source.
func desktopInboxSourceRef(item *workspace.WorkInboxItem) workspace.WorkContextRef {
	return workspace.WorkContextRef{
		Kind:  "inbox",
		Ref:   item.ID,
		Title: desktopInboxTitle(item),
	}
}

// desktopTriageHints turns the classification and the supervisor proposal
// (fields and links) into the desktop triage hints.
func desktopTriageHints(item *workspace.WorkInboxItem) []desktopTriageHint {
	hints := []desktopTriageHint{}
	if item.Classification != "" {
		hints = append(hints, desktopTriageHint{Kind: "type", Value: normalizeWorkClassification(item.Classification)})
	}
	proposal := decodeWorkProposal(item.Proposal)
	for _, f := range proposal.Fields {
		value := strings.TrimSpace(f.Value)
		if value == "" {
			continue
		}
		hint := desktopTriageHint{
			Kind: strings.ToLower(strings.TrimSpace(f.Field)), Value: value,
			Confidence: desktopConfidence(f.Confidence),
		}
		if hint.Kind == "deadline" {
			if due, err := parseWorkTimeValue(value, true); err == nil {
				hint.DueAt = due
			}
		}
		hints = append(hints, hint)
	}
	if id := strings.TrimSpace(proposal.Links.ProjectID); id != "" {
		hints = append(hints, desktopTriageHint{Kind: "project", Value: id})
	}
	if id := strings.TrimSpace(proposal.Links.SagaID); id != "" {
		hints = append(hints, desktopTriageHint{Kind: "saga", Value: id})
	}
	for _, dup := range proposal.Links.Duplicates {
		if id := strings.TrimSpace(dup.TaskID); id != "" {
			hints = append(hints, desktopTriageHint{Kind: "duplicate", Value: id})
		}
	}
	for _, p := range proposal.Links.Participants {
		value := strings.TrimSpace(p.Name)
		if value == "" {
			value = strings.TrimSpace(p.UserID)
		}
		if value == "" {
			continue
		}
		hints = append(hints, desktopTriageHint{Kind: "person", Value: value, Confidence: desktopConfidence(p.Confidence)})
	}
	return hints
}

// desktopConfidence maps the proposal's confidence vocabulary onto the 0..1
// scale of the wire; an unverifiable label carries no confidence at all.
func desktopConfidence(confidence string) *float32 {
	var value float32
	switch strings.ToLower(strings.TrimSpace(confidence)) {
	case "high":
		value = 0.9
	case "medium":
		value = 0.6
	case "low":
		value = 0.3
	default:
		return nil
	}
	return &value
}
