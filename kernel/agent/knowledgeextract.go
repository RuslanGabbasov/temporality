// knowledgeextract turns a completed run's trajectory into candidate knowledge
// (docs/knowledge-extraction.md). After run.completed the kernel replays the
// run's events through one model call and returns 0..N candidates; the workflow
// emits them as knowledge.proposed with evidence refs pointing at real
// trajectory events. Extraction is best-effort: a failure is recorded as
// knowledge.extraction.failed and never affects the run's own result.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/temporality-project/temporality/kernel/harness"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/observation"
)

// ExtractorVersion identifies the extraction prompt and heuristics. Bumping it
// changes extractionIdentity, so every run becomes eligible for re-extraction
// under the new version (docs/knowledge-extraction.md §27). v3 adds judged
// hint outcomes to the same model call (plan-priming-relevance.md §11). v4
// asks for topics and entities per candidate so the knowledge base gets
// navigable areas (explorer area map and facets) from every proposal.
const ExtractorVersion = "knowledge-extractor.v4"

// Extraction observability events. They are markers on the run's trajectory,
// not knowledge lifecycle transitions, so the projection skips them.
const (
	extractionStartedEvent   = "knowledge.extraction.started"
	extractionCompletedEvent = "knowledge.extraction.completed"
	extractionFailedEvent    = "knowledge.extraction.failed"
)

// ExtractionReverificationRule marks a knowledge.confirmed event produced by an
// independent extraction that re-derived an existing proposal.
const ExtractionReverificationRule = "extraction-reverification.v1"

// ExtractionReuseRule marks a knowledge.used event produced by an extraction
// that re-derived already-confirmed knowledge.
const ExtractionReuseRule = "extraction-reuse.v1"

// ExtractionContradictionRule marks a knowledge.challenged event produced by an
// extraction whose run directly disproved an existing knowledge item
// (docs/knowledge-evolution.md, scenario C).
const ExtractionContradictionRule = "extraction-contradiction.v1"

// AgingRule marks a knowledge.challenged event produced by the aging sweep:
// a proposal that stayed unconfirmed and unused past AgingThreshold.
const AgingRule = "aging.v1"

// AgingThreshold is how long a proposal may stay unconfirmed and unused before
// the sweep marks it challenged (at risk). Any real use or a later
// re-derivation confirms it again, so aging is reversible.
const AgingThreshold = 14 * 24 * time.Hour

// ConfirmedAgingThreshold is the confirmed-item equivalent: a confirmed fact
// that nothing re-verified for twice the proposal horizon goes back under
// review — confirmation is evidence of its time, not a permanent title.
const ConfirmedAgingThreshold = 2 * AgingThreshold

// agingMaxPerPass bounds the aging sweep so one extraction pass cannot flood
// the journal with challenge events.
const agingMaxPerPass = 10

const (
	extractionMaxCandidates = 5
	extractionMaxToolSteps  = 60
	extractionMaxExisting   = 12
	extractionPromptLimit   = 2 * 1024
	extractionAnswerLimit   = 2 * 1024
	extractionArgsLimit     = 120
	extractionOutputLimit   = 300
)

// KnowledgeExtractRequest identifies the finished run to analyse.
type KnowledgeExtractRequest struct {
	Project      string
	RunID        string
	TaskID       string
	ActorID      string
	Prompt       string
	ExtractionID string
	Model        string
}

// KnowledgeCandidate is one validated knowledge proposal ready to be emitted.
// Existing marks candidates whose knowledge_id is already projected: the
// workflow strengthens the node (confirm/use) instead of re-proposing it.
// Contradicts names an existing knowledge item this run disproved: the
// workflow proposes the corrected fact and challenges the stale one.
type KnowledgeCandidate struct {
	KnowledgeID string
	Kind        string // observation | claim
	Proposition string
	// Topics and Entities power the explorer area map and facets; the
	// projection lowercases nothing here — normalization happened in
	// validation.
	Topics      []string
	Entities    []string
	Confidence  float64
	Evidence    []string // real event ids from the analysed run
	Existing    bool
	Contradicts string // existing knowledge id disproved by this run, if any
}

// AgingCandidate is one stale proposal selected by the aging sweep.
type AgingCandidate struct {
	KnowledgeID string
	Proposition string
	// State the item was seen in — the workflow re-checks it and the hygiene
	// verdict renders it (proposals and confirmed age differently).
	State   string
	AgeDays float64
}

// HintFeedback reports whether a hint offered to this run was actually
// reflected in the run's work (docs/knowledge-evolution.md §2 Hint: applied
// context and influence must be determinable).
type HintFeedback struct {
	HintID      string
	KnowledgeID string
	Proposition string
	Used        bool
	MatchedBy   []string
}

