package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Artifact lifecycle state machine (docs/artifact-lifecycle.md §5). The store,
// not the clients, owns the transitions: draft → in_review → approved/rejected,
// with edits reopening rejected versions as drafts.

// ErrArtifactLocked reports an edit attempt against a version whose status
// forbids it (in_review: locked while a review is open).
var ErrArtifactLocked = errors.New("artifact is locked")

// Artifact statuses and kinds (migration 000064). Deprecated is a soft
// retirement: the document stays readable, drops out of the default listing,
// and skills are refused the reference while they still point at it.
const (
	ArtifactDraft     = "draft"
	ArtifactInReview  = "in_review"
	ArtifactApproved  = "approved"
	ArtifactRejected  = "rejected"
	ArtifactDeprecated = "deprecated"

	ArtifactKindReference = "reference"
	ArtifactKindWork      = "work"
)

// ArtifactReview is one review round of one artifact version
// (docs/artifact-lifecycle.md §3.3). A version may go through several rounds;
// each keeps its own decision set.
type ArtifactReview struct {
	ID              string                    `json:"id"`
	ArtifactID      string                    `json:"artifact_id"`
	ArtifactVersion int                       `json:"artifact_version"`
	Reviewers       []string                  `json:"reviewers"`
	Mode            string                    `json:"mode"` // all | any
	Status          string                    `json:"status"`
	Note            string                    `json:"note,omitempty"`
	RequestedBy     string                    `json:"requested_by"`
	RequestedAt     time.Time                 `json:"requested_at"`
	Decisions       map[string]ReviewDecision `json:"decisions,omitempty"`
	ResolvedBy      string                    `json:"resolved_by,omitempty"`
	ResolvedAt      *time.Time                `json:"resolved_at,omitempty"`
	// Sweep bookkeeping (docs/artifact-lifecycle.md §6 Phase 2): when the
	// deadline reminder and the escalation text went out. NULL = not sent.
	RemindedAt  *time.Time           `json:"reminded_at,omitempty"`
	EscalatedAt *time.Time           `json:"escalated_at,omitempty"`
	Annotations []ArtifactAnnotation `json:"annotations,omitempty"`
}

// ArtifactAnnotation pins reviewer feedback to an exact text fragment and version.
// Resolved-поля (docs/team-os.md §11, §13) позволяют закрывать замечание как
// решение HITL:ResolvedBy/ResolvedAt фиксируют, кто и когда закрыл.
type ArtifactAnnotation struct {
	ID          string    `json:"id"`
	Version     int       `json:"version"`
	Kind        string    `json:"kind"` // comment | change | approve | reject
	Quote       string    `json:"quote"`
	StartOffset int       `json:"start_offset"`
	EndOffset   int       `json:"end_offset"`
	Replacement string    `json:"replacement,omitempty"`
	Comment     string    `json:"comment,omitempty"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	// Team OS: признак закрытия замечания; nil ResolvedAt = открыто.
	Resolved    bool       `json:"resolved"`
	ResolvedBy  string     `json:"resolved_by,omitempty"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
}

// ReviewDecision is one reviewer's answer inside a review round. Group
// entries (org:/role:/project_owner) may be satisfied by any member: the
// decision is keyed by the entry, DecidedBy names the concrete principal.
type ReviewDecision struct {
	Decision  string    `json:"decision"` // approve | reject
	Comment   string    `json:"comment,omitempty"`
	At        time.Time `json:"at"`
	DecidedBy string    `json:"decided_by,omitempty"` // concrete principal behind a group entry
}

// artifactRequestedByKey is the decision key used when the round's requester
// decides their own review without being listed among the model-authored
// reviewer entries.
// ArtifactRequestedByKey is the decision key used when the round's requester
// decides their own review without being listed among the model-authored
// reviewer entries.
const ArtifactRequestedByKey = "requested_by"

const artifactReviewColumns = `id, artifact_id, artifact_version, reviewers, mode, status, note, requested_by, requested_at, decisions, resolved_by, resolved_at, reminded_at, escalated_at`

func (s *Store) AddArtifactAnnotation(ctx context.Context, artifactID string, version, startOffset, endOffset int, kind, quote, replacement, comment, createdBy string) (ArtifactAnnotation, error) {
	if version < 1 || len(quote) == 0 || len(quote) > 8192 {
		return ArtifactAnnotation{}, errors.New("annotation requires a quoted fragment of at most 8192 bytes")
	}
	if startOffset < -1 || endOffset < -1 || (startOffset >= 0 && endOffset <= startOffset) || ((startOffset < 0) != (endOffset < 0)) {
		return ArtifactAnnotation{}, errors.New("annotation offsets must identify a non-empty range")
	}
	switch kind {
	case "comment", "change", "approve", "reject":
	default:
		return ArtifactAnnotation{}, errors.New("annotation kind must be comment, change, approve or reject")
	}
	if kind == "change" && replacement == "" {
		return ArtifactAnnotation{}, errors.New("change annotation requires replacement text")
	}
	if len(comment) > 4000 || len(replacement) > 8192 {
		return ArtifactAnnotation{}, errors.New("annotation text is too long")
	}
	var currentVersion int
	err := s.pool.QueryRow(ctx, `SELECT version FROM workspace_artifact WHERE id=$1`, artifactID).Scan(&currentVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactAnnotation{}, ErrNotFound
	}
	if err != nil {
		return ArtifactAnnotation{}, err
	}
	if version != currentVersion {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_artifact_version WHERE artifact_id=$1 AND version=$2)`, artifactID, version).Scan(&exists); err != nil {
			return ArtifactAnnotation{}, err
		}
		if !exists {
			return ArtifactAnnotation{}, ErrNotFound
		}
	}
	a := ArtifactAnnotation{ID: fmt.Sprintf("ann-%d", time.Now().UTC().UnixNano()), Version: version, Kind: kind, Quote: quote, StartOffset: startOffset, EndOffset: endOffset, Replacement: replacement, Comment: comment, CreatedBy: createdBy, CreatedAt: time.Now().UTC()}
	_, err = s.pool.Exec(ctx, `INSERT INTO workspace_artifact_annotation (id, artifact_id, artifact_version, kind, quote, start_offset, end_offset, replacement, comment, created_by, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, a.ID, artifactID, a.Version, a.Kind, a.Quote, a.StartOffset, a.EndOffset, a.Replacement, a.Comment, a.CreatedBy, a.CreatedAt)
	return a, err
}

