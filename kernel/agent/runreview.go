package agent

// Run review (docs/agent-evolution.md §6.3, the run-context «Изучить и
// предложить улучшения» flow): the supervisor reads one run's trace and
// answers what would make the NEXT similar run go better. The answer is
// split by where the fix lands — the agent definition, a skill the agent
// was bound to, or things no definition can fix (tools, MCP, the task
// prompt itself) — so the reader lands on the right lever and does not
// re-derive the diagnosis from a flat wall of text.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/temporality-project/temporality/kernel/llm"
)

// RunReviewInput is everything the judge sees for one run: the task it was
// given, the chronological digest of what it did and what the tools
// answered, the agent's current definition, the skills it was bound to and
// the tool inventory it could choose from.
type RunReviewInput struct {
	RunID       string
	Task        string
	Outcome     string // how the run ended, one line: completed / failed (reason) / cancelled / still running
	Trace       string // bounded chronological digest, see RunTraceDigest
	AgentName   string
	AgentDesc   string
	Constraints []string
	Completion  []string
	// BoundSkills are the skills the agent could use in this run: id, name
	// and description — the judge may propose a change to one of them.
	BoundSkills []RunReviewSkillRef
	Tools       string // the inventory the agent could choose from
	// FinalAnswer is the run's result text (bounded) — what the reader sees
	// as the outcome, so the judge can compare promise against process.
	FinalAnswer string
	// Focus is the optional free-text note from the user («агент потерял
	// контекст после третьего тула»): the judge prioritises it but still
	// reviews the whole trace.
	Focus string
}

// RunReviewSkillRef names one skill available to the reviewed run.
type RunReviewSkillRef struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// RunReviewFinding is one concrete problem the judge saw: what happened,
// where in the trace, and why the agent most likely did it. Evidence must
// point at real trace items — the reader will look.
type RunReviewFinding struct {
	Title       string   `json:"title"`
	What        string   `json:"what"`
	Where       string   `json:"where"`
	LikelyCause string   `json:"likely_cause"`
	Severity    string   `json:"severity"` // high | medium | low
	Fix         string   `json:"fix"`
	Evidence    []string `json:"evidence,omitempty"`
}

// RunReviewAgentChange is a definition change for the agent: the problem it
// answers and the full replacement lists (same contract as agent_propose:
// constraints and completion only, never capabilities or purpose).
type RunReviewAgentChange struct {
	Problem       string   `json:"problem"`
	Change        string   `json:"change"`
	Effect        string   `json:"effect"`
	ChangeSummary string   `json:"change_summary"`
	Constraints   []string `json:"constraints"`
	Completion    []string `json:"completion"`
}

// RunReviewSkillChange is a proposed new version of a skill the agent used:
// the observed problem, the proposed change and the full replacement SKILL.md
// body. SkillID must name one of the bound skills — anything else is dropped.
type RunReviewSkillChange struct {
	SkillID         string `json:"skill_id"`
	ObservedProblem string `json:"observed_problem"`
	ProposedChange  string `json:"proposed_change"`
	ExpectedEffect  string `json:"expected_effect"`
	Markdown        string `json:"markdown"`
}

// RunReviewVerdict is the judge's whole answer.
type RunReviewVerdict struct {
	Agent    RunReviewAgentChange    `json:"agent"`
	Skills   []RunReviewSkillChange  `json:"skills"`
	Findings []RunReviewFinding      `json:"findings"`
	Summary  string                  `json:"summary"`
}

