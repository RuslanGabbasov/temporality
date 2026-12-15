package observation

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

type HintQuery struct {
	Text     string
	Entities []string
	Topics   []string
	Limit    int
	// Embedding is the semantic vector of the query text (computed by the
	// kernel with the supervisor embeddings model). Nil = no semantic tier.
	Embedding []float32
	// KnowledgeEmbeddings maps knowledge id → its stored vector; ids without a
	// vector are invisible to the semantic tier.
	KnowledgeEmbeddings map[string][]float32
	// ActiveSkills carries the digests of skills already attached to the agent
	// (plan-priming-relevance.md §7): a candidate whose content is mostly
	// covered by them is demoted for novelty (B5), never excluded — it may
	// still be a useful clarification the skill lacks.
	ActiveSkills []HintSkill
	// IssuedKnowledgeIDs lists knowledge already offered earlier in the same
	// run: re-offering it spends budget on repetition.
	IssuedKnowledgeIDs []string
	// TeamRunKnowledgeIDs names knowledge confirmed inside the querying agent's
	// team run tree (docs/agent-teams.md §8): every slot sees what earlier slots
	// learned, even when the lexical matcher would not rank it for this slot's
	// prompt. They are admitted as direct candidates a tier below entity
	// matches — visible everywhere, outranked by exact hits.
	TeamRunKnowledgeIDs []string
	// Now arms the re-verification clock: candidates nothing confirmed for
	// hintStaleAfterDays lose rank to fresh equals and carry a caution. Zero
	// disables the clock (pure matching, tests).
	Now time.Time
}

// HintSkill is one active skill of the querying agent: identity plus the
// budgeted digest that already sits in the agent's prompt.
type HintSkill struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

type Hint struct {
	HintID       string                `json:"hint_id,omitempty"`
	OfferEventID string                `json:"offer_event_id,omitempty"`
	KnowledgeID  string                `json:"knowledge_id"`
	Proposition  string                `json:"proposition"`
	State        string                `json:"state"`
	MatchedBy    []string              `json:"matched_by"`
	Caution      string                `json:"caution,omitempty"`
	Evidence     []Evidence            `json:"evidence,omitempty"`
	History      []KnowledgeTransition `json:"history"`
}

type hintCandidate struct {
	hint      Hint
	matchTier int
	kindTier  int
	// stateTier ranks trust: confirmed knowledge outranks proposals, and a
	// challenged item is offered last with its caution.
	stateTier int
	// staleTier (re-verification clock) demotes candidates nothing confirmed
	// for hintStaleAfterDays: time raises doubt, only evidence kills.
	staleTier    int
	lastEvidence time.Time
	// usefulTier (B4) demotes candidates whose recorded outcomes contradict
	// their usefulness and promotes proven-helpful ones at otherwise equal
	// rank: 0 helpful-dominant, 1 insufficient data, 2 harmful-dominant.
	usefulTier int
	// noveltyTier (B5) demotes candidates whose content is already covered by
	// the agent's active skills: 0 novel, 1 duplicating skill context.
	noveltyTier int
	// topic is the deterministic grouping key for per-topic diversity capping:
	// the alphabetically first topic, or "" when the item carries none.
	topic string
}

// Diversification thresholds (docs/plan-priming-relevance.md §9): after
// ranking, near-duplicate propositions are dropped so the budget is not spent
// on repeats, and one topic cannot crowd out everything else. Diversity is
// not a goal in itself — distinct same-topic rules survive up to the cap.
//
// Usefulness (B4) needs a minimum number of recorded outcomes before it may
// move a candidate at all: one lucky run proves nothing. Novelty (B5) fires on
// containment — the share of the candidate's own tokens already present in
// the active-skill digests — because a proposition is short and a skill digest
// is long, so plain Jaccard would undercount real duplication.
const (
	hintNearDupJaccard      = 0.8
	hintMaxPerTopic         = 2
	hintOutcomeMinSamples   = 3
	hintSkillDupContainment = 0.75
	// hintStaleAfterDays arms the re-verification clock: an item nothing
	// confirmed for this long is offered with a caution and demoted below
	// equally-matched fresh candidates. Mirrors the proposal aging horizon.
	hintStaleAfterDays = 14
)