// HintOutcome is the extractor's judgment that an offered hint actually moved
// this run's result (plan-priming-relevance.md §11): used ≠ helpful — mechanical
// reflection says the model leaned on the hint, the outcome says it helped.
type HintOutcome struct {
	HintID      string
	KnowledgeID string
	Outcome     string // helpful | harmful
	// Reason is the run's one-phrase justification — it lands in the
	// knowledge history as the recorded confirmation/refutation.
	Reason string
}

// KnowledgeExtractResult reports what the extractor produced.
type KnowledgeExtractResult struct {
	ExtractionID string
	Candidates   []KnowledgeCandidate
	Duplicates   int              // dropped as restatements of existing knowledge
	Invalid      int              // dropped by validation (no real evidence, bad kind, ...)
	Aging        []AgingCandidate // stale unconfirmed proposals to challenge
	HintFeedback []HintFeedback   // offered hints classified as used/ignored by this run
	HintOutcomes []HintOutcome    // offered hints this run's result proves helpful or harmful
	Model        string
	DurationMs   int64
	Skipped      bool // this run was already extracted with this version
}

// extractionIdentity is the stable id of one extraction pass over a run.
func extractionIdentity(runID string) string {
	digest := sha256.Sum256([]byte(runID + "\x00" + ExtractorVersion))
	return "extraction-" + hex.EncodeToString(digest[:6])
}

// extractionKnowledgeID is the project-scoped identity of a candidate. It is
// derived from the raw (whitespace-collapsed) proposition — never a normalized
// one — because the journal projection rejects re-proposals of the same id with
// different text. Two extractions of the same wording land on the same node;
// near-duplicates are caught by the similarity check instead.
func extractionKnowledgeID(project, proposition string) string {
	collapsed := strings.Join(strings.Fields(proposition), " ")
	digest := sha256.Sum256([]byte(project + "\x00" + collapsed))
	return "ext/" + hex.EncodeToString(digest[:12])
}

type existingKnowledge struct {
	ID          string
	Proposition string
	// FromRun marks knowledge the run itself recorded (remember tool): an
	// extraction re-statement of it is not independent re-derivation.
	FromRun bool
}

// extractionModelClient resolves the client for the extraction call the same
// way CallModel routes run turns: the run's model is served by the workspace
// provider that lists it, with the env-configured default as fallback. Clean
// installs configure models through onboarding only — a.Model is nil there —
// so extraction must not depend on a.Model alone or every run would end with
// knowledge.extraction.failed (docs/workspace-providers.md).
func (a *Activities) extractionModelClient(ctx context.Context, project, model string) (*llm.Client, error) {
	// An explicitly configured extraction role wins: the operator picked that
	// model for exactly this background work (docs/harness-settings.md).
	if a.HarnessModel != nil {
		if client, err := a.HarnessModel(ctx, harness.RoleExtraction); err == nil && client != nil {
			return client, nil
		}
	}
	if a.Model != nil && (model == "" || model == a.Model.Model()) {
		return a.Model, nil
	}
	if model != "" && a.WorkspaceURL != "" {
		if config, _, _, ok, err := a.modelConfigFor(ctx, project, model); err == nil && ok {
			return llm.New(config), nil
		}
		// A failed lookup (workspace unreachable) or a clean 404 (no provider
		// claims the model) both fall through: extraction is best-effort, so the
		// default client is preferable to dropping the pass entirely.
	}
	if a.Model != nil {
		return a.Model, nil
	}
	// No project/run default either: the supervisor judge model is the
	// installation's designated background-work model — extraction is exactly
	// that, so it rides the judge instead of failing on a clean install.
	if a.JudgeModel != nil {
		if client, jErr := a.JudgeModel(ctx); jErr == nil && client != nil {
			// Spend attribution: extraction riding the judge shows up in the
			// supervisor dashboard under its own name, not "other".
			client.SetUsagePurpose("extraction")
			return client, nil
		}
	}
	if config, err := llm.ConfigFromEnv(); err == nil {
		if model != "" {
			config.Model = model
		}
		return llm.New(config), nil
	}
	return nil, errors.New("no model available for knowledge extraction: set the run's model or a project default, or configure TEMPORALITY_MODEL_BASE_URL and TEMPORALITY_MODEL_ID")
}

