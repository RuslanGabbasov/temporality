package main

// Work OS supervisor analysis (docs/personal-work-os.md §5, audit §5): the
// engine behind the personal inbox. An incoming message becomes an inbox item
// in `processing`; the analysis runs ASYNC and only ever fills a PROPOSAL —
// no obligation is created without an explicit accept (autonomy level 1–2).
//
// The split that keeps it honest:
//   - the MODEL extracts intent, attributes and links (every attribute with
//     source/confidence/justification/needs_confirmation — «Обогащение» §5.2);
//   - DETERMINISTIC code deduplicates against the open tasks (word-overlap of
//     normalized titles) and always wins over the model on conflicts;
//   - the KERNEL owns the state machine: processing → proposal_ready |
//     needs_clarification | failed, and the decision endpoints.
//
// The analyzer is injectable so tests run without an LLM; the default one is
// the supervisor model with a Russian system prompt and a context the kernel
// builds (projects, open tasks, people) — the model can only reference what
// it was shown.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// WorkProposalExpectation is the expectation slice of a delegation offer
// (audit §7.4): what the delegating person expects back, and when. The
// timestamp is a string like the proposal deadline (date-only is allowed).
type WorkProposalExpectation struct {
	ExpectedResult string `json:"expected_result,omitempty"`
	ExpectedAt     string `json:"expected_at,omitempty"`
}

// WorkProposalTask is the proposed task slice of the proposal JSON (audit §4).
// The deadline is kept as a string here: the sanitizer normalizes it to
// RFC3339 once, and accept turns it into the task row. OwnerID/Status/
// Expectation are the delegation-offer overrides (audit §7.4): the model never
// fills them — the delegate-human handler does.
type WorkProposalTask struct {
	Title            string                   `json:"title"`
	Description      string                   `json:"description"`
	Intent           string                   `json:"intent"`
	Priority         string                   `json:"priority"`
	Deadline         string                   `json:"deadline,omitempty"`
	DeadlineType     string                   `json:"deadline_type"`
	EstimatedMinutes *int                     `json:"estimated_minutes"`
	Tags             []string                 `json:"tags"`
	ProjectID        string                   `json:"project_id"`
	SagaID           string                   `json:"saga_id"`
	ParentTaskID     string                   `json:"parent_task_id"`
	OwnerID          string                   `json:"owner_id,omitempty"`
	Status           string                   `json:"status,omitempty"`
	Expectation      *WorkProposalExpectation `json:"expectation,omitempty"`
}

// WorkProposalField is one «Обогащение» entry: every proposed attribute says
// where it came from, how sure the source is and whether the user must
// confirm it (docs/personal-work-os.md §5.2).
type WorkProposalField struct {
	Field             string `json:"field"`
	Value             string `json:"value"`
	Source            string `json:"source"` // user | context | model
	Confidence        string `json:"confidence"`
	Justification     string `json:"justification"`
	NeedsConfirmation bool   `json:"needs_confirmation"`
}

type WorkProposalDuplicate struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