// Semantic tier (docs/supervisor-model.md §6): candidates below every lexical
// tier, admitted only above a conservative cosine floor and capped per query
// so fuzzy wording cannot flood the budget.
const (
	hintSemanticTier     = 4
	hintSemanticMinScore = 0.5
	hintSemanticMaxAdmit = 3
)

// cosineSimilarity of two equal-length vectors; ok=false when lengths differ
// or either vector is (numerically) zero.
func cosineSimilarity(a, b []float32) (float32, bool) {
	if len(a) == 0 || len(a) != len(b) {
		return 0, false
	}
	var dot, normA, normB float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 {
		return 0, false
	}
	return float32(dot / (math.Sqrt(normA) * math.Sqrt(normB))), true
}

// CosineSimilarity is the exported form of cosineSimilarity for consumers
// outside the package (the supervisor's conflict-prediction neighbor lookup).
func CosineSimilarity(a, b []float32) (float32, bool) { return cosineSimilarity(a, b) }

// FindHints uses explainable exact entity/topic and lexical matching. It does
// not estimate truth or confidence and returns lifecycle/provenance alongside
// each candidate so the caller can present memory separately from tool output.
func FindHints(knowledge []Knowledge, query HintQuery) []Hint {
	if query.Limit <= 0 || query.Limit > 20 {
		query.Limit = 8
	}
	queryEntities := normalizedSet(query.Entities)
	queryTopics := normalizedSet(query.Topics)
	queryTokens := discriminativeTokens(query.Text, knowledge)
	queryPhrase := strings.ToLower(strings.TrimSpace(query.Text))
	candidates := make([]hintCandidate, 0)
	direct := make(map[string]hintCandidate)
	itemsByID := make(map[string]Knowledge, len(knowledge))
	issued := normalizedSet(query.IssuedKnowledgeIDs)
	skillTokens := activeSkillTokens(query.ActiveSkills)
	// Retired items that matched the query and name a live replacement: the
	// replacement — not the retired rule — is what the task actually needs.
	replacements := make([]struct {
		targetID, fromID string
		tier             int
	}, 0)
	for _, item := range knowledge {
		itemsByID[item.ID] = item
		if issued[strings.ToLower(item.ID)] {
			continue
		}
		matched, tier := matchKnowledge(item, queryEntities, queryTopics, queryTokens, queryPhrase)
		if retired := item.State == "invalidated" || item.State == "superseded" || item.State == "corrected"; retired {
			// A retired item never surfaces as an acting rule, but when it named
			// its successor the successor is offered in its place (one hop, with
			// the retired id as the explainable reason).
			if len(matched) > 0 && item.Replacement != "" && item.Replacement != item.ID {
				replacements = append(replacements, struct {
					targetID, fromID string
					tier             int
				}{targetID: item.Replacement, fromID: item.ID, tier: tier + 1})
			}
			continue
		}
		if len(matched) == 0 {
			continue
		}
		candidate, ok := makeHintCandidate(item, matched, tier, skillTokens)
		if !ok {
			continue
		}
		direct[item.ID] = candidate
		candidates = append(candidates, candidate)
	}
	// Semantic tier (docs/supervisor-model.md §6): recall for knowledge the
	// lexical tiers miss. Requires a query embedding and per-knowledge vectors;
	// candidates rank below every lexical tier and are capped so a fuzzy query
	// cannot flood the budget. Already-matched items are skipped — semantics
	// only adds what lexical matching missed.
	if len(query.Embedding) > 0 && len(query.KnowledgeEmbeddings) > 0 {
		type semanticHit struct {
			item  Knowledge
			score float32
		}
		hits := make([]semanticHit, 0)
		for _, item := range knowledge {
			if issued[strings.ToLower(item.ID)] {
				continue
			}
			if item.State == "invalidated" || item.State == "superseded" || item.State == "corrected" {
				continue
			}
			if _, already := direct[item.ID]; already {
				continue
			}
			vector, ok := query.KnowledgeEmbeddings[item.ID]
			if !ok {
				continue
			}
			score, ok := cosineSimilarity(query.Embedding, vector)
			if !ok || score < hintSemanticMinScore {
				continue
			}
			hits = append(hits, semanticHit{item: item, score: score})
		}
		sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
		for i, hit := range hits {
			if i >= hintSemanticMaxAdmit {
				break
			}
			matched := []string{fmt.Sprintf("semantic:%.2f", hit.score)}
			candidate, ok := makeHintCandidate(hit.item, matched, hintSemanticTier, skillTokens)
			if !ok {
				continue
			}
			candidates = append(candidates, candidate)
		}
	}
	// Team-run knowledge (docs/agent-teams.md §8): admitted without a lexical
	// match so later slots inherit what earlier slots confirmed mid-run. They
	// anchor graph expansion like any direct match, keeping dedup coherent.
	if len(query.TeamRunKnowledgeIDs) > 0 {
		teamRun := normalizedSet(query.TeamRunKnowledgeIDs)
		for _, item := range knowledge {
			// Knowledge ids are case-sensitive by identity but the handle is
			// matched case-insensitively, like every other query field.
			if !teamRun[strings.ToLower(item.ID)] || issued[item.ID] {
				continue
			}
			if _, already := direct[item.ID]; already {
				continue
			}
			candidate, ok := makeHintCandidate(item, []string{"team-run"}, 1, skillTokens)
			if !ok {
				continue
			}
			direct[item.ID] = candidate
			candidates = append(candidates, candidate)
		}
	}
	// Add one-hop graph neighbors after direct matches. The relationship and
	// source node are returned as the reason, so this expansion is inspectable.
	relatedSeen := make(map[string]bool)
	for _, expansion := range replacements {
		if _, already := direct[expansion.targetID]; already || relatedSeen[expansion.targetID] || issued[expansion.targetID] {
			continue
		}
		if target, found := itemsByID[expansion.targetID]; found {
			candidate, eligible := makeHintCandidate(target, []string{"replaces:" + expansion.fromID}, expansion.tier, skillTokens)
			if eligible {
				candidates = append(candidates, candidate)
				relatedSeen[expansion.targetID] = true
			}
		}
	}
	for _, source := range knowledge {
		for _, relation := range source.Relationships {
			targetID := relation.TargetID
			if directSource, ok := direct[source.ID]; ok {
				if _, already := direct[targetID]; already || relatedSeen[targetID] || issued[targetID] {
					continue
				}
				if target, found := itemsByID[targetID]; found {
					candidate, eligible := makeHintCandidate(target, []string{"related:" + relation.Type, "via:" + source.ID}, directSource.matchTier+1, skillTokens)
					if eligible {
						candidates = append(candidates, candidate)
						relatedSeen[targetID] = true
					}
				}
			}
			if directTarget, ok := direct[targetID]; ok {
				if _, already := direct[source.ID]; already || relatedSeen[source.ID] || issued[source.ID] {
					continue
				}
				candidate, eligible := makeHintCandidate(source, []string{"related:" + relation.Type, "via:" + targetID}, directTarget.matchTier+1, skillTokens)
				if eligible {
					candidates = append(candidates, candidate)
					relatedSeen[source.ID] = true
				}
			}
		}
	}
	// Re-verification clock (docs/knowledge-evolution.md): an item nothing
	// confirmed for hintStaleAfterDays is offered with a caution and demoted
	// below equally-matched fresh candidates — «подтверждённое когда-то» is
	// not «true forever», and time only raises doubt, never kills.
	if !query.Now.IsZero() {
		for i := range candidates {
			days := int(query.Now.Sub(candidates[i].lastEvidence).Hours() / 24)
			if days < hintStaleAfterDays {
				continue
			}
			candidates[i].staleTier = 1
			note := fmt.Sprintf("not re-verified for %d days", days)
			if candidates[i].hint.Caution != "" {
				candidates[i].hint.Caution += "; "
			}
			candidates[i].hint.Caution += note
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].matchTier != candidates[j].matchTier {
			return candidates[i].matchTier < candidates[j].matchTier
		}
		// Kind ranks below match strength: an entity/topic-matched observation
		// still outranks a term-matched claim, but observations must not crowd
		// claims out of the budget at equal match strength.
		if candidates[i].kindTier != candidates[j].kindTier {
			return candidates[i].kindTier < candidates[j].kindTier
		}
		if candidates[i].stateTier != candidates[j].stateTier {
			return candidates[i].stateTier < candidates[j].stateTier
		}
		// Staleness is a doubt signal at the same trust level: a stale
		// confirmed item ranks below a fresh proposal of equal match.
		if candidates[i].staleTier != candidates[j].staleTier {
			return candidates[i].staleTier < candidates[j].staleTier
		}
		// Proven usefulness (B4) breaks ties between equally trusted items:
		// rank stays grounded in the current match, but a track record of
		// helping (or actively misleading) moves the candidate within it.
		if candidates[i].usefulTier != candidates[j].usefulTier {
			return candidates[i].usefulTier < candidates[j].usefulTier
		}
		// Novelty (B5) is the weakest factor: at otherwise equal rank a fresh
		// rule beats one the agent's own skills already state.
		if candidates[i].noveltyTier != candidates[j].noveltyTier {
			return candidates[i].noveltyTier < candidates[j].noveltyTier
		}
		return candidates[i].hint.KnowledgeID < candidates[j].hint.KnowledgeID
	})
	candidates = diversifyCandidates(candidates)
	candidates = reserveSemanticSlots(candidates, query.Limit)
	if len(candidates) > query.Limit {
		candidates = candidates[:query.Limit]
	}
	result := make([]Hint, len(candidates))
	for i := range candidates {
		result[i] = candidates[i].hint
	}
	return result
}