// ExtractKnowledge is the activity behind run.completed extraction: it loads
// the run's events from the journal, builds the compact trajectory context,
// retrieves relevant existing knowledge, and asks the model for candidates.
func (a *Activities) ExtractKnowledge(ctx context.Context, request KnowledgeExtractRequest) (KnowledgeExtractResult, error) {
	started := time.Now()
	if request.ExtractionID == "" {
		request.ExtractionID = extractionIdentity(request.RunID)
	}
	result := KnowledgeExtractResult{ExtractionID: request.ExtractionID, Model: request.Model}
	events, err := a.fetchRunEvents(ctx, request.Project, request.RunID)
	if err != nil {
		return result, fmt.Errorf("load run events: %w", err)
	}
	// Idempotency (§26): a recorded completed marker for this extraction id
	// means the pass already ran; replaying must not propose items twice.
	for _, event := range events {
		if event.Type == extractionCompletedEvent && stringField(event.Data, "extraction_id") == request.ExtractionID {
			result.Skipped = true
			return result, nil
		}
	}
	model, err := a.extractionModelClient(ctx, request.Project, request.Model)
	if err != nil {
		return result, err
	}
	trajectory := ExtractTrajectory(toEventLikes(events))
	knownEvents := make(map[string]bool, len(events))
	for _, event := range events {
		knownEvents[event.EventID] = true
	}
	// One knowledge load serves both the dedup/contradiction context and the
	// aging sweep. Best-effort: without it extraction sees less context.
	knowledge, _ := a.projectKnowledge(ctx, request.Project)
	existing, states := extractionContext(request, trajectory, knowledge)
	offered := offeredHints(events)
	user := renderExtractionContext(request, trajectory, existing, offered)
	mctx, cancelModel := context.WithTimeout(ctx, 4*time.Minute)
	completion, err := completeParsed(mctx, model, []llm.Message{
		{Role: "system", Content: extractionSystemPrompt},
		{Role: "user", Content: user},
	}, parseExtractionCandidates)
	cancelModel()
	if err != nil {
		return result, err
	}
	accepted, duplicates, invalid := validateExtractionCandidates(completion.Candidates, knownEvents, existing, states, request.Project)
	accepted = resurrectChallenged(accepted, knowledge)
	result.Candidates = accepted
	result.Duplicates = duplicates
	result.Invalid = invalid
	result.Aging = agingCandidates(knowledge, time.Now())
	result.HintFeedback = hintUsageFeedback(events, trajectory)
	result.HintOutcomes = validateHintOutcomes(completion.HintOutcomes, offered)
	result.DurationMs = time.Since(started).Milliseconds()
	return result, nil
}

// extractionContext assembles the dedup and contradiction context: knowledge
// recorded during the run itself plus relevant existing knowledge (§19-20).
// The project projection arrives pre-loaded by the caller.
func extractionContext(request KnowledgeExtractRequest, trajectory Trajectory, knowledge []observation.Knowledge) ([]existingKnowledge, map[string]string) {
	var existing []existingKnowledge
	for _, item := range trajectory.Knowledge {
		if item.Proposition != "" {
			existing = append(existing, existingKnowledge{ID: item.KnowledgeID, Proposition: item.Proposition, FromRun: true})
		}
	}
	states := map[string]string{}
	for _, item := range knowledge {
		states[item.ID] = item.State
	}
	if len(knowledge) > 0 {
		query := strings.TrimSpace(request.Prompt + "\n" + trajectory.Summary.Answer)
		for _, hint := range observation.FindHints(knowledge, observation.HintQuery{Text: query, Limit: 8}) {
			existing = append(existing, existingKnowledge{ID: hint.KnowledgeID, Proposition: hint.Proposition})
		}
	}
	return existing, states
}

// projectKnowledge loads the full knowledge projection for a project. Unlike
// the hints endpoint it records no hint events, so extraction does not pollute
// hint telemetry.
func (a *Activities) projectKnowledge(ctx context.Context, project string) ([]observation.Knowledge, error) {
	// Best-effort context load: bounded so a stalled projection endpoint
	// costs a minute of nil context, not the whole activity window.
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	target := fmt.Sprintf("%s/v1/observations/knowledge?project=%s", a.TemporalityURL, url.QueryEscape(project))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if a.apiToken() != "" {
		request.Header.Set("Authorization", "Bearer "+a.apiToken())
	}
	response, err := a.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		return nil, fmt.Errorf("knowledge listing HTTP %d: %s", response.StatusCode, string(body))
	}
	var reply struct {
		Knowledge []observation.Knowledge `json:"knowledge"`
	}
	if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
		return nil, err
	}
	return reply.Knowledge, nil
}