const artifactAnnotationColumns = `id, artifact_version, kind, quote, start_offset, end_offset, replacement, comment, created_by, created_at, resolved, resolved_by, resolved_at`

func scanArtifactAnnotation(row pgx.Row) (ArtifactAnnotation, error) {
	var a ArtifactAnnotation
	var resolvedAt *time.Time
	if err := row.Scan(&a.ID, &a.Version, &a.Kind, &a.Quote, &a.StartOffset, &a.EndOffset, &a.Replacement, &a.Comment, &a.CreatedBy, &a.CreatedAt, &a.Resolved, &a.ResolvedBy, &resolvedAt); err != nil {
		return a, err
	}
	a.ResolvedAt = resolvedAt
	return a, nil
}

func (s *Store) ListArtifactAnnotations(ctx context.Context, artifactID string, version int) ([]ArtifactAnnotation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+artifactAnnotationColumns+` FROM workspace_artifact_annotation WHERE artifact_id=$1 AND artifact_version=$2 ORDER BY created_at`, artifactID, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ArtifactAnnotation{}
	for rows.Next() {
		a, err := scanArtifactAnnotation(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

// SetArtifactAnnotationResolved закрывает (или переоткрывает) замечание
// ревью (docs/team-os.md §11.3, §13): решение HITL помечает аннотацию,
// сохраняя автора и текст. Фиксируется в work_activity вызывающей стороной.
func (s *Store) SetArtifactAnnotationResolved(ctx context.Context, artifactID, annotationID, userID string, resolved bool) (ArtifactAnnotation, error) {
	var resolvedAt any
	var resolvedBy any
	if resolved {
		resolvedAt = time.Now().UTC()
		resolvedBy = userID
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_artifact_annotation SET resolved=$3, resolved_by=$4, resolved_at=$5
		 WHERE id=$1 AND artifact_id=$2`,
		annotationID, artifactID, resolved, resolvedBy, resolvedAt)
	if err != nil {
		return ArtifactAnnotation{}, err
	}
	if tag.RowsAffected() == 0 {
		return ArtifactAnnotation{}, ErrNotFound
	}
	// Возвращаем актуальную строку; версия не важна для поиска по id.
	row, err := scanArtifactAnnotation(s.pool.QueryRow(ctx,
		`SELECT `+artifactAnnotationColumns+` FROM workspace_artifact_annotation WHERE id=$1 AND artifact_id=$2`,
		annotationID, artifactID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactAnnotation{}, ErrNotFound
	}
	return row, err
}

// DeleteArtifactAnnotation removes one review note — the author may retract
// their own words, an operator may moderate anything. Annotations are
// otherwise append-only: the agent's artifact_feedback read stays honest
// because removal is an explicit act, never a silent rewrite.
func (s *Store) DeleteArtifactAnnotation(ctx context.Context, artifactID, annotationID, principal string, moderator bool) (bool, error) {
	query := `DELETE FROM workspace_artifact_annotation WHERE id=$1 AND artifact_id=$2`
	args := []any{annotationID, artifactID}
	if !moderator {
		query += ` AND created_by=$3`
		args = append(args, principal)
	}
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func scanArtifactReview(row interface{ Scan(dest ...any) error }) (ArtifactReview, error) {
	return scanArtifactReviewInto(row, nil)
}

// scanArtifactReviewInto scans the review columns plus any trailing extras
// (joins like the sweep's title/org unit) in one pass — a pgx Rows is a
// cursor, so a row must be read with a single Scan.
func scanArtifactReviewInto(row interface{ Scan(dest ...any) error }, extra []any) (ArtifactReview, error) {
	var r ArtifactReview
	var decisions []byte
	var resolvedBy *string
	var remindedAt, escalatedAt *time.Time
	dest := []any{&r.ID, &r.ArtifactID, &r.ArtifactVersion, &r.Reviewers, &r.Mode, &r.Status,
		&r.Note, &r.RequestedBy, &r.RequestedAt, &decisions, &resolvedBy, &r.ResolvedAt, &remindedAt, &escalatedAt}
	err := row.Scan(append(dest, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if resolvedBy != nil {
		r.ResolvedBy = *resolvedBy
	}
	r.RemindedAt = remindedAt
	r.EscalatedAt = escalatedAt
	if len(decisions) > 0 {
		_ = json.Unmarshal(decisions, &r.Decisions)
	}
	return r, nil
}

// ValidateArtifactReviewers checks the recipient syntax shared with ask_human
// (docs/inbound-messages.md §7): user:<id>, org:<unit>, role:<role>,
// project_owner, or a bare workspace user id. org:/role: entries expand at
// notification time, not here — the review row stores what was asked.
func ValidateArtifactReviewers(reviewers []string) error {
	if len(reviewers) == 0 {
		return errors.New("at least one reviewer is required")
	}
	seen := make(map[string]bool, len(reviewers))
	for _, who := range reviewers {
		if who == "" || seen[who] {
			return fmt.Errorf("reviewers must be non-empty and unique (got %q)", who)
		}
		seen[who] = true
	}
	return nil
}

// SubmitArtifactReview moves a draft/rejected version to in_review and opens
// a review round. Idempotent per version: an already open round for this
// version returns as-is without touching state or creating a second row.
func (s *Store) SubmitArtifactReview(ctx context.Context, artifactID string, reviewers []string, mode, note, requestedBy string) (ArtifactReview, error) {
	s.AddArtifactContributor(ctx, artifactID, requestedBy)
	if err := ValidateArtifactReviewers(reviewers); err != nil {
		return ArtifactReview{}, err
	}
	if mode == "" {
		mode = "all"
	}
	if mode != "all" && mode != "any" {
		return ArtifactReview{}, fmt.Errorf("mode must be all or any (got %q)", mode)
	}
	// An open revision (docs/artifact-lifecycle.md §5): the draft lives in
	// the version table while the approved version stays live — the round
	// reviews the draft, the live row keeps serving agents until approval.
	var draftVersion int
	var draftStatus string
	draftErr := s.pool.QueryRow(ctx,
		`SELECT version, status FROM workspace_artifact_version
		 WHERE artifact_id=$1 AND status IN ('draft','in_review','rejected')
		 ORDER BY version DESC LIMIT 1`, artifactID).Scan(&draftVersion, &draftStatus)
	if draftErr == nil {
		existing, err := scanArtifactReview(s.pool.QueryRow(ctx,
			`SELECT `+artifactReviewColumns+` FROM workspace_artifact_review
			 WHERE artifact_id = $1 AND artifact_version = $2 AND status = 'open'`, artifactID, draftVersion))
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return ArtifactReview{}, err
		}
		if _, err := s.pool.Exec(ctx,
			`UPDATE workspace_artifact_version SET status = 'in_review' WHERE artifact_id = $1 AND version = $2`,
			artifactID, draftVersion); err != nil {
			return ArtifactReview{}, err
		}
		review := ArtifactReview{
			ID:         fmt.Sprintf("%s-v%d-%d", artifactID, draftVersion, time.Now().UTC().UnixNano()),
			ArtifactID: artifactID, ArtifactVersion: draftVersion,
			Reviewers: reviewers, Mode: mode, Status: "open",
			Note: note, RequestedBy: requestedBy, RequestedAt: time.Now().UTC(),
			Decisions: map[string]ReviewDecision{},
		}
		if _, err := s.pool.Exec(ctx,
			`INSERT INTO workspace_artifact_review (`+artifactReviewColumns+`)
			 VALUES ($1,$2,$3,$4,$5,'open',$6,$7,$8,'{}'::jsonb,NULL,NULL,NULL,NULL)`,
			review.ID, review.ArtifactID, review.ArtifactVersion, review.Reviewers, review.Mode,
			review.Note, review.RequestedBy, review.RequestedAt); err != nil {
			return ArtifactReview{}, err
		}
		return review, nil
	}
	if !errors.Is(draftErr, pgx.ErrNoRows) {
		return ArtifactReview{}, draftErr
	}
	var version int
	err := s.pool.QueryRow(ctx, `SELECT version FROM workspace_artifact WHERE id = $1`, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactReview{}, ErrNotFound
	}
	if err != nil {
		return ArtifactReview{}, err
	}
	// Idempotency: one open round per version.
	existing, err := scanArtifactReview(s.pool.QueryRow(ctx,
		`SELECT `+artifactReviewColumns+` FROM workspace_artifact_review
		 WHERE artifact_id = $1 AND artifact_version = $2 AND status = 'open'`, artifactID, version))
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ArtifactReview{}, err
	}
	// draft/rejected → in_review. An approved version cannot re-enter review:
	// editing it opens a new draft version first (SaveArtifactEdit).
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET status = 'in_review', updated_at = now() WHERE id = $1 AND status IN ('draft','rejected')`, artifactID)
	if err != nil {
		return ArtifactReview{}, err
	}
	if tag.RowsAffected() == 0 {
		var status string
		if err := s.pool.QueryRow(ctx, `SELECT status FROM workspace_artifact WHERE id = $1`, artifactID).Scan(&status); err != nil {
			return ArtifactReview{}, err
		}
		return ArtifactReview{}, fmt.Errorf("%w: artifact is %s; only draft or rejected versions enter review", ErrArtifactLocked, status)
	}
	review := ArtifactReview{
		ID:         fmt.Sprintf("%s-v%d-%d", artifactID, version, time.Now().UTC().UnixNano()),
		ArtifactID: artifactID, ArtifactVersion: version,
		Reviewers: reviewers, Mode: mode, Status: "open",
		Note: note, RequestedBy: requestedBy, RequestedAt: time.Now().UTC(),
		Decisions: map[string]ReviewDecision{},
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO workspace_artifact_review (`+artifactReviewColumns+`)
		 VALUES ($1,$2,$3,$4,$5,'open',$6,$7,$8,'{}'::jsonb,NULL,NULL,NULL,NULL)`,
		review.ID, review.ArtifactID, review.ArtifactVersion, review.Reviewers, review.Mode,
		review.Note, review.RequestedBy, review.RequestedAt)
	if err != nil {
		return ArtifactReview{}, err
	}
	return review, nil
}

// ResolveArtifactReview records one reviewer's decision and closes the round
// by its mode: any — the first answer decides; all — a reject closes
// immediately, an approve closes when every reviewer entry has approved.
// Closing moves the artifact to approved/rejected. Double resolution is a
// conflict.
//
// entries are the reviewer entries the deciding principal satisfies (see
// MatchArtifactReviewers): a group entry (org:core) is decided by any of its
// members, and one principal may satisfy several entries at once — the
// decision then lands under each of them. decidedBy is the concrete
// principal, kept on every decision and in resolved_by.
// openArtifactReviewRound locks the review row and returns it open-only —
// the shared precondition of every round mutation (add reviewer, delegate,
// mode change): a decided round is history, not a working surface.
func (s *Store) openArtifactReviewRound(ctx context.Context, tx pgx.Tx, reviewID string) (ArtifactReview, error) {
	review, err := scanArtifactReview(tx.QueryRow(ctx,
		`SELECT `+artifactReviewColumns+` FROM workspace_artifact_review WHERE id = $1 FOR UPDATE`, reviewID))
	if err != nil {
		return ArtifactReview{}, err
	}
	if review.Status != "open" {
		return ArtifactReview{}, fmt.Errorf("%w: review is already %s", ErrConflict, review.Status)
	}
	return review, nil
}

// roundWouldClose evaluates the closing rules of ResolveArtifactReview over
// a reviewer/decision state: a reject already closes at decide-time, so
// mid-round the only question is whether the approvals on the table are
// enough under the round's mode.
func roundWouldClose(review ArtifactReview) (bool, string) {
	if review.Mode == "any" {
		for _, d := range review.Decisions {
			if d.Decision == "approve" {
				return true, "approved"
			}
		}
		return false, ""
	}
	allApproved := len(review.Reviewers) > 0
	for _, who := range review.Reviewers {
		d, ok := review.Decisions[who]
		if !ok || d.Decision != "approve" {
			return false, ""
		}
	}
	_ = allApproved
	return allApproved, "approved"
}

// CancelArtifactReview withdraws an OPEN round by hand: the draft returns
// to draft, the requester (or an operator) fixes the document and submits a
// fresh round. Deliberately NOT a reject — no rejecting decision is recorded
// and the reviewers' partial approvals are archived with the round instead
// of staining the history. Who may cancel: the round's requester (usually
// the author or the agent run that submitted it) or an operator; a reviewer
// votes approve/reject instead.
func (s *Store) CancelArtifactReview(ctx context.Context, reviewID string, by string, moderator bool) (ArtifactReview, Artifact, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	defer tx.Rollback(ctx)
	review, err := s.openArtifactReviewRound(ctx, tx, reviewID)
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	if !moderator && review.RequestedBy != by {
		return ArtifactReview{}, Artifact{}, fmt.Errorf("%w: only the round's requester or an operator can cancel it", ErrConflict)
	}
	now := time.Now().UTC()
	review.Status = "cancelled"
	review.ResolvedBy = by
	review.ResolvedAt = &now
	encoded, _ := json.Marshal(review.Decisions)
	if _, err := tx.Exec(ctx,
		`UPDATE workspace_artifact_review SET decisions = $2, status = $3, resolved_by = $4, resolved_at = $5 WHERE id = $1`,
		review.ID, encoded, review.Status, by, now); err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	// The reviewed draft resumes its editable life; the live-row flow (the
	// row itself was in_review) lands back on draft the same way.
	var draftStatus string
	draftErr := tx.QueryRow(ctx,
		`SELECT status FROM workspace_artifact_version WHERE artifact_id=$1 AND version=$2 FOR UPDATE`,
		review.ArtifactID, review.ArtifactVersion).Scan(&draftStatus)
	switch {
	case draftErr == nil:
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact_version SET status = 'draft' WHERE artifact_id=$1 AND version=$2`,
			review.ArtifactID, review.ArtifactVersion); err != nil {
			return ArtifactReview{}, Artifact{}, err
		}
	case errors.Is(draftErr, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact SET status = $2, updated_at = now() WHERE id = $1`, review.ArtifactID, ArtifactDraft); err != nil {
			return ArtifactReview{}, Artifact{}, err
		}
	default:
		return ArtifactReview{}, Artifact{}, draftErr
	}
	artifact, err := s.GetArtifactRange(ctx, review.ArtifactID, 0, 0)
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	return review, artifact, nil
}

// AddArtifactReviewers appends reviewer tokens to an OPEN round: «добавить
// дополнительного согласующего». Deduped, validated by the same rules as
// submit; already-cast decisions stay. Under mode=all the newcomers widen
// the approval set — the requester adding a specialist mid-round is the
// intended flow, a newcomer with no decision simply holds the round open.
func (s *Store) AddArtifactReviewers(ctx context.Context, reviewID string, reviewers []string, by string) (ArtifactReview, error) {
	if err := ValidateArtifactReviewers(append([]string{"sentinel"}, reviewers...)); err != nil {
		return ArtifactReview{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactReview{}, err
	}
	defer tx.Rollback(ctx)
	review, err := s.openArtifactReviewRound(ctx, tx, reviewID)
	if err != nil {
		return ArtifactReview{}, err
	}
	changed := false
	for _, who := range reviewers {
		listed := false
		for _, existing := range review.Reviewers {
			if strings.EqualFold(existing, who) {
				listed = true
				break
			}
		}
		if !listed {
			review.Reviewers = append(review.Reviewers, who)
			changed = true
		}
	}
	if !changed {
		return review, nil
	}
	// reviewers is a text[] column: pass the slice directly (pgx encodes it;
	// a json.Marshal'ed string lands as `"[\"a\",\"b\"]"` and Postgres
	// rejects the literal — 22P02 malformed array literal).
	if _, err := tx.Exec(ctx,
		`UPDATE workspace_artifact_review SET reviewers = $2 WHERE id = $1`,
		review.ID, review.Reviewers); err != nil {
		return ArtifactReview{}, err
	}
	// Best-effort contributor stamp (the same contract Resolve uses).
	_, _ = s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET contributors = (SELECT array_agg(DISTINCT x) FROM unnest(contributors || ARRAY[$2]) AS x)
		 WHERE id = $1`, review.ArtifactID, by)
	if err := tx.Commit(ctx); err != nil {
		return ArtifactReview{}, err
	}
	return review, nil
}

// DelegateArtifactReview hands a reviewer's seat to another user: the
// delegate joins the reviewers, and the delegator's own PERSONAL entries
// (`user:<id>` or a bare id) without a cast decision retire — their vote
// moved. Group entries (org:/role:/project_owner) stay: a delegate cannot
// take away a seat that belongs to a whole unit or role, other members can
// still decide it.
func (s *Store) DelegateArtifactReview(ctx context.Context, reviewID string, target string, by string) (ArtifactReview, error) {
	if target == "" {
		return ArtifactReview{}, errors.New("delegate target is required")
	}
	if err := ValidateArtifactReviewers([]string{"sentinel", target}); err != nil {
		return ArtifactReview{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactReview{}, err
	}
	defer tx.Rollback(ctx)
	review, err := s.openArtifactReviewRound(ctx, tx, reviewID)
	if err != nil {
		return ArtifactReview{}, err
	}
	listed := false
	for _, existing := range review.Reviewers {
		if strings.EqualFold(existing, target) {
			listed = true
			break
		}
	}
	if !listed {
		review.Reviewers = append(review.Reviewers, target)
	}
	// Resign the delegator's personal undecided seats.
	kept := make([]string, 0, len(review.Reviewers))
	resigned := false
	for _, who := range review.Reviewers {
		trimmed := strings.TrimPrefix(who, "user:")
		// Личное место — «bob» или «user:bob»: двоеточие проверяем по имени
		// без префикса, иначе гвард отсекал и сам префикс user: (в записи
		// всегда есть «:»), и увольнение места не работало никогда.
		personal := who != "project_owner" && !strings.Contains(trimmed, ":") &&
			(strings.EqualFold(who, by) || strings.EqualFold(trimmed, by))
		_, decided := review.Decisions[who]
		if personal && !decided {
			resigned = true
			continue
		}
		kept = append(kept, who)
	}
	review.Reviewers = kept
	if len(review.Reviewers) == 0 {
		return ArtifactReview{}, fmt.Errorf("%w: delegating the last undecided personal seat would leave the round without reviewers", ErrConflict)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE workspace_artifact_review SET reviewers = $2 WHERE id = $1`,
		review.ID, review.Reviewers); err != nil {
		return ArtifactReview{}, err
	}
	_, _ = s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET contributors = (SELECT array_agg(DISTINCT x) FROM unnest(contributors || ARRAY[$2]) AS x)
		 WHERE id = $1`, review.ArtifactID, by)
	_ = resigned
	if err := tx.Commit(ctx); err != nil {
		return ArtifactReview{}, err
	}
	return review, nil
}

// SetArtifactReviewMode flips an OPEN round between all (every reviewer must
// approve) and any (the first approve closes). Flipping may satisfy the
// closing rules retroactively — a mode→any flip with an approve already on
// the table, or a mode→all flip when every listed reviewer has approved —
// and then the round closes right here with the same promotion/retirement
// semantics as a decision.
func (s *Store) SetArtifactReviewMode(ctx context.Context, reviewID string, mode string, by string) (ArtifactReview, Artifact, error) {
	if mode != "all" && mode != "any" {
		return ArtifactReview{}, Artifact{}, fmt.Errorf("mode must be all or any (got %q)", mode)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	defer tx.Rollback(ctx)
	review, err := s.openArtifactReviewRound(ctx, tx, reviewID)
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	if review.Decisions == nil {
		review.Decisions = map[string]ReviewDecision{}
	}
	review.Mode = mode
	closes, closedStatus := roundWouldClose(review)
	encodedDecisions, _ := json.Marshal(review.Decisions)
	if closes {
		now := time.Now().UTC()
		review.Status = closedStatus
		review.ResolvedBy = by
		review.ResolvedAt = &now
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact_review SET reviewers = $2, mode = $3, decisions = $4, status = $5, resolved_by = $6, resolved_at = $7 WHERE id = $1`,
			review.ID, review.Reviewers, review.Mode, encodedDecisions, review.Status, by, now); err != nil {
			return ArtifactReview{}, Artifact{}, err
		}
		artifact, err := s.closeArtifactRound(ctx, tx, review, closedStatus, now)
		if err != nil {
			return ArtifactReview{}, Artifact{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return ArtifactReview{}, Artifact{}, err
		}
		return review, artifact, nil
	}
	if _, err := tx.Exec(ctx,
		`UPDATE workspace_artifact_review SET reviewers = $2, mode = $3 WHERE id = $1`,
		review.ID, review.Reviewers, review.Mode); err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	return review, Artifact{}, nil
}

func (s *Store) ResolveArtifactReview(ctx context.Context, reviewID string, entries []string, decidedBy string, approve bool, comment string) (ArtifactReview, Artifact, error) {
	// Best-effort: the decision recording below is the source of truth; the
	// contributor stamp just feeds the «who touched this» list.
	_, _ = s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET contributors = (SELECT array_agg(DISTINCT x) FROM unnest(contributors || ARRAY[$2]) AS x)
		 WHERE id = (SELECT artifact_id FROM workspace_artifact_review WHERE id = $1)`, reviewID, decidedBy)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	defer tx.Rollback(ctx)
	review, err := scanArtifactReview(tx.QueryRow(ctx,
		`SELECT `+artifactReviewColumns+` FROM workspace_artifact_review WHERE id = $1 FOR UPDATE`, reviewID))
	if err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	if review.Status != "open" {
		return ArtifactReview{}, Artifact{}, fmt.Errorf("%w: review is already %s", ErrConflict, review.Status)
	}
	// The requester can always decide their own round: the reviewer list was
	// authored by a model at submit time, and an incomplete list must not
	// hold the requester's work hostage. The decision is recorded under a
	// dedicated key, not under any reviewer entry — mode=all still counts
	// the listed reviewers only. The kernel's own submits have no human
	// requester to fall back to.
	if len(entries) == 0 && review.RequestedBy != "" && review.RequestedBy != "kernel-internal" && review.RequestedBy == decidedBy {
		entries = []string{ArtifactRequestedByKey}
	}
	if len(entries) == 0 {
		return ArtifactReview{}, Artifact{}, fmt.Errorf("%w: %q is not a reviewer of this round", ErrConflict, decidedBy)
	}
	// Every entry must be listed on the round — the handler matched the
	// principal against the round's reviewer entries, not free-form strings.
	for _, entry := range entries {
		listed := false
		for _, who := range review.Reviewers {
			if who == entry {
				listed = true
				break
			}
		}
		if !listed {
			return ArtifactReview{}, Artifact{}, fmt.Errorf("%w: %q is not a reviewer of this round", ErrConflict, entry)
		}
	}
	if review.Decisions == nil {
		review.Decisions = map[string]ReviewDecision{}
	}
	decision := "reject"
	if approve {
		decision = "approve"
	}
	for _, entry := range entries {
		review.Decisions[entry] = ReviewDecision{Decision: decision, Comment: comment, At: time.Now().UTC(), DecidedBy: decidedBy}
	}

	closes, closedStatus := false, ""
	var artifact Artifact
	if !approve {
		closes, closedStatus = true, "rejected"
	} else if review.Mode == "any" {
		closes, closedStatus = true, "approved"
	} else {
		allApproved := true
		for _, who := range review.Reviewers {
			d, ok := review.Decisions[who]
			if !ok || d.Decision != "approve" {
				allApproved = false
				break
			}
		}
		if allApproved {
			closes, closedStatus = true, "approved"
		}
	}
	encoded, _ := json.Marshal(review.Decisions)
	if closes {
		now := time.Now().UTC()
		review.Status = closedStatus
		review.ResolvedBy = decidedBy
		review.ResolvedAt = &now
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact_review SET decisions = $2, status = $3, resolved_by = $4, resolved_at = $5 WHERE id = $1`,
			review.ID, encoded, review.Status, decidedBy, now); err != nil {
			return ArtifactReview{}, Artifact{}, err
		}
		closed, cerr := s.closeArtifactRound(ctx, tx, review, closedStatus, now)
		if cerr != nil {
			return ArtifactReview{}, Artifact{}, cerr
		}
		artifact = closed
	} else if _, err := tx.Exec(ctx,
		`UPDATE workspace_artifact_review SET decisions = $2 WHERE id = $1`, review.ID, encoded); err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ArtifactReview{}, Artifact{}, err
	}
	return review, artifact, nil
}

// GetArtifactReview loads one review round: the decision handler matches the
// principal against the round's entries before resolving.
func (s *Store) GetArtifactReview(ctx context.Context, reviewID string) (ArtifactReview, error) {
	return scanArtifactReview(s.pool.QueryRow(ctx,
		`SELECT `+artifactReviewColumns+` FROM workspace_artifact_review WHERE id = $1`, reviewID))
}

// MatchArtifactReviewers returns the reviewer entries the principal
// satisfies (docs/artifact-lifecycle.md §6 — the ask_human recipient syntax):
// user:<id> and bare ids/names match the principal directly, role:/org:
// match the principal's workspace profile, project_owner degrades to the
// installation admin (docs/org-structure.md §14 — projects carry no owner
// yet). Comparisons are case-insensitive: reviewer entries are often typed
// by a model, and "Ivanov" vs "ivanov" must not void a review. An account
// without an active workspace row satisfies nothing: deactivated reviewers
// must not decide.
// DeprecateArtifact retires an artifact («устарел») from any live stage:
// the document stays readable, drops out of the default listing and keeps
// its history, but skills and agents must stop relying on it. A draft no
// one will finish, an in-review round that lost its point and an approved
// document all belong in the archive the same way — only an already
// deprecated one has nothing to retire. A skill manifest still referencing
// the artifact blocks the transition — the caller names the skills so the
// operator (or the agent) can fix the manifests first.
func (s *Store) DeprecateArtifact(ctx context.Context, id, by string) ([]string, error) {
	var prevStatus string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM workspace_artifact WHERE id = $1 FOR UPDATE`, id).Scan(&prevStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if prevStatus == ArtifactDeprecated {
		return nil, fmt.Errorf("%w: the artifact is already deprecated", ErrConflict)
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET status = $2, updated_at = now() WHERE id = $1`,
		id, ArtifactDeprecated)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	_, _ = s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET contributors = (SELECT array_agg(DISTINCT x) FROM unnest(contributors || ARRAY[$2]) AS x)
		 WHERE id = $1`, id, by)
	refs, err := s.ArtifactReferencedBy(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(refs) > 0 {
		// Roll the transition back: the retirement is not valid while skills
		// still lean on the document. The error carries the skill ids.
		if _, rbErr := s.pool.Exec(ctx,
			`UPDATE workspace_artifact SET status = $2, updated_at = now() WHERE id = $1`,
			id, prevStatus); rbErr != nil {
			return nil, rbErr
		}
		return refs, fmt.Errorf("artifact is referenced by skills %s; remove the manifest references first", strings.Join(refs, ", "))
	}
	return nil, nil
}

// ReopenArtifact lifts the retirement: deprecated → draft, the ordinary
// edit/review lifecycle takes over from there.
func (s *Store) ReopenArtifact(ctx context.Context, id, by string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET status = $2, updated_at = now() WHERE id = $1 AND status = $3`,
		id, ArtifactDraft, ArtifactDeprecated)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	_, _ = s.pool.Exec(ctx,
		`UPDATE workspace_artifact SET contributors = (SELECT array_agg(DISTINCT x) FROM unnest(contributors || ARRAY[$2]) AS x)
		 WHERE id = $1`, id, by)
	return nil
}

// closeArtifactRound applies a closing decision to the artifact state, in
// the round's transaction. The round may review a pending revision (a draft
// row in the version table) rather than the live row — the live row stayed
// approved and kept serving agents while the revision was open. Approve
// promotes the draft wholesale (the previous approved version is stamped
// superseded exactly now); reject retires the draft row. Shared by the
// decision path and the mode-flip path, so both carry identical semantics.
func (s *Store) closeArtifactRound(ctx context.Context, tx pgx.Tx, review ArtifactReview, closedStatus string, now time.Time) (Artifact, error) {
	approve := closedStatus == "approved"
	var draftStatus string
	draftErr := tx.QueryRow(ctx,
		`SELECT status FROM workspace_artifact_version WHERE artifact_id=$1 AND version=$2 FOR UPDATE`,
		review.ArtifactID, review.ArtifactVersion).Scan(&draftStatus)
	switch {
	case draftErr == nil:
		if !approve {
			if _, err := tx.Exec(ctx,
				`UPDATE workspace_artifact_version SET status = 'rejected' WHERE artifact_id=$1 AND version=$2`,
				review.ArtifactID, review.ArtifactVersion); err != nil {
				return Artifact{}, err
			}
			break
		}
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact a SET
			   title = v.title, description = v.description, provider = v.provider, external_ref = v.external_ref,
			   content = v.content, content_hash = v.content_hash, size_bytes = v.size_bytes, mime_type = v.mime_type,
			   kind = v.kind, saga_id = v.saga_id, status = 'approved', version = v.version, updated_at = now()
			 FROM workspace_artifact_version v
			 WHERE a.id = $1 AND v.artifact_id = a.id AND v.version = $2`,
			review.ArtifactID, review.ArtifactVersion); err != nil {
			return Artifact{}, err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact_version SET status = 'approved' WHERE artifact_id=$1 AND version=$2`,
			review.ArtifactID, review.ArtifactVersion); err != nil {
			return Artifact{}, err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact_version SET superseded_at = $3
			 WHERE artifact_id=$1 AND version < $2 AND status = 'approved' AND superseded_at IS NULL`,
			review.ArtifactID, review.ArtifactVersion, now); err != nil {
			return Artifact{}, err
		}
	case errors.Is(draftErr, pgx.ErrNoRows):
		// Live-row flow: the row itself was in_review.
		if _, err := tx.Exec(ctx,
			`UPDATE workspace_artifact SET status = $2, updated_at = now() WHERE id = $1`, review.ArtifactID, closedStatus); err != nil {
			return Artifact{}, err
		}
	default:
		return Artifact{}, draftErr
	}
	// Читаем в той же транзакции: GetArtifactRange ходит в пул и до коммита
	// увидел бы предзакрытое состояние (например in_review вместо approved).
	artifact, err := scanArtifact(tx.QueryRow(ctx,
		`SELECT `+artifactColumns+` FROM workspace_artifact WHERE id = $1`, review.ArtifactID))
	if err != nil {
		return Artifact{}, err
	}
	artifact.chunk(0, 0)
	return artifact, nil
}

// MatchArtifactReviewers returns the reviewer entries the principal
// satisfies: personal entries match the user's id/name/email, group entries
// match membership (org:) or the platform role (role:), and an org entry
// also matches the unit's effective head — a manager addressed as org:unit
// owes the decision even when their own org_unit_id points elsewhere
// (docs/inbound-messages.md §7 head-first resolution).
func MatchArtifactReviewers(principal string, users []User, units []OrgUnit, entries []string) []string {
	var self *User
	for i := range users {
		if strings.EqualFold(users[i].ID, principal) || strings.EqualFold(users[i].Name, principal) || strings.EqualFold(users[i].Email, principal) {
			self = &users[i]
			break
		}
	}
	if self == nil || !self.Active {
		return nil
	}
	headOf := map[string]bool{}
	for _, unit := range units {
		if unit.HeadUserID != "" && strings.EqualFold(unit.HeadUserID, self.ID) {
			headOf[unit.ID] = true
		}
	}
	var matched []string
	for _, entry := range entries {
		switch {
		case entry == "project_owner":
			// EqualFold: role values arrive from directory sync and may carry
			// casing ("Admin"), the role: branch below already matches loosely —
			// the project_owner degradation must not be stricter than role:admin.
			if strings.EqualFold(self.Role, "admin") {
				matched = append(matched, entry)
			}
		case strings.HasPrefix(entry, "role:"):
			if strings.EqualFold(self.Role, strings.TrimSpace(strings.TrimPrefix(entry, "role:"))) {
				matched = append(matched, entry)
			}
		case strings.HasPrefix(entry, "org:"):
			unit := strings.TrimSpace(strings.TrimPrefix(entry, "org:"))
			if strings.EqualFold(self.OrgUnitID, unit) || headOf[unit] {
				matched = append(matched, entry)
			}
		default:
			// The model authors reviewer entries at submit time and freely uses
			// the user's email as the identifier — match it too, or a correctly
			// addressed reviewer cannot approve their own round (a bare email
			// and user:<email> both count).
			name := strings.TrimSpace(strings.TrimPrefix(entry, "user:"))
			if name != "" && (strings.EqualFold(name, self.ID) || strings.EqualFold(name, self.Name) || strings.EqualFold(name, self.Email)) {
				matched = append(matched, entry)
			}
		}
	}
	return matched
}

func (s *Store) CountArtifactSubmits(ctx context.Context, runID string, since time.Time) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM workspace_artifact_review WHERE requested_by = 'kernel-internal' AND requested_at >= $1
		 AND artifact_id IN (SELECT id FROM workspace_artifact WHERE origin_run = $2)`, since, runID).Scan(&n)
	return n, err
}

// ListArtifactReviews returns the review rounds of one artifact, newest first.
func (s *Store) ListArtifactReviews(ctx context.Context, artifactID string) ([]ArtifactReview, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+artifactReviewColumns+` FROM workspace_artifact_review
		 WHERE artifact_id = $1 ORDER BY requested_at DESC`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ArtifactReview
	for rows.Next() {
		review, err := scanArtifactReview(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, review)
	}
	return result, rows.Err()
}

// StaleArtifactReview is one open review round with the artifact fields the
// reminder sweep needs (docs/artifact-lifecycle.md §6 Phase 2): the title for
// the channel texts and the org unit for escalation routing.
type StaleArtifactReview struct {
	Review        ArtifactReview
	ArtifactTitle string
	OrgUnitID     string
	// ProjectID feeds the reminder/escalation deep links to the artifact's
	// page; empty = registry-global artifact.
	ProjectID string
}

// ArtifactInboxEntry is one open review round addressed to the caller, with
// the artifact the round is about — the «my approvals» inbox rows.
type ArtifactInboxEntry struct {
	Review        ArtifactReview `json:"review"`
	ArtifactID    string         `json:"artifact_id"`
	ArtifactTitle string         `json:"artifact_title"`
	Kind          string         `json:"kind,omitempty"`
	Status        string         `json:"status"`
	Version       int            `json:"version"`
	OriginType    string         `json:"origin_type,omitempty"`
	OriginUser    string         `json:"origin_user,omitempty"`
	OriginRun     string         `json:"origin_run,omitempty"`
	Tags          []string       `json:"tags,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	// Matched reports WHICH of the round's reviewer entries this principal
	// satisfies (their profile matched those entries) — the UI can show «you
	// are reviewing as org:core» instead of guessing.
	Matched []string `json:"matched"`
}

// ListArtifactReviewInbox returns the caller's open review rounds: rounds
// where the principal satisfies at least one reviewer entry (id, name,
// email, org unit, role) through the same MatchArtifactReviewers the approve
// call enforces — what the inbox shows is exactly what the user can decide —
// plus rounds the principal requested themselves. Org visibility applies to
// the artifact row; newest first.
func (s *Store) ListArtifactReviewInbox(ctx context.Context, principal string, users []User, units []string) ([]ArtifactInboxEntry, error) {
	// The full unit map feeds the org-head matching: an addressed unit's
	// effective head is a reviewer even when their own org_unit_id is a
	// different unit.
	allUnits, err := s.ListOrgUnits(ctx)
	if err != nil {
		allUnits = nil // degrade: membership matching still works
	}
	rows, err := s.pool.Query(ctx,
		// The review columns carry the r. prefix: id and status exist in BOTH
		// joined tables, and a bare reference is ambiguous (SQLSTATE 42702) —
		// the inbox has 500'd from birth with «column reference "id" is
		// ambiguous», which the user saw as an always-empty review queue.
		`SELECT r.id, r.artifact_id, r.artifact_version, r.reviewers, r.mode, r.status, r.note, r.requested_by, r.requested_at, r.decisions, r.resolved_by, r.resolved_at, r.reminded_at, r.escalated_at, a.id, a.title, a.kind, a.status, a.version,
			COALESCE(a.origin_type, ''), COALESCE(a.origin_user, ''), COALESCE(a.origin_run, ''), a.tags, a.created_at, a.updated_at, COALESCE(a.org_unit_id, '')
			 FROM workspace_artifact_review r
			 JOIN workspace_artifact a ON a.id = r.artifact_id
			 WHERE r.status = 'open'
			 ORDER BY r.requested_at DESC
			 LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ArtifactInboxEntry{}
	for rows.Next() {
		var entry ArtifactInboxEntry
		var orgUnit string
		// Tags scan straight into the []string field (a text[] column): a []byte
		// dest makes pgx refuse the array (the scan error the stand showed once
		// the ambiguous-column SQL was fixed — the old SQL failed earlier, so
		// this line never executed in production before).
		review, err := scanArtifactReviewInto(rows, []any{&entry.ArtifactID, &entry.ArtifactTitle, &entry.Kind, &entry.Status, &entry.Version,
			&entry.OriginType, &entry.OriginUser, &entry.OriginRun, &entry.Tags, &entry.CreatedAt, &entry.UpdatedAt, &orgUnit})
		if err != nil {
			return nil, err
		}
		entry.Review = review
		entry.Matched = MatchArtifactReviewers(principal, users, allUnits, review.Reviewers)
		isRequester := review.RequestedBy != "" && review.RequestedBy != "kernel-internal" && strings.EqualFold(review.RequestedBy, principal)
		if len(entry.Matched) == 0 && !isRequester {
			continue
		}
		// Org visibility mirrors the artifact listing — EXCEPT for explicitly
		// matched reviewers: a named reviewer (user:/role:/project_owner)
		// was personally asked to decide this round; an org binding on the
		// artifact must not hide their queue entry (the requester chose them,
		// org scope is about catalog browsing, not about who owes a decision).
		if len(entry.Matched) == 0 && units != nil && orgUnit != "" && !slices.Contains(units, orgUnit) {
			continue
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

// ListOpenArtifactReviews returns every open review round with its artifact's
// title and org unit, oldest first — the sweep's working set.
func (s *Store) ListOpenArtifactReviews(ctx context.Context) ([]StaleArtifactReview, error) {
	rows, err := s.pool.Query(ctx,
		// r. prefix — same ambiguity as the inbox (id/status exist in both
		// joined tables, SQLSTATE 42702).
		`SELECT r.id, r.artifact_id, r.artifact_version, r.reviewers, r.mode, r.status, r.note, r.requested_by, r.requested_at, r.decisions, r.resolved_by, r.resolved_at, r.reminded_at, r.escalated_at, a.title, COALESCE(a.org_unit_id, ''), COALESCE(a.project_id, '')
			 FROM workspace_artifact_review r
			 JOIN workspace_artifact a ON a.id = r.artifact_id
			 WHERE r.status = 'open'
			 ORDER BY r.requested_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []StaleArtifactReview{}
	for rows.Next() {
		var stale StaleArtifactReview
		review, err := scanArtifactReviewInto(rows, []any{&stale.ArtifactTitle, &stale.OrgUnitID, &stale.ProjectID})
		if err != nil {
			return nil, err
		}
		stale.Review = review
		result = append(result, stale)
	}
	return result, rows.Err()
}

// MarkArtifactReviewReminded stamps the deadline reminder on an open round —
// the sweep's dedupe: one reminder per round, not one per sweep tick. Closed
// rounds never re-enter the sweep.
func (s *Store) MarkArtifactReviewReminded(ctx context.Context, id string) error {
	return s.markArtifactReviewSweep(ctx, id, `reminded_at`)
}

// MarkArtifactReviewEscalated stamps the escalation on an open round.
func (s *Store) MarkArtifactReviewEscalated(ctx context.Context, id string) error {
	return s.markArtifactReviewSweep(ctx, id, `escalated_at`)
}

func (s *Store) markArtifactReviewSweep(ctx context.Context, id, column string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_artifact_review SET `+column+` = now() WHERE id = $1 AND status = 'open' AND `+column+` IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound // closed meanwhile or already stamped — nothing to do
	}
	return nil
}

// ArtifactRefsApproved is the skill-manifest invariant (docs/artifact-lifecycle.md
// §8): every artifacts[] reference must exist and hold an approved version.
// The returned error names the offending ids with their statuses.
func (s *Store) ArtifactRefsApproved(ctx context.Context, manifest json.RawMessage) error {
	if len(manifest) == 0 {
		return nil
	}
	var refs struct {
		Artifacts []struct {
			ID string `json:"id"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(manifest, &refs); err != nil {
		return nil // malformed manifests fail their own validation elsewhere
	}
	if len(refs.Artifacts) == 0 {
		return nil
	}
	ids := make([]string, 0, len(refs.Artifacts))
	for _, ref := range refs.Artifacts {
		if ref.ID != "" {
			ids = append(ids, ref.ID)
		}
	}
	artifacts, err := s.ArtifactsByIDs(ctx, ids)
	if err != nil {
		return err
	}
	return CheckArtifactRefsApproved(artifacts, ids)
}

// CheckArtifactRefsApproved is the pure half of the skill-manifest invariant:
// against the resolved rows, every referenced id must exist and be approved.
// Exported for tests and future call sites that already hold the rows.
func CheckArtifactRefsApproved(artifacts []Artifact, ids []string) error {
	byID := make(map[string]Artifact, len(artifacts))
	for _, a := range artifacts {
		byID[a.ID] = a
	}
	var offenders []string
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		a, ok := byID[id]
		if !ok {
			offenders = append(offenders, fmt.Sprintf("%s: missing", id))
			continue
		}
		if a.Status != ArtifactApproved {
			offenders = append(offenders, fmt.Sprintf("%s: %s", id, a.Status))
		}
	}
	if len(offenders) > 0 {
		return fmt.Errorf("artifact_not_approved: skills may reference approved artifacts only — %s", joinStrings(offenders, "; "))
	}
	return nil
}

func joinStrings(items []string, sep string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += sep
		}
		out += item
	}
	return out
}