func makeHintCandidate(item Knowledge, matched []string, matchTier int, skillTokens map[string]bool) (hintCandidate, bool) {
	if item.State == "invalidated" || item.State == "superseded" || item.State == "corrected" {
		return hintCandidate{}, false
	}
	caution := ""
	stateTier := 0
	switch item.State {
	case "confirmed":
	case "proposed":
		stateTier = 1
		caution = "unconfirmed hypothesis"
	case "challenged":
		stateTier = 2
		caution = "challenged knowledge; inspect the history before relying on it"
	default:
		return hintCandidate{}, false
	}
	if item.AtRisk {
		if caution != "" {
			caution += "; "
		}
		caution += "depends on retired knowledge: " + strings.Join(item.RiskSources, ", ")
	}
	kindTier := 0
	if item.Kind == "observation" {
		// Observations are cheap kernel side-products: every successful
		// verification command records one. Claims are the model's authored
		// conclusions, so at equal match strength a claim outranks an
		// observation and observations fill the remaining budget.
		kindTier = 1
	}
	return hintCandidate{hint: Hint{
		KnowledgeID: item.ID, Proposition: item.Proposition, State: item.State,
		MatchedBy: boundedStrings(matched, 8), Caution: caution,
		Evidence: boundedEvidence(item.Evidence, 8), History: boundedHistory(item.History, 5),
	}, matchTier: matchTier, kindTier: kindTier, stateTier: stateTier, staleTier: 0, lastEvidence: LastEvidenceAt(item), usefulTier: usefulnessTier(item), noveltyTier: noveltyTier(item, skillTokens), topic: primaryTopic(item)}, true
}