// fetchRunEvents loads the complete event stream of one run from the journal.
func (a *Activities) fetchRunEvents(ctx context.Context, project, runID string) ([]observation.Event, error) {
	// The activity window is shared with the model call: an unbounded
	// pagination (a run with thousands of journaled deltas) used to eat the
	// whole StartToClose and the failure named no leg. 90s is generous for
	// the normal few pages and fails fast, with a named error, when the
	// journal is the slow one.
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var events []observation.Event
	cursor := ""
	for {
		query := fmt.Sprintf("project=%s&run=%s&limit=500", url.QueryEscape(project), url.QueryEscape(runID))
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.TemporalityURL+"/v1/observations/events?"+query, nil)
		if err != nil {
			return nil, err
		}
		if a.apiToken() != "" {
			request.Header.Set("Authorization", "Bearer "+a.apiToken())
		}
		response, err := a.HTTP.Do(request)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return nil, fmt.Errorf("journal events returned HTTP %d", response.StatusCode)
		}
		var page struct {
			Events     []observation.Event `json:"events"`
			NextCursor string              `json:"next_cursor"`
		}
		err = json.NewDecoder(response.Body).Decode(&page)
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		events = append(events, page.Events...)
		if page.NextCursor == "" || len(page.Events) == 0 {
			return events, nil
		}
		cursor = page.NextCursor
	}
}

// toEventLikes adapts journal events to the trajectory extraction input.
func toEventLikes(events []observation.Event) []EventLike {
	likes := make([]EventLike, 0, len(events))
	for _, event := range events {
		like := EventLike{EventID: event.EventID, OccurredAt: event.OccurredAt, Type: event.Type, Data: event.Data}
		like.Context.Run = event.Context.Run
		like.Context.Project = event.Context.Project
		likes = append(likes, like)
	}
	return likes
}

const extractionSystemPrompt = `You are the Temporality knowledge extractor.
You read one completed agent run and decide which durable facts are worth remembering for future runs in the same project.

Answer with a single JSON object and nothing else. No markdown fences, no commentary.
Schema:
{"candidates": [{"kind": "observation|claim", "proposition": "...", "topics": ["2-3 short lowercase themes"], "entities": ["named tools, files, services"], "evidence": ["event id from the trajectory"], "confidence": 0.0-1.0, "contradicts": "optional: existing knowledge id this run disproves"}], "hint_outcomes": [{"hint_id": "id of an offered hint from the context", "outcome": "helpful|harmful", "reason": "short phrase: what this run proved about the hint"}]}

What qualifies:
- Facts that will help a future run in this project: how it is built, tested, deployed; non-obvious tool or CLI behavior; environment quirks; verified workarounds; documentation that turned out to be stale.
- Negative results are valuable: what does NOT work, which documented instruction is wrong.
- "observation" = directly seen in a tool result; "claim" = conclusion inferred from several observations.

Rules:
- Every candidate MUST cite real event ids from the trajectory as evidence. No evidence, no candidate.
- topics are 0-3 short lowercase general themes for navigation, e.g. "testing", "docker", "ci", "configuration". Prefer established words over invented ones.
- entities are 0-3 concrete named artifacts the fact is about: tools ("pytest"), files ("docker-compose.yml"), services ("GitHub Actions"). Keep their natural spelling.
- Do not restate what successful verification and build commands already record automatically (for example "tests pass").
- Do not record the run's reasoning process, only its outcomes.
- Do not restate items of the existing knowledge listed in the context unless this run independently re-verified them; a verified repeat is valuable — state it again as a candidate citing this run's evidence.
- If the run directly disproves an item of the existing knowledge listed in the context, set contradicts to that item's id (shown in brackets) and state the corrected fact as the proposition.
- One self-contained sentence per proposition, in the language of the run.
- At most 5 candidates. An empty list is a valid answer: most runs teach nothing durable.

Hint outcomes (fill only when the context lists offered hints):
- "helpful" = the run used the hint and it clearly moved the result forward (a command worked, an error was avoided, the answer got grounded in it).
- "harmful" = following the hint wasted work or pushed the run in a wrong direction.
- A hint with no clear effect on the result must NOT appear in hint_outcomes; an empty or absent hint_outcomes is the expected answer for most runs. Every verdict carries a short reason — one phrase on what the run PROVED about the hint («повторилось на практике», «не сработало: rm теперь блокируется») — it becomes the recorded confirmation/refutation in the knowledge history.
- Only ids of hints listed in the context, each at most once.`