const runReviewSystemPrompt = `You are the Temporality supervisor reviewing ONE finished run of an AI agent. Your job is to make the NEXT similar run go better — not to grade this one.

You get: the task the agent was given, a chronological digest of what it did and what the tools answered, how the run ended, the agent's current definition (constraints and completion checks), the skills it could use and the tools it could choose from.

Find concrete, trace-grounded problems and decide WHERE each fix belongs:
- the agent's DEFINITION — a rule, constraint or completion check that would have prevented the mistake (missing, too vague or contradicted);
- a SKILL the agent was bound to — the procedure it followed was wrong, incomplete or missing a step, and a better SKILL.md body fixes it for every agent that uses the skill;
- nothing a definition can fix — a broken or misnamed tool, an MCP server that answered garbage, a missing capability, or a task prompt that was ambiguous, contradictory or under-specified. These are findings only; say plainly that no prompt change would have helped.

Be specific and honest:
- every finding cites trace items (tool name, step number, quoted fragment) so a human can find it in one click;
- "likely_cause" is a hypothesis about WHY the agent did it (missing instruction, misleading tool output, wrong skill step, prompt ambiguity), not a restatement of what it did;
- do not invent problems: a clean run gets an empty findings list and an honest summary;
- if the task prompt itself was the problem, say so — that is useful to the human even though nothing in the agent needs to change;
- severity: high = wrong or lost result, medium = wasted work or a near miss, low = style.

For the agent definition: constraints and completion are FULL REPLACEMENT lists — copy the current items and add, reword or drop as needed; leave an array empty to keep the list unchanged. Never change capabilities or the purpose. If no definition change is warranted, leave all fields empty.

For skills: only propose a change to a skill from the bound list, only when the skill's own procedure is at fault, and provide the FULL new SKILL.md body (## Purpose, ## When to use, ## Procedure, ## Constraints) in the same language as the current one. Otherwise return an empty list.

Answer with one JSON object and nothing else:
{"summary": "<2-4 sentences: what went well, what went wrong, the single highest-leverage fix>",
 "agent": {"problem": "<observed problem>", "change": "<the definition change>", "effect": "<expected effect>", "change_summary": "<3-5 short lines, what changes in BEHAVIOR>", "constraints": ["..."], "completion": ["..."]},
 "skills": [{"skill_id": "<bound skill id>", "observed_problem": "...", "proposed_change": "...", "expected_effect": "...", "markdown": "<full SKILL.md>"}],
 "findings": [{"title": "<short>", "what": "<what happened>", "where": "<trace ref>", "likely_cause": "<why>", "severity": "high|medium|low", "fix": "<what to do>", "evidence": ["<quoted trace fragment>"]}]}

If nothing needs to change: "agent" is an empty object {}, "skills" is [], and findings (if any) explain what went wrong without a fix the agent could have applied.`

// RunReviewPrompt renders the user message from the structured input.
func RunReviewPrompt(in RunReviewInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "RUN: %s\n", in.RunID)
	fmt.Fprintf(&b, "OUTCOME: %s\n", strings.TrimSpace(in.Outcome))
	b.WriteString("\nTASK GIVEN TO THE AGENT:\n")
	b.WriteString(indentBlock(in.Task))
	b.WriteString("\n")
	if in.Focus != "" {
		b.WriteString("\nREVIEW FOCUS (the human's note — prioritise it, but review the whole trace):\n")
		b.WriteString(indentBlock(in.Focus))
		b.WriteString("\n")
	}
	b.WriteString("\nAGENT DEFINITION:\n")
	fmt.Fprintf(&b, "  Name: %s\n", in.AgentName)
	fmt.Fprintf(&b, "  Purpose: %s\n", in.AgentDesc)
	fmt.Fprintf(&b, "  Constraints: %s\n", encodeOrNone(in.Constraints))
	fmt.Fprintf(&b, "  Completion checks: %s\n", encodeOrNone(in.Completion))
	if len(in.BoundSkills) > 0 {
		b.WriteString("\nBOUND SKILLS (skills may only be changed from this list):\n")
		for _, sk := range in.BoundSkills {
			fmt.Fprintf(&b, "  - %s — %s: %s\n", sk.ID, sk.Name, sk.Description)
		}
	}
	if strings.TrimSpace(in.Tools) != "" {
		b.WriteString("\nAVAILABLE TOOLS:\n")
		b.WriteString(indentBlock(in.Tools))
		b.WriteString("\n")
	}
	b.WriteString("\nTRACE (chronological):\n")
	b.WriteString(indentBlock(in.Trace))
	b.WriteString("\n")
	if strings.TrimSpace(in.FinalAnswer) != "" {
		b.WriteString("\nFINAL ANSWER THE AGENT GAVE:\n")
		b.WriteString(indentBlock(in.FinalAnswer))
		b.WriteString("\n")
	}
	b.WriteString("\nReview the run and answer with the JSON object only.")
	return b.String()
}