// usefulnessTier ranks recorded hint outcomes (B4, plan §11): only judged
// outcomes count — offers and mechanical reuse do not. Fewer than
// hintOutcomeMinSamples samples is neutral: reuse alone must not masquerade
// as usefulness. Dominance needs a two-thirds majority, judged symmetrically
// in integer arithmetic so 2-of-3 counts on either side and floats never
// decide an edge case.
func usefulnessTier(item Knowledge) int {
	total := item.HelpfulOutcomes + item.HarmfulOutcomes
	if total < hintOutcomeMinSamples {
		return 1
	}
	switch {
	case item.HelpfulOutcomes*3 >= total*2:
		return 0
	case item.HarmfulOutcomes*3 >= total*2:
		return 2
	default:
		return 1
	}
}

// noveltyTier demotes (B5, plan §7) a candidate whose content is mostly
// covered by the agent's active skills — a duplication penalty, not an
// exclusion: the rule may still carry a clarification the skill lacks.
// Containment is measured over the candidate's own tokens, so a short rule
// fully stated inside a long skill digest still counts as covered.
func noveltyTier(item Knowledge, skillTokens map[string]bool) int {
	if len(skillTokens) == 0 {
		return 0
	}
	tokens := contentTokens(item.Proposition)
	if len(tokens) == 0 {
		return 0
	}
	covered := 0
	for token := range tokens {
		if skillTokens[token] {
			covered++
		}
	}
	if float64(covered)/float64(len(tokens)) >= hintSkillDupContainment {
		return 1
	}
	return 0
}

// activeSkillTokens unions the content tokens of every active skill digest.
func activeSkillTokens(skills []HintSkill) map[string]bool {
	var result map[string]bool
	for _, skill := range skills {
		if strings.TrimSpace(skill.Summary) == "" {
			continue
		}
		if result == nil {
			result = make(map[string]bool)
		}
		for token := range contentTokens(skill.Summary) {
			result[token] = true
		}
	}
	return result
}