// renderExtractionContext builds the compact extraction context (§7): the
// task, the tool trajectory with citable event ids, the final answer, the
// existing knowledge the model restates on re-verification or contradicts on
// disproof, and the hints offered to this run whose usefulness it judges.
func renderExtractionContext(request KnowledgeExtractRequest, trajectory Trajectory, existing []existingKnowledge, offered []offeredHint) string {
	var b strings.Builder
	b.WriteString("Project: " + request.Project + "\nRun: " + request.RunID + "\n\n")
	b.WriteString("Task:\n" + truncateRunes(strings.TrimSpace(request.Prompt), extractionPromptLimit) + "\n")
	b.WriteString("\nTrajectory (event ids are citable as evidence):\n")
	// Completed steps (with outcomes) live on turns; trajectory.Tools only
	// carries the started snapshot.
	steps := 0
	for _, turn := range trajectory.Turns {
		for _, step := range turn.Tools {
			steps++
			if steps > extractionMaxToolSteps {
				b.WriteString(fmt.Sprintf("... %d more tool steps skipped\n", trajectory.Summary.TotalTools-steps+1))
				break
			}
			status := "ok"
			if !step.Success {
				status = "failed"
			}
			line := "- " + step.Tool + " [" + status + "] " + step.EventID
			if step.Arguments != "" {
				line += " args=" + truncateRunes(step.Arguments, extractionArgsLimit)
			}
			if step.Output != "" {
				line += " -> " + strings.ReplaceAll(truncateRunes(step.Output, extractionOutputLimit), "\n", " ")
			}
			b.WriteString(line + "\n")
		}
	}
	if trajectory.Summary.FailedTools > 0 {
		b.WriteString(fmt.Sprintf("Failed tool steps: %d\n", trajectory.Summary.FailedTools))
	}
	if answer := strings.TrimSpace(trajectory.Summary.Answer); answer != "" {
		b.WriteString("\nFinal answer:\n" + truncateRunes(answer, extractionAnswerLimit) + "\n")
	}
	if len(existing) > 0 {
		b.WriteString("\nExisting knowledge (ids in brackets; set contradicts when the run disproves an item, restate an item only when this run re-verified it):\n")
		limit := len(existing)
		if limit > extractionMaxExisting {
			limit = extractionMaxExisting
		}
		for _, item := range existing[:limit] {
			b.WriteString("- [" + item.ID + "] " + truncateRunes(item.Proposition, 200) + "\n")
		}
	}
	if len(offered) > 0 {
		b.WriteString("\nHints offered to this run (hint ids in brackets; judge each in hint_outcomes only when the result clearly proves it helped or harmed):\n")
		for _, hint := range offered {
			b.WriteString("- [" + hint.HintID + "] " + truncateRunes(hint.Proposition, 200) + "\n")
		}
	}
	b.WriteString("\nAnswer with the JSON object only.")
	return b.String()
}

// extractionCompletion is the strict JSON shape the model must answer with.
type extractionCompletion struct {
	Candidates   []extractionCandidate   `json:"candidates"`
	HintOutcomes []extractionHintOutcome `json:"hint_outcomes"`
}

type extractionCandidate struct {
	Kind        string   `json:"kind"`
	Proposition string   `json:"proposition"`
	Topics      []string `json:"topics"`
	Entities    []string `json:"entities"`
	Evidence    []string `json:"evidence"`
	Confidence  float64  `json:"confidence"`
	Contradicts string   `json:"contradicts"`
}