type WorkProposalParticipant struct {
	UserID     string `json:"user_id"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	Reason     string `json:"reason"`
	Confidence string `json:"confidence"`
}

type WorkProposalLinks struct {
	ProjectID     string                    `json:"project_id"`
	ProjectReason string                    `json:"project_reason"`
	SagaID        string                    `json:"saga_id"`
	SagaReason    string                    `json:"saga_reason"`
	Duplicates    []WorkProposalDuplicate   `json:"duplicates"`
	Participants  []WorkProposalParticipant `json:"participants"`
}

type WorkProposalClarification struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// WorkProposal is the `proposal` JSON of an inbox item (audit §4), plus
// dedupe_task_id: the existing task the accept should UPDATE instead of
// creating a new one (audit §5.3 «предложить обновление»).
type WorkProposal struct {
	Task           WorkProposalTask            `json:"task"`
	Fields         []WorkProposalField         `json:"fields"`
	Links          WorkProposalLinks           `json:"links"`
	Question       string                      `json:"question"`
	Clarifications []WorkProposalClarification `json:"clarifications"`
	DedupeTaskID   string                      `json:"dedupe_task_id,omitempty"`
}

// workOSAnalyzer turns one inbox item into a classification and a proposal.
// The engine (not the analyzer) owns dedupe and the state flip, so a stub in
// tests only needs to return the proposal.
type workOSAnalyzer func(ctx context.Context, item *workspace.WorkInboxItem, user *workspace.User) (classification string, proposal *WorkProposal, err error)

// Proposal sanitizer caps (malformed output must never panic or smuggle
// unbounded text into the UI).
const (
	workCapTitle       = 300
	workCapDescription = 4000
	workCapIntent      = 2000
	workCapQuestion    = 500
	workCapValue       = 500
	workCapTag         = 64
	workCapTags        = 10
	workCapFields      = 40
	workCapDuplicates  = 10
	workCapPeople      = 10
	workCapClarify     = 20
	workCapRef         = 200
	workCapAnswer      = 1000
)

var workOSClassifications = map[string]bool{
	"task": true, "commitment": true, "idea": true, "info": true, "reminder": true,
	"request": true, "delegation_offer": true, "decision": true, "agent_result": true,
}

// normalizeWorkClassification folds unknown labels to "info": a message we
// failed to classify must never read as an obligation.
func normalizeWorkClassification(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workOSClassifications[v] {
		return v
	}
	return "info"
}

func workTruncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if runes := []rune(s); len(runes) > max {
		return string(runes[:max])
	}
	return s
}

// sanitizeWorkProposal parses the model answer into a WorkProposal: strict
// JSON (de-fenced), normalized vocabularies and hard caps. Anything that is
// not JSON is an error — the caller marks the item failed and keeps the
// original text. A suggested deadline stays suggested; a deadline without a
// stated type degrades to suggested, never to an obligation.
func sanitizeWorkProposal(content string) (string, *WorkProposal, error) {
	raw := strings.TrimSpace(content)
	if start := strings.Index(raw, "{"); start >= 0 {
		if end := strings.LastIndex(raw, "}"); end > start {
			raw = raw[start : end+1]
		}
	}
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	var parsed struct {
		Classification string                      `json:"classification"`
		Task           WorkProposalTask            `json:"task"`
		Fields         []WorkProposalField         `json:"fields"`
		Links          WorkProposalLinks           `json:"links"`
		Question       string                      `json:"question"`
		Clarifications []WorkProposalClarification `json:"clarifications"`
		DedupeTaskID   string                      `json:"dedupe_task_id"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return "", nil, fmt.Errorf("model answer is not valid JSON: %w", err)
	}

	task := WorkProposalTask{
		Title:        workTruncate(parsed.Task.Title, workCapTitle),
		Description:  workTruncate(parsed.Task.Description, workCapDescription),
		Intent:       workTruncate(parsed.Task.Intent, workCapIntent),
		ProjectID:    workTruncate(parsed.Task.ProjectID, workCapRef),
		SagaID:       workTruncate(parsed.Task.SagaID, workCapRef),
		ParentTaskID: workTruncate(parsed.Task.ParentTaskID, workCapRef),
	}
	if p := strings.TrimSpace(parsed.Task.Priority); p != "" {
		task.Priority = workspace.NormalizeWorkPriority(p)
	}
	deadline := strings.TrimSpace(parsed.Task.Deadline)
	if deadline != "" {
		parsed, err := parseWorkTimeValue(deadline, true)
		if err != nil {
			return "", nil, fmt.Errorf("model answer has an invalid deadline %q: %w", deadline, err)
		}
		task.Deadline = parsed.UTC().Format(time.RFC3339)
	}
	switch dt := strings.ToLower(strings.TrimSpace(parsed.Task.DeadlineType)); {
	case dt == "hard" || dt == "target" || dt == "suggested" || dt == "none":
		task.DeadlineType = dt
	case task.Deadline != "":
		// A deadline the model could not classify is a recommendation, not
		// an obligation (§4.1 «Типы сроков»).
		task.DeadlineType = "suggested"
	default:
		task.DeadlineType = "none"
	}
	if parsed.Task.EstimatedMinutes != nil {
		est := *parsed.Task.EstimatedMinutes
		if est < 0 {
			task.EstimatedMinutes = nil
		} else {
			task.EstimatedMinutes = &est
		}
	}
	tags := []string{}
	seenTags := map[string]bool{}
	for _, tag := range parsed.Task.Tags {
		tag = workTruncate(tag, workCapTag)
		if tag == "" || seenTags[strings.ToLower(tag)] {
			continue
		}
		seenTags[strings.ToLower(tag)] = true
		tags = append(tags, tag)
		if len(tags) == workCapTags {
			break
		}
	}
	task.Tags = tags

	fields := make([]WorkProposalField, 0, len(parsed.Fields))
	for _, f := range parsed.Fields {
		if len(fields) == workCapFields {
			break
		}
		field := workTruncate(f.Field, workCapRef)
		if field == "" {
			continue
		}
		source := strings.ToLower(strings.TrimSpace(f.Source))
		if source != "user" && source != "context" && source != "model" {
			source = "model"
		}
		confidence := strings.ToLower(strings.TrimSpace(f.Confidence))
		if confidence != "high" && confidence != "medium" && confidence != "low" {
			confidence = "low"
		}
		fields = append(fields, WorkProposalField{
			Field: field, Value: workTruncate(f.Value, workCapValue),
			Source: source, Confidence: confidence,
			Justification:     workTruncate(f.Justification, workCapValue),
			NeedsConfirmation: f.NeedsConfirmation,
		})
	}

	links := WorkProposalLinks{
		ProjectID:     workTruncate(parsed.Links.ProjectID, workCapRef),
		ProjectReason: workTruncate(parsed.Links.ProjectReason, workCapValue),
		SagaID:        workTruncate(parsed.Links.SagaID, workCapRef),
		SagaReason:    workTruncate(parsed.Links.SagaReason, workCapValue),
		Duplicates:    []WorkProposalDuplicate{},
		Participants:  []WorkProposalParticipant{},
	}
	for _, d := range parsed.Links.Duplicates {
		if len(links.Duplicates) == workCapDuplicates {
			break
		}
		id := workTruncate(d.TaskID, workCapRef)
		if id == "" {
			continue
		}
		links.Duplicates = append(links.Duplicates, WorkProposalDuplicate{
			TaskID: id, Title: workTruncate(d.Title, workCapTitle),
			Reason: workTruncate(d.Reason, workCapValue),
		})
	}
	for _, p := range parsed.Links.Participants {
		if len(links.Participants) == workCapPeople {
			break
		}
		id := workTruncate(p.UserID, workCapRef)
		if id == "" {
			continue
		}
		confidence := strings.ToLower(strings.TrimSpace(p.Confidence))
		if confidence != "high" && confidence != "medium" && confidence != "low" {
			confidence = "low"
		}
		links.Participants = append(links.Participants, WorkProposalParticipant{
			UserID: id, Name: workTruncate(p.Name, workCapTitle),
			Role:   workspace.NormalizeParticipantRole(p.Role),
			Reason: workTruncate(p.Reason, workCapValue), Confidence: confidence,
		})
	}

	clarifications := make([]WorkProposalClarification, 0, len(parsed.Clarifications))
	for _, c := range parsed.Clarifications {
		if len(clarifications) == workCapClarify {
			break
		}
		clarifications = append(clarifications, WorkProposalClarification{
			Question: workTruncate(c.Question, workCapQuestion),
			Answer:   workTruncate(c.Answer, workCapAnswer),
		})
	}

	return normalizeWorkClassification(parsed.Classification), &WorkProposal{
		Task: task, Fields: fields, Links: links,
		Question:       workTruncate(parsed.Question, workCapQuestion),
		Clarifications: clarifications,
		DedupeTaskID:   workTruncate(parsed.DedupeTaskID, workCapRef),
	}, nil
}