// primaryTopic is the deterministic diversity grouping key.
func primaryTopic(item Knowledge) string {
	best := ""
	for _, topic := range item.Topics {
		topic = strings.ToLower(strings.TrimSpace(topic))
		if topic != "" && (best == "" || topic < best) {
			best = topic
		}
	}
	return best
}

// diversifyCandidates drops exact and near-duplicate propositions and caps
// per-topic representation (§9). Candidates arrive in deterministic ranked
// order, so the strongest variant of each cluster survives and the pass is
// reproducible.
func diversifyCandidates(candidates []hintCandidate) []hintCandidate {
	kept := make([]hintCandidate, 0, len(candidates))
	seenExact := make(map[string]bool, len(candidates))
	keptTokens := make([]map[string]bool, 0, len(candidates))
	topicCount := make(map[string]int)
	for _, candidate := range candidates {
		exact := normalizedProposition(candidate.hint.Proposition)
		if seenExact[exact] {
			continue
		}
		tokens := contentTokens(candidate.hint.Proposition)
		nearDuplicate := false
		for _, existing := range keptTokens {
			if jaccard(tokens, existing) >= hintNearDupJaccard {
				nearDuplicate = true
				break
			}
		}
		if nearDuplicate {
			continue
		}
		if candidate.topic != "" && topicCount[candidate.topic] >= hintMaxPerTopic {
			continue
		}
		seenExact[exact] = true
		keptTokens = append(keptTokens, tokens)
		if candidate.topic != "" {
			topicCount[candidate.topic]++
		}
		kept = append(kept, candidate)
	}
	return kept
}

// normalizedProposition collapses case and whitespace so trivially reworded
// copies of one rule compare equal.
func normalizedProposition(value string) string {
	return strings.Join(strings.Fields(strings.ToLower(value)), " ")
}

// jaccard is |A∩B| / |A∪B| over token sets; two empty sets count as identical.
func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	intersection := 0
	for token := range a {
		if b[token] {
			intersection++
		}
	}
	union := len(a) + len(b) - intersection
	return float64(intersection) / float64(union)
}

func matchKnowledge(item Knowledge, entities, topics, queryTokens map[string]bool, phrase string) ([]string, int) {
	matchedEntities := overlap(item.Entities, entities)
	matchedTopics := overlap(item.Topics, topics)
	if len(matchedEntities) > 0 {
		return prefixed("entity", matchedEntities), 0
	}
	if len(matchedTopics) > 0 {
		return prefixed("topic", matchedTopics), 1
	}
	text := strings.ToLower(item.Proposition)
	if phrase != "" && len(contentTokens(phrase)) >= 2 && strings.Contains(text, phrase) {
		return []string{"phrase"}, 2
	}
	itemTokens := contentTokens(item.Proposition)
	matched := make([]string, 0)
	for token := range queryTokens {
		if itemTokens[token] {
			matched = append(matched, token)
		}
	}
	if len(matched) == 0 || (len(queryTokens) > 1 && len(matched) < 2) {
		return nil, 99
	}
	sort.Strings(matched)
	return prefixed("term", matched), 3
}

func normalizedSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value != "" {
			result[value] = true
		}
	}
	return result
}

func overlap(values []string, query map[string]bool) []string {
	matched := make([]string, 0)
	seen := make(map[string]bool)
	for _, value := range values {
		normalized := strings.ToLower(strings.TrimSpace(value))
		if query[normalized] && !seen[normalized] {
			matched = append(matched, normalized)
			seen[normalized] = true
		}
	}
	sort.Strings(matched)
	return matched
}

func prefixed(prefix string, values []string) []string {
	if len(values) > 8 {
		values = values[:8]
	}
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = prefix + ":" + value
	}
	return result
}

func boundedStrings(values []string, limit int) []string {
	if len(values) > limit {
		values = values[:limit]
	}
	return append([]string(nil), values...)
}

func boundedEvidence(values []Evidence, limit int) []Evidence {
	if len(values) > limit {
		values = values[len(values)-limit:]
	}
	return append([]Evidence(nil), values...)
}

func boundedHistory(values []KnowledgeTransition, limit int) []KnowledgeTransition {
	if len(values) > limit {
		values = values[len(values)-limit:]
	}
	return append([]KnowledgeTransition(nil), values...)
}