type extractionHintOutcome struct {
	HintID  string `json:"hint_id"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// parseExtractionCandidates tolerates reasoning blocks, fences and prose
// around the JSON payload (see modeljson.go).
func parseExtractionCandidates(content string) (extractionCompletion, error) {
	payload, _ := extractJSONObject(content)
	var parsed extractionCompletion
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
		return extractionCompletion{}, fmt.Errorf("model returned invalid JSON: %w (model output: %.200s)", err, strings.TrimSpace(content))
	}
	return parsed, nil
}

// validateExtractionCandidates enforces the extractor contract (§8): supported
// kind, self-contained proposition, and evidence refs that point at real
// events of this run — hallucinated refs are dropped, and a candidate left
// without any valid evidence is dropped entirely. Near-duplicates of existing
// knowledge are counted and skipped (§14); candidates whose id already exists
// as prior project knowledge are marked Existing so the caller strengthens the
// node instead of re-proposing it, while restatements recorded by this run
// itself (remember) stay skipped — they are not independent re-derivation.
func validateExtractionCandidates(raw []extractionCandidate, knownEvents map[string]bool, existing []existingKnowledge, states map[string]string, project string) (accepted []KnowledgeCandidate, duplicates, invalid int) {
	seen := make(map[string]bool, len(raw))
	existingIDs := make(map[string]bool, len(existing))
	for _, item := range existing {
		existingIDs[item.ID] = true
	}
	for _, item := range raw {
		proposition := strings.Join(strings.Fields(strings.TrimSpace(item.Proposition)), " ")
		runes := utf8.RuneCountInString(proposition)
		if proposition == "" || runes < 12 || runes > 600 {
			invalid++
			continue
		}
		kind := item.Kind
		if kind == "" {
			kind = "claim"
		}
		if kind != "observation" && kind != "claim" {
			invalid++
			continue
		}
		evidence := make([]string, 0, len(item.Evidence))
		for _, ref := range item.Evidence {
			ref = strings.TrimSpace(ref)
			if ref != "" && knownEvents[ref] && !containsStr(evidence, ref) {
				evidence = append(evidence, ref)
			}
		}
		if len(evidence) == 0 {
			// Knowledge without verifiable origin is not a result (§8-9).
			invalid++
			continue
		}
		id := extractionKnowledgeID(project, proposition)
		confidence := item.Confidence
		if confidence < 0 || confidence > 1 {
			confidence = 0
		}
		contradicts := strings.TrimSpace(item.Contradicts)
		if contradicts != "" && (contradicts == id || !existingIDs[contradicts] || terminalKnowledgeState(states[contradicts])) {
			// Self-contradiction, a hallucinated id, or a terminal node the
			// projection would refuse to challenge: keep the fact, drop the ref.
			contradicts = ""
		}
		duplicate := false
		rewired := false
		for _, ex := range existing {
			if contradicts == ex.ID {
				// An explicit contradiction carries the corrected fact — it is
				// the replacement, not a restatement.
				continue
			}
			if id == ex.ID && !ex.FromRun {
				// Exact re-derivation of prior project knowledge is not a
				// duplicate: the Existing flag below routes it to strengthening
				// so re-confirmation reinforces the node (§14).
				break
			}
			if id == ex.ID || propositionSimilar(proposition, ex.Proposition) {
				if !ex.FromRun && recoverableKnowledgeState(states[ex.ID]) {
					// A paraphrase re-derivation of prior project knowledge in a
					// recoverable state: the id hash cannot see the paraphrase,
					// but the fact is the same — rewire the candidate onto that
					// node so the workflow's confirm (extraction-reverification)
					// strengthens it and resets its aging clock. Dropping it as a
					// duplicate starved exactly the nodes waiting for evidence —
					// challenged nodes never recovered, and «strengthened 0» was
					// the measured result on a live installation.
					accepted = append(accepted, KnowledgeCandidate{
						KnowledgeID: ex.ID,
						Kind:        kind,
						Proposition: proposition,
						Topics:      normalizeAreaLabels(item.Topics),
						Entities:    normalizeAreaLabels(item.Entities),
						Confidence:  confidence,
						Evidence:    evidence,
						Existing:    true,
					})
					seen[ex.ID] = true
					rewired = true
					break
				}
				// A this-run restatement (the run already recorded it via
				// remember) or a near-duplicate of terminal/unknown knowledge:
				// skipped, no second node.
				duplicate = true
				break
			}
		}
		if rewired {
			continue
		}
		if duplicate {
			duplicates++
			continue
		}
		if seen[id] {
			duplicates++
			continue
		}
		if len(accepted) >= extractionMaxCandidates {
			continue
		}
		seen[id] = true
		accepted = append(accepted, KnowledgeCandidate{
			KnowledgeID: id,
			Kind:        kind,
			Proposition: proposition,
			Topics:      normalizeAreaLabels(item.Topics),
			Entities:    normalizeAreaLabels(item.Entities),
			Confidence:  confidence,
			Evidence:    evidence,
			Existing:    states[id] != "" && states[id] != "invalidated" && states[id] != "superseded" && states[id] != "corrected",
			Contradicts: contradicts,
		})
	}
	return accepted, duplicates, invalid
}

// recoverableKnowledgeState reports whether a knowledge node may still move
// through the lifecycle: re-derivation confirmations (exact or rewired
// paraphrases) are refused on terminal states by the projection anyway, so
// the rewiring path skips them up front.
func recoverableKnowledgeState(state string) bool {
	switch state {
	case "", "proposed", "confirmed", "challenged":
		return true
	}
	return false
}

// resurrectChallenged rewires a freshly re-derived candidate onto an existing
// CHALLENGED node with a near-identical proposition. The re-derivation is
// exactly the evidence a challenge waits for: the workflow's emit turns the
// candidate into knowledge.confirmed (rule extraction-reverification.v1) and
// the node leaves the dead corner — challenged ranks last in hints, so it
// can rarely earn a confirming verdict by being offered, and the exact-id
// hash never sees a paraphrase. The whole project projection is in scope, so
// a challenge that never made it into the hint window still gets its chance.
func resurrectChallenged(accepted []KnowledgeCandidate, knowledge []observation.Knowledge) []KnowledgeCandidate {
	var challenged []observation.Knowledge
	for _, item := range knowledge {
		if item.State == "challenged" {
			challenged = append(challenged, item)
		}
	}
	if len(challenged) == 0 {
		return accepted
	}
	for i := range accepted {
		if accepted[i].Existing || accepted[i].Contradicts != "" {
			continue // strengthened nodes and explicit contradictions already route
		}
		for _, item := range challenged {
			if propositionSimilar(accepted[i].Proposition, item.Proposition) {
				accepted[i] = KnowledgeCandidate{
					KnowledgeID: item.ID,
					Kind:        accepted[i].Kind,
					Proposition: accepted[i].Proposition,
					Topics:      accepted[i].Topics,
					Entities:    accepted[i].Entities,
					Confidence:  accepted[i].Confidence,
					Evidence:    accepted[i].Evidence,
					Existing:    true,
				}
				break
			}
		}
	}
	return accepted
}

// terminalKnowledgeState reports whether a knowledge state admits no further
// lifecycle transitions.
func terminalKnowledgeState(state string) bool {
	return state == "invalidated" || state == "superseded" || state == "corrected"
}

// normalizeAreaLabels cleans model-provided topics/entities into stable facet
// values: collapsed whitespace, capped length and count, deduplicated
// case-insensitively. Empty results are nil so the emit path omits the field.
func normalizeAreaLabels(values []string) []string {
	var normalized []string
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
		if value == "" || utf8.RuneCountInString(value) > 48 {
			continue
		}
		key := strings.ToLower(value)
		if seen[key] {
			continue
		}
		seen[key] = true
		normalized = append(normalized, value)
		if len(normalized) == 3 {
			break
		}
	}
	return normalized
}

// agingCandidates selects stale knowledge for the aging sweep (rule
// aging.v1): OFFERED proposals unconfirmed and unused past AgingThreshold,
// and OFFERED confirmed items nothing re-verified past
// ConfirmedAgingThreshold — «подтверждённое когда-то» не делает знание
// истинным навсегда, и вопрос «а не устарело ли?» должен задаваться всем
// типам знаний. Items never OFFERED to any run are skipped: «не
// использовано» без шанса быть использованным — не сигнал сомнения, а
// отсутствие спроса; карать их за неиспользование — значит переводить в
// challenged весь сток памяти (the 91% never-offered backlog measured on a
// live installation). The clock resets on confirming evidence only
// (re-derivation, use, a judged hint outcome) — hint offers do not reset it:
// an item that keeps being offered but never exercised is exactly the noise
// the sweep retires. Oldest first.
func agingCandidates(knowledge []observation.Knowledge, now time.Time) []AgingCandidate {
	var candidates []AgingCandidate
	for _, item := range knowledge {
		if item.HintOffers == 0 {
			continue // never surfaced: no usage signal exists to judge
		}
		threshold := AgingThreshold
		switch item.State {
		case "proposed":
		case "confirmed":
			threshold = ConfirmedAgingThreshold
		default:
			continue // challenged and terminal items are already under review
		}
		age := now.Sub(observation.LastEvidenceAt(item))
		if age < threshold {
			continue
		}
		candidates = append(candidates, AgingCandidate{KnowledgeID: item.ID, Proposition: item.Proposition, State: item.State, AgeDays: age.Hours() / 24})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].AgeDays > candidates[j].AgeDays })
	if len(candidates) > agingMaxPerPass {
		candidates = candidates[:agingMaxPerPass]
	}
	return candidates
}

// offeredHint is one hint this run was primed with, recovered from its own
// trajectory so the extractor can judge outcomes against real offers only.
type offeredHint struct {
	HintID      string
	KnowledgeID string
	Proposition string
}

// offeredHints lists the hints offered to this run, deduplicated by hint id
// (duplicate offers of one hint exist in degenerate trajectories).
func offeredHints(events []observation.Event) []offeredHint {
	var hints []offeredHint
	seen := make(map[string]bool)
	for _, event := range events {
		if event.Type != "hint.offered" {
			continue
		}
		hintID := stringField(event.Data, "hint_id")
		knowledgeID := stringField(event.Data, "knowledge_id")
		if hintID == "" || knowledgeID == "" || seen[hintID] {
			continue
		}
		seen[hintID] = true
		hints = append(hints, offeredHint{HintID: hintID, KnowledgeID: knowledgeID, Proposition: stringField(event.Data, "proposition")})
	}
	return hints
}

// validateHintOutcomes keeps only judgments a real offer can back: known hint
// ids, helpful|harmful verdicts, one per hint. Anything else the model produced
// is silently dropped — outcomes feed ranking, so hallucinated ids must not.
func validateHintOutcomes(raw []extractionHintOutcome, offered []offeredHint) []HintOutcome {
	if len(raw) == 0 || len(offered) == 0 {
		return nil
	}
	byID := make(map[string]offeredHint, len(offered))
	for _, hint := range offered {
		byID[hint.HintID] = hint
	}
	seen := make(map[string]bool, len(raw))
	outcomes := make([]HintOutcome, 0, len(raw))
	for _, item := range raw {
		hintID := strings.TrimSpace(item.HintID)
		outcome := strings.TrimSpace(item.Outcome)
		hint, known := byID[hintID]
		if !known || seen[hintID] || (outcome != "helpful" && outcome != "harmful") {
			continue
		}
		seen[hintID] = true
		outcomes = append(outcomes, HintOutcome{HintID: hintID, KnowledgeID: hint.KnowledgeID, Outcome: outcome, Reason: truncateRunes(strings.TrimSpace(item.Reason), 200)})
	}
	if len(outcomes) == 0 {
		return nil
	}
	return outcomes
}

// hintUsageFeedback classifies every hint offered to this run as used or
// ignored by matching each proposition's distinctive terms against what the
// run actually produced (docs/knowledge-evolution.md §2 Hint: applied context
// and influence must stay determinable). Deterministic and cheap, it grounds
// reuse accounting in observed work instead of the bare fact of injection.
func hintUsageFeedback(events []observation.Event, trajectory Trajectory) []HintFeedback {
	corpus := usageCorpusTokens(trajectory)
	feedback := make([]HintFeedback, 0)
	for _, hint := range offeredHints(events) {
		used, matched := hintReflected(hint.Proposition, corpus)
		feedback = append(feedback, HintFeedback{HintID: hint.HintID, KnowledgeID: hint.KnowledgeID, Proposition: hint.Proposition, Used: used, MatchedBy: matched})
	}
	return feedback
}

// usageCorpusTokens gathers the token set of everything the run produced: the
// final answer plus every tool invocation's name and arguments. Tool output is
// deliberately excluded — echoes of retrieved documents would mark every
// consulted hint as used.
func usageCorpusTokens(trajectory Trajectory) map[string]bool {
	var b strings.Builder
	b.WriteString(trajectory.Summary.Answer)
	for _, turn := range trajectory.Turns {
		for _, step := range turn.Tools {
			b.WriteString(" " + step.Tool + " " + step.Arguments)
		}
	}
	return propositionTokens(b.String())
}

// hintReflected decides whether a hint's proposition is reflected in the run's
// output tokens: two or more distinctive shared terms count as use, and a
// single long rare term (≥8 runes, e.g. a unique service or CLI name) counts
// alone. Matched terms come back prefixed like hint.offered's matched_by so the
// UI renders both the same way.
func hintReflected(proposition string, corpus map[string]bool) (bool, []string) {
	tokens := propositionTokens(proposition)
	matched := make([]string, 0, len(tokens))
	for token := range tokens {
		if corpus[token] {
			matched = append(matched, token)
		}
	}
	sort.Strings(matched)
	if len(matched) > 8 {
		matched = matched[:8]
	}
	used := len(matched) >= 2 || (len(matched) == 1 && len([]rune(matched[0])) >= 8)
	if !used {
		return false, nil
	}
	return true, prefixedTerms(matched)
}

func prefixedTerms(values []string) []string {
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = "term:" + value
	}
	return result
}

// propositionSimilar reports whether two propositions are near-duplicates.
// Conservative Jaccard over content tokens with a minimum shared-token floor:
// better to let a near-duplicate through than to silently swallow a new fact.
func propositionSimilar(a, b string) bool {
	ta, tb := propositionTokens(a), propositionTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	shared := 0
	for token := range ta {
		if tb[token] {
			shared++
		}
	}
	if shared < 3 {
		return false
	}
	union := len(ta) + len(tb) - shared
	return float64(shared)/float64(union) >= 0.75
}

// propositionTokens splits text into lowercase content tokens, mirroring the
// journal's term matching so extractor dedup agrees with hint retrieval.
func propositionTokens(value string) map[string]bool {
	const stopwords = "a an and are as at be by for from in into is it of on or the to with this that was were как для или это что при по из на с и к от не но же бы за"
	ignored := make(map[string]bool)
	for _, word := range strings.Fields(stopwords) {
		ignored[word] = true
	}
	result := make(map[string]bool)
	var builder strings.Builder
	flush := func() {
		word := builder.String()
		if len([]rune(word)) > 1 && !ignored[word] {
			result[word] = true
		}
		builder.Reset()
	}
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			builder.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return result
}