// decodeWorkProposal reads the stored proposal JSON back; garbage degrades to
// an empty proposal instead of failing the row.
func decodeWorkProposal(raw json.RawMessage) *WorkProposal {
	p := &WorkProposal{}
	if len(raw) == 0 {
		return p
	}
	if err := json.Unmarshal(raw, p); err != nil {
		return &WorkProposal{}
	}
	return p
}

// mergeWorkClarifications keeps the whole clarification history: the stored
// pairs first, then anything new the re-analysis added.
func mergeWorkClarifications(old, fresh []WorkProposalClarification) []WorkProposalClarification {
	out := append([]WorkProposalClarification{}, old...)
	seen := map[string]bool{}
	for _, c := range old {
		seen[c.Question+"\x00"+c.Answer] = true
	}
	for _, c := range fresh {
		key := c.Question + "\x00" + c.Answer
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

// ensureWorkProposalFields backfills «Обогащение» entries so every proposed
// attribute carries source/confidence/justification/needs_confirmation —
// including proposals from analyzers that forgot them. Backfilled entries are
// honest: low confidence, needs confirmation.
func ensureWorkProposalFields(p *WorkProposal) {
	have := map[string]bool{}
	for _, f := range p.Fields {
		have[strings.ToLower(strings.TrimSpace(f.Field))] = true
	}
	add := func(field, value string) {
		value = strings.TrimSpace(value)
		if value == "" || have[field] {
			return
		}
		have[field] = true
		p.Fields = append(p.Fields, WorkProposalField{
			Field: field, Value: workTruncate(value, workCapValue),
			Source: "model", Confidence: "low",
			Justification:     "предложено без отдельного обоснования",
			NeedsConfirmation: true,
		})
	}
	add("title", p.Task.Title)
	add("description", p.Task.Description)
	add("intent", p.Task.Intent)
	add("priority", p.Task.Priority)
	add("deadline", p.Task.Deadline)
	add("deadline_type", p.Task.DeadlineType)
	if p.Task.EstimatedMinutes != nil {
		add("estimated_minutes", fmt.Sprintf("%d", *p.Task.EstimatedMinutes))
	}
	if len(p.Task.Tags) > 0 {
		add("tags", strings.Join(p.Task.Tags, ", "))
	}
	add("project_id", p.Links.ProjectID)
	add("saga_id", p.Links.SagaID)
}

// workOSStopwords are the minimal Russian (and a few English) function words
// dropped before title-overlap dedupe.
var workOSStopwords = map[string]bool{
	"и": true, "в": true, "во": true, "не": true, "что": true, "он": true, "на": true,
	"я": true, "с": true, "со": true, "а": true, "то": true, "все": true, "она": true,
	"так": true, "его": true, "но": true, "да": true, "ты": true, "к": true, "у": true,
	"же": true, "вы": true, "за": true, "бы": true, "по": true, "только": true, "ее": true,
	"мне": true, "было": true, "вот": true, "от": true, "меня": true, "еще": true, "нет": true,
	"о": true, "из": true, "ему": true, "теперь": true, "для": true, "мы": true, "тебя": true,
	"их": true, "чем": true, "была": true, "сам": true, "чтоб": true, "без": true, "будто": true,
	"чего": true, "раз": true, "тоже": true, "себе": true, "под": true, "будет": true, "ж": true,
	"тогда": true, "кто": true, "этот": true, "того": true, "потому": true, "этого": true,
	"какой": true, "совсем": true, "ним": true, "здесь": true, "этом": true, "один": true,
	"почти": true, "мой": true, "тем": true, "чтобы": true, "нее": true, "сейчас": true,
	"были": true, "куда": true, "зачем": true, "всех": true, "никогда": true, "можно": true,
	"при": true, "наконец": true, "два": true, "об": true, "другой": true, "хоть": true,
	"после": true, "над": true, "больше": true, "тот": true, "через": true, "эти": true,
	"нас": true, "про": true, "всего": true, "них": true, "какая": true, "много": true,
	"разве": true, "три": true, "эту": true, "моя": true, "впрочем": true, "хорошо": true,
	"свою": true, "этой": true, "перед": true, "иногда": true, "лучше": true, "чуть": true,
	"том": true, "нельзя": true, "такой": true, "им": true, "более": true, "всегда": true,
	"конечно": true, "всю": true, "между": true, "до": true, "уже": true, "или": true,
	"если": true, "ни": true, "быть": true, "был": true, "него": true, "вас": true,
	"вам": true, "ведь": true, "там": true, "потом": true, "себя": true, "ничего": true,
	"ей": true, "могут": true, "они": true, "тут": true, "где": true, "есть": true,
	"надо": true, "ней": true, "the": true, "a": true, "an": true, "of": true, "to": true,
	"in": true, "for": true, "and": true, "on": true, "with": true, "is": true, "at": true,
}

// workOSTitleWords normalizes a title into its content words: lowercased,
// punctuation folded to spaces, stopwords dropped.
func workOSTitleWords(title string) []string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if r >= 'a' && r <= 'z' || r >= 'а' && r <= 'я' || r == 'ё' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	words := []string{}
	seen := map[string]bool{}
	for _, w := range strings.Fields(b.String()) {
		if workOSStopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		words = append(words, w)
	}
	return words
}

// workOSTitleMatch scores two titles: overlap of the content words (exact or
// prefix — Russian morphology turns «разобрать» into «разобраться»), plus
// full containment of one normalized title in the other.
func workOSTitleMatch(a, b string) (float64, bool) {
	wa, wb := workOSTitleWords(a), workOSTitleWords(b)
	if len(wa) == 0 || len(wb) == 0 {
		return 0, false
	}
	matched := 0
	used := map[int]bool{}
	for _, wordA := range wa {
		for j, wordB := range wb {
			if used[j] || !workWordsSimilar(wordA, wordB) {
				continue
			}
			used[j] = true
			matched++
			break
		}
	}
	union := len(wa) + len(wb) - matched
	score := float64(matched) / float64(union)
	na, nb := strings.Join(wa, " "), strings.Join(wb, " ")
	contained := strings.Contains(na, nb) || strings.Contains(nb, na)
	return score, contained || score >= 0.5
}

// workWordsSimilar treats two words as one when equal or when one is a long
// enough prefix of the other (a crude Russian stemmer — good enough for
// title dedupe, and it never fires on short words).
func workWordsSimilar(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) < 4 || len(rb) < 4 {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// workOSApplyDedupe runs the deterministic dedupe (audit §5.3): normalized
// title overlap against the user's open tasks. Deterministic results merge
// with the model's and win on conflicts; the best match becomes
// dedupe_task_id so accept proposes an UPDATE, not a duplicate.
func workOSApplyDedupe(p *WorkProposal, candidates []workspace.WorkTask) {
	type scored struct {
		entry WorkProposalDuplicate
		score float64
	}
	matches := []scored{}
	known := map[string]bool{}
	for _, t := range candidates {
		known[t.ID] = true
		if strings.TrimSpace(p.Task.Title) == "" {
			continue
		}
		score, ok := workOSTitleMatch(p.Task.Title, t.Title)
		if !ok {
			continue
		}
		reason := fmt.Sprintf("похожий заголовок: совпадение %.0f%% слов", score*100)
		if score < 0.5 {
			reason = "заголовок входит в название существующей задачи"
		}
		matches = append(matches, scored{
			entry: WorkProposalDuplicate{TaskID: t.ID, Title: t.Title, Reason: reason},
			score: score,
		})
	}
	// Deterministic matches first (best score), then model-only suggestions.
	for i := 0; i < len(matches); i++ {
		for j := i + 1; j < len(matches); j++ {
			if matches[j].score > matches[i].score {
				matches[i], matches[j] = matches[j], matches[i]
			}
		}
	}
	merged := []WorkProposalDuplicate{}
	seen := map[string]bool{}
	for _, m := range matches {
		merged = append(merged, m.entry)
		seen[m.entry.TaskID] = true
	}
	for _, d := range p.Links.Duplicates {
		if seen[d.TaskID] {
			continue // deterministic entry wins the conflict
		}
		seen[d.TaskID] = true
		merged = append(merged, d)
	}
	p.Links.Duplicates = merged
	if len(matches) > 0 {
		p.DedupeTaskID = matches[0].entry.TaskID
	} else if p.DedupeTaskID != "" && !known[p.DedupeTaskID] {
		// Never trust a model id that names no task we know.
		p.DedupeTaskID = ""
	}
}

// workOSSystemPrompt implements §5.2 of docs/personal-work-os.md: extraction,
// classification, link search in the supplied context, enrichment metadata
// and a question instead of an unjustified obligation.
const workOSSystemPrompt = `Ты — супервайзер персональной рабочей системы (Personal Work OS). Разбираешь входящие сообщения пользователя и готовишь предложение задачи. Правила (docs/personal-work-os.md §5.2):
- Извлеки намерение (intent), краткий заголовок (title), описание ожидаемого результата (description), срок (deadline, RFC3339) и тип срока (deadline_type: hard — жёсткое обязательство, target — целевой срок, suggested — рекомендация; рекомендованный срок никогда не повышай до обязательства), приоритет (critical|high|medium|low), трудоёмкость в минутах (estimated_minutes), теги (tags).
- Классифицируй сообщение: task, commitment, idea, info, reminder, request, delegation_offer, decision, agent_result.
- Найди подходящий проект (project_id) и сагу (saga_id) ТОЛЬКО из контекста; не выдумывай идентификаторы.
- Предложи участников (links.participants: user_id, name, роль contributor|reviewer|stakeholder, reason, confidence) только из списка людей контекста.
- Проверь, нет ли дубликата среди открытых задач пользователя (links.duplicates: task_id, title, reason; dedupe_task_id — задача, которую лучше обновить, а не создавать новую).
- КАЖДЫЙ предложенный атрибут задачи добавь в fields[]: field, value, source (user — прямо названо пользователем; context — из контекста; model — предположение модели), confidence (high|medium|low), justification (обоснование по-русски), needs_confirmation (true, если пользователь должен подтвердить).
- Не выдавай предположения за установленные факты. Если уверенности мало или данных не хватает — задай уточняющий вопрос (question) вместо необоснованного обязательства.
- Ответь СТРОГО одним JSON-объектом без markdown-разметки и пояснений:
{"classification": "task", "task": {"title": "", "description": "", "intent": "", "priority": "medium", "deadline": "", "deadline_type": "none", "estimated_minutes": 0, "tags": [], "project_id": "", "saga_id": "", "parent_task_id": ""}, "fields": [{"field": "", "value": "", "source": "model", "confidence": "low", "justification": "", "needs_confirmation": false}], "links": {"project_id": "", "project_reason": "", "saga_id": "", "saga_reason": "", "duplicates": [], "participants": []}, "question": "", "clarifications": []}`

// workOSAnalysisContext renders the context the model may reference: the user,
// today's date, open projects, the viewer's open tasks and the people list.
// The model cannot hallucinate a link it was never shown.
func workOSAnalysisContext(ctx context.Context, store workOSStore, user *workspace.User) string {
	var b strings.Builder
	name := strings.TrimSpace(user.Name)
	if name == "" {
		name = user.ID
	}
	fmt.Fprintf(&b, "Пользователь: %s (id: %s). Сегодня: %s.\n", name, user.ID, time.Now().UTC().Format("2006-01-02"))

	b.WriteString("Открытые проекты:\n")
	if projects, err := store.ListWorkProjects(ctx); err == nil {
		for i, p := range projects {
			if i == 30 {
				break
			}
			fmt.Fprintf(&b, "- id: %s | %s", p.ID, workTruncate(p.Name, 120))
			if d := workTruncate(p.Description, 120); d != "" {
				fmt.Fprintf(&b, " | %s", d)
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("Открытые задачи пользователя:\n")
	if tasks, err := store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: user.ID, Limit: 200}); err == nil {
		shown := 0
		for _, t := range tasks {
			if shown == 40 {
				break
			}
			if t.Status == workspace.WorkStatusDone || t.Status == workspace.WorkStatusCancelled || t.Status == workspace.WorkStatusArchived {
				continue
			}
			deadline := ""
			if t.Deadline != nil {
				deadline = t.Deadline.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(&b, "- id: %s | %s | %s | срок: %s | проект: %s\n",
				t.ID, workTruncate(t.Title, 120), t.Status, deadline, t.ProjectID)
			shown++
		}
	}

	b.WriteString("Люди (для предложения участников):\n")
	if users, err := store.ListUsers(ctx); err == nil {
		for i, u := range users {
			if i == 60 {
				break
			}
			fmt.Fprintf(&b, "- id: %s | %s", u.ID, workTruncate(u.Name, 120))
			if u.JobTitle != "" {
				fmt.Fprintf(&b, " | %s", workTruncate(u.JobTitle, 80))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// workOSClarificationsText renders the question/answer history so a re-run
// after `clarify` continues the conversation instead of restarting it.
func workOSClarificationsText(p *WorkProposal) string {
	if p == nil || len(p.Clarifications) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Предыдущие уточнения:\n")
	for _, c := range p.Clarifications {
		fmt.Fprintf(&b, "- вопрос: %s\n  ответ: %s\n", c.Question, c.Answer)
	}
	return b.String()
}

// defaultWorkOSAnalyzer is the supervisor-model analyzer: it only extracts
// and proposes — dedupe and the state flip stay deterministic in the engine.
func defaultWorkOSAnalyzer(store workOSStore, modelClient func(context.Context) (*llm.Client, error), log *slog.Logger) workOSAnalyzer {
	return func(ctx context.Context, item *workspace.WorkInboxItem, user *workspace.User) (string, *WorkProposal, error) {
		if modelClient == nil {
			return "", nil, errors.New("supervisor model is not configured")
		}
		modelCtx := withSupervisorPurpose(ctx, "work")
		client, err := modelClient(modelCtx)
		if err != nil {
			return "", nil, fmt.Errorf("supervisor model unavailable: %w", err)
		}
		var message strings.Builder
		message.WriteString(workOSAnalysisContext(modelCtx, store, user))
		message.WriteString("\nСообщение пользователя:\n" + item.Text + "\n")
		if item.SourceKind != "" || item.SourceTitle != "" {
			fmt.Fprintf(&message, "\nИсточник: %s %s\n", item.SourceKind, item.SourceTitle)
		}
		if clar := workOSClarificationsText(decodeWorkProposal(item.Proposal)); clar != "" {
			message.WriteString("\n" + clar)
		}
		completion, err := client.Complete(modelCtx, []llm.Message{
			{Role: "system", Content: workOSSystemPrompt},
			{Role: "user", Content: message.String()},
		}, nil)
		if err != nil {
			return "", nil, fmt.Errorf("supervisor model call failed: %w", err)
		}
		classification, proposal, err := sanitizeWorkProposal(completion.Content)
		if err != nil {
			if log != nil {
				log.Warn("work inbox proposal rejected", "item", item.ID, "error", err)
			}
			return "", nil, err
		}
		return classification, proposal, nil
	}
}

// analyzeInboxAsync runs the analysis off the request path (audit §11.4):
// POST /inbox never waits for an LLM call. At most one run per item.
func (r *workOSRoutes) analyzeInboxAsync(itemID, userID string) {
	r.mu.Lock()
	if r.inflight == nil {
		r.inflight = map[string]bool{}
	}
	if r.inflight[itemID] {
		r.mu.Unlock()
		return
	}
	r.inflight[itemID] = true
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.inflight, itemID)
			r.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		r.analyzeInboxNow(ctx, itemID)
	}()
}

// analyzeInboxNow performs one analysis pass. The item is re-read and the
// write is conditional on it still being `processing` — a decision that
// landed while the model was thinking always wins.
func (r *workOSRoutes) analyzeInboxNow(ctx context.Context, itemID string) {
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil {
		if r.log != nil {
			r.log.Warn("work inbox analysis: item load", "item", itemID, "error", err)
		}
		return
	}
	if item.State != workspace.WorkInboxProcessing {
		return
	}
	user := r.workOSUser(ctx, item.UserID)
	classification, proposal, err := r.analyzer(ctx, item, user)
	if err != nil {
		r.finishInboxAnalysis(ctx, itemID, func(it *workspace.WorkInboxItem) {
			it.State = workspace.WorkInboxFailed
			it.Error = err.Error()
		})
		return
	}
	if proposal == nil {
		proposal = &WorkProposal{}
	}
	proposal.Clarifications = mergeWorkClarifications(decodeWorkProposal(item.Proposal).Clarifications, proposal.Clarifications)
	workOSApplyDedupe(proposal, r.openWorkTasks(ctx, item.UserID))
	ensureWorkProposalFields(proposal)
	raw, err := json.Marshal(proposal)
	if err != nil {
		r.finishInboxAnalysis(ctx, itemID, func(it *workspace.WorkInboxItem) {
			it.State = workspace.WorkInboxFailed
			it.Error = err.Error()
		})
		return
	}
	state := workspace.WorkInboxProposalReady
	if strings.TrimSpace(proposal.Question) != "" {
		state = workspace.WorkInboxNeedsClarification
	}
	r.finishInboxAnalysis(ctx, itemID, func(it *workspace.WorkInboxItem) {
		it.Classification = normalizeWorkClassification(classification)
		it.Proposal = raw
		it.State = state
		it.Error = ""
	})
}

// finishInboxAnalysis applies the analysis result under the state lock and
// only while the item is still undecided.
func (r *workOSRoutes) finishInboxAnalysis(ctx context.Context, itemID string, apply func(*workspace.WorkInboxItem)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.State != workspace.WorkInboxProcessing {
		return
	}
	apply(item)
	if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil && r.log != nil {
		r.log.Warn("work inbox analysis: store", "item", itemID, "error", err)
	}
}

// requeueStuckInbox re-queues `processing` items older than 20s (max 3 per
// call) so a kernel restart can never strand an item mid-analysis.
func (r *workOSRoutes) requeueStuckInbox(ctx context.Context, userID string) {
	items, err := r.store.ListWorkInboxItems(ctx, userID, workspace.WorkInboxProcessing)
	if err != nil {
		return
	}
	cutoff := time.Now().UTC().Add(-20 * time.Second)
	requeued := 0
	for _, item := range items {
		if requeued == 3 {
			return
		}
		if item.UpdatedAt.After(cutoff) {
			continue
		}
		r.mu.Lock()
		busy := r.inflight[item.ID]
		r.mu.Unlock()
		if busy {
			continue
		}
		requeued++
		r.analyzeInboxAsync(item.ID, userID)
	}
}

// workOSUser resolves the item owner for the analyzer; unknown ids degrade to
// a bare identity instead of failing the analysis.
func (r *workOSRoutes) workOSUser(ctx context.Context, userID string) *workspace.User {
	if users, err := r.store.ListUsers(ctx); err == nil {
		for i := range users {
			if users[i].ID == userID {
				return &users[i]
			}
		}
	}
	return &workspace.User{ID: userID}
}

// openWorkTasks is the deterministic dedupe pool: the user's active tasks.
func (r *workOSRoutes) openWorkTasks(ctx context.Context, userID string) []workspace.WorkTask {
	tasks, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 500})
	if err != nil {
		return nil
	}
	out := make([]workspace.WorkTask, 0, len(tasks))
	for _, t := range tasks {
		if t.Status == workspace.WorkStatusDone || t.Status == workspace.WorkStatusCancelled || t.Status == workspace.WorkStatusArchived {
			continue
		}
		out = append(out, t)
	}
	return out
}