func contentTokens(value string) map[string]bool {
	// Служебный слой языка и обобщённая tech-лексика: как match-токены они
	// несут только случайные совпадения («их», «уже», «file», «project» —
	// по ним знание матчится мимо задачи). Числа тоже не токены: пары
	// вроде 16+58 совпадали по номерам/счётчикам из разных предметных областей.
	const stopwords = "a an and are as at be by for from in into is it of on or the to with this that was were its their our your my his her they them we you not no yes just also very now then here there when where what which who whom how why can could may might must should will would do does did have has had been being am file files user users new local project projects task tasks run runs already после перед через без при как для или это что при по из на с и к от их уже ещё еще наш ваш мой твой этот эта эти того этому них ним ней когда где тоже только очень тогда сейчас"
	ignored := make(map[string]bool)
	for _, word := range strings.Fields(stopwords) {
		ignored[word] = true
	}
	result := make(map[string]bool)
	var builder strings.Builder
	flush := func() {
		word := builder.String()
		digits := word != ""
		for _, r := range word {
			if !unicode.IsDigit(r) {
				digits = false
				break
			}
		}
		if len([]rune(word)) > 1 && !digits && !ignored[word] {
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

// discriminativeTokens keeps only query tokens that can actually tell
// candidates apart: a token living in a large share of the corpus («не»,
// «файл», an org name, a path fragment) matches everything and was the
// mechanism behind the «одинаковые подсказки на любой запрос» noise — two
// glue words satisfied the term gate for half the knowledge base. IDF-style:
// common = present in ≥5 items AND ≥1% of the corpus — the absolute floor
// keeps tiny corpora (and their tests) behaving as before, where frequency
// carries no information; the share floor works at scale (5% of a 20k-item
// corpus was unreachable, so the filter never fired there).
func discriminativeTokens(text string, corpus []Knowledge) map[string]bool {
	tokens := contentTokens(text)
	if len(tokens) == 0 || len(corpus) == 0 {
		return tokens
	}
	frequency := make(map[string]int, len(tokens))
	for _, item := range corpus {
		itemTokens := contentTokens(item.Proposition)
		for token := range tokens {
			if itemTokens[token] {
				frequency[token]++
			}
		}
	}
	result := make(map[string]bool, len(tokens))
	for token := range tokens {
		common := frequency[token] >= 5 && frequency[token]*100 >= len(corpus)
		if !common {
			result[token] = true
		}
	}
	return result
}

// hintSemanticReserve is the share of the hint budget guaranteed to the
// semantic tier: lexical garbage (glue-word term matches) must not crowd
// meaning-level matches out of the block entirely.
const hintSemanticReserve = 2

// reserveSemanticSlots re-picks the final budget so the semantic tier keeps
// up to hintSemanticReserve seats even when lexical candidates fill the
// limit. Original rank order is preserved among the kept candidates.
func reserveSemanticSlots(candidates []hintCandidate, limit int) []hintCandidate {
	if limit <= 0 || len(candidates) <= limit {
		return candidates
	}
	isSemantic := func(c hintCandidate) bool {
		return len(c.hint.MatchedBy) > 0 && strings.HasPrefix(c.hint.MatchedBy[0], "semantic:")
	}
	semanticCount := 0
	for _, c := range candidates {
		if isSemantic(c) {
			semanticCount++
		}
	}
	if semanticCount == 0 {
		return candidates
	}
	reserve := hintSemanticReserve
	if reserve > semanticCount {
		reserve = semanticCount
	}
	if reserve > limit {
		reserve = limit
	}
	kept := make([]bool, len(candidates))
	keptCount := 0
	lexicalSeats := limit - reserve
	for i, c := range candidates {
		if keptCount >= lexicalSeats {
			break
		}
		if !isSemantic(c) {
			kept[i] = true
			keptCount++
		}
	}
	for i, c := range candidates {
		if keptCount >= limit {
			break
		}
		if isSemantic(c) && !kept[i] {
			kept[i] = true
			keptCount++
		}
	}
	for i := range candidates {
		if keptCount >= limit {
			break
		}
		if !kept[i] {
			kept[i] = true
			keptCount++
		}
	}
	result := make([]hintCandidate, 0, keptCount)
	for i, c := range candidates {
		if kept[i] {
			result = append(result, c)
		}
	}
	return result
}