func encodeOrNone(values []string) string {
	if len(values) == 0 {
		return "(none)"
	}
	payload, _ := json.Marshal(values)
	return string(payload)
}

func indentBlock(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "  (none)"
	}
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

// RunReviewCase runs the supervisor over one run's trace. The answer is
// validated: an empty change is dropped, findings without a title are
// dropped, a skill change for an unbound skill is dropped, severities are
// normalized. Nothing here mutates the agent or a skill — the caller decides
// what to persist.
func RunReviewCase(ctx context.Context, model *llm.Client, in RunReviewInput) (RunReviewVerdict, error) {
	var verdict RunReviewVerdict
	if model == nil {
		return verdict, fmt.Errorf("model client is not configured")
	}
	bound := map[string]bool{}
	for _, sk := range in.BoundSkills {
		bound[sk.ID] = true
	}
	return completeParsed(ctx, model, []llm.Message{
		{Role: "system", Content: runReviewSystemPrompt},
		{Role: "user", Content: RunReviewPrompt(in)},
	}, func(content string) (RunReviewVerdict, error) {
		var v RunReviewVerdict
		if err := parseCaseReply(content, &v); err != nil {
			return v, err
		}
		v.Summary = strings.TrimSpace(v.Summary)
		// Agent change: only meaningful with a change text and at least one
		// replacement list — an empty object means «no definition change».
		if strings.TrimSpace(v.Agent.Change) == "" || (len(v.Agent.Constraints) == 0 && len(v.Agent.Completion) == 0) {
			v.Agent = RunReviewAgentChange{}
		} else {
			v.Agent.Problem = strings.TrimSpace(v.Agent.Problem)
			v.Agent.Change = strings.TrimSpace(v.Agent.Change)
			v.Agent.Effect = strings.TrimSpace(v.Agent.Effect)
			if strings.TrimSpace(v.Agent.ChangeSummary) == "" {
				v.Agent.ChangeSummary = v.Agent.Change
			}
		}
		// Skill changes: only for bound skills, only with a body.
		kept := v.Skills[:0]
		for _, sk := range v.Skills {
			if !bound[sk.SkillID] || strings.TrimSpace(sk.Markdown) == "" {
				continue
			}
			sk.ObservedProblem = strings.TrimSpace(sk.ObservedProblem)
			sk.ProposedChange = strings.TrimSpace(sk.ProposedChange)
			sk.ExpectedEffect = strings.TrimSpace(sk.ExpectedEffect)
			kept = append(kept, sk)
		}
		v.Skills = kept
		// Findings: titled, severity normalized, high first.
		findings := v.Findings[:0]
		for _, f := range v.Findings {
			if strings.TrimSpace(f.Title) == "" {
				continue
			}
			switch strings.ToLower(f.Severity) {
			case "high", "medium", "low":
				f.Severity = strings.ToLower(f.Severity)
			default:
				f.Severity = "medium"
			}
			findings = append(findings, f)
		}
		v.Findings = findings
		if strings.TrimSpace(v.Summary) == "" && len(v.Findings) == 0 && v.Agent.Change == "" && len(v.Skills) == 0 {
			return v, fmt.Errorf("model returned an empty review")
		}
		return v, nil
	})
}

// RunReviewSkillRefByID finds a bound skill by id.
func (in RunReviewInput) RunReviewSkillRefByID(id string) (RunReviewSkillRef, bool) {
	for _, sk := range in.BoundSkills {
		if sk.ID == id {
			return sk, true
		}
	}
	return RunReviewSkillRef{}, false
}
