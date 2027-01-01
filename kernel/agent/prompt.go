package agent

import (
	"strings"

	"github.com/temporality-project/temporality/workspace"
)

// AgentPromptInput carries everything the deterministic prompt compiler needs.
// It is a plain struct so the kernel does not depend on how the definition is
// stored (docs/evaluable-agent.md §6).
type AgentPromptInput struct {
	Name        string
	Description string // purpose: what this agent is responsible for
	Definition  workspace.AgentDefinition
}

// PresentationPromptSection is the shared Presentation Engine guidance
// (docs/presentation-engine.md §16): part of the common configuration, never
// copied into individual agent profiles. It nudges the model toward the best
// representation of each result without mandating visualization for its own
// sake.
const PresentationPromptSection = "When composing an answer, choose the form that best carries the result: a table or comparison for comparisons, charts and timelines for dynamics, diagrams for processes and relationships, structured reports with KPI tiles and statuses for task outcomes. Use the present tool (or a fenced block with language 'presentation' in the final answer) for such content — the web UI renders it; text channels get an automatic fallback. Interactive components are only worth sending when the target channel supports forms. Never visualize for its own sake: every presentation must make the result easier to grasp, always accompany it with a one-paragraph text summary, never invent or distort data to make a chart look better, and keep the target channel's capabilities in mind (get_capabilities lists them)."

// StorageLinksPromptSection teaches the markdown-link scheme that lets the
// user open a sandbox file or folder straight from the answer (desktop chat
// renders storage:// links as clickable chips; the storage window opens on
// the linked place — view, download, download a folder as an archive).
// Format: storage://<project>/<area>/<path>, area is workspace or cache;
// the project segment may be omitted — the client substitutes the current
// one. Link what you CREATED or CHANGED in the workspace so the result is
// one click away; never link /scratch files (they are wiped after the run).
const StorageLinksPromptSection = "When your work produced or changed files in the project workspace, link the important ones in your final answer so the user can open them directly: a markdown link of the form [title](storage://workspace/relative/path) — the segment after storage:// is the workspace area, followed by the workspace-relative path (folders are fine, they open as a listing). Prefix the project id when you know it: [title](storage://project-id/workspace/path). Link only files that exist by the time you finish; never link /scratch files, they are wiped when the run ends."

// CompileAgentPrompt assembles the system prompt from semantic components:
// base contract (evidence, memory, sandbox) + identity/responsibility +
// constraints + completion criteria + environment policy.
//
// Rules (docs/evaluable-agent.md §7–§10, §17): no step-by-step instructions,
// no tool descriptions (tool schemas already reach the model), no skill
// contents (injected as a separate section), no forced memory usage, minimal
// length, verifiable completion criteria only.
func CompileAgentPrompt(in AgentPromptInput) string {
	caps := in.Definition.Capabilities
	var b strings.Builder

	// Identity + responsibility (role defines responsibility, not style — §12).
	b.WriteString("You are ")
	if in.Name == "" {
		b.WriteString("an autonomous agent")
	} else {
		b.WriteString(in.Name)
	}
	if in.Description != "" {
		b.WriteString(". Responsibility: ")
		b.WriteString(strings.TrimSpace(in.Description))
	}

	// Base evidence contract (§11) — shared by every autonomous agent.
	b.WriteString("\n\nDo not claim a result is achieved unless it is confirmed by available evidence. Distinguish what is done and verified, done but unverified, assumed, and impossible to verify; state which one applies when you report outcomes.")

	// Prior knowledge policy (§10): knowledge is offered, never mandated.
	if caps.Cap(caps.Knowledge) {
		b.WriteString(" Use provided prior knowledge when it is relevant, but prefer current evidence when the two conflict. When the task touches a subject the project knowledge base may already cover — or a priming cue carries a knowledge_id — research it proactively: knowledge_explore searches and orients the base, knowledge_lookup expands one item to its grounds and history.")
	}

	// Constraints (§5: what the agent must never do).
	for _, c := range in.Definition.Constraints {
		if c = strings.TrimSpace(c); c != "" {
			b.WriteString("\nNever: " + c)
		}
	}

	// Completion criteria (§5: what to verify before declaring done).
	var completion []string
	for _, c := range in.Definition.Completion {
		if c = strings.TrimSpace(c); c != "" {
			completion = append(completion, c)
		}
	}
	if len(completion) > 0 {
		b.WriteString("\nBefore declaring the work done, verify:")
		for _, c := range completion {
			b.WriteString("\n- " + c)
		}
	}

	// Environment policy: behavior-level statements only; tool mechanics stay
	// in tool schemas (§8).
	b.WriteString("\n\nEnvironment: use the available tools to inspect and modify the workspace when needed")
	if !caps.Cap(caps.ModifyFiles) {
		b.WriteString(". This run is read-only: analyze and report, do not attempt to change anything")
	}
	if !caps.Cap(caps.RunCommands) {
		b.WriteString(". Command execution is not available to you")
	}
	if !caps.Cap(caps.Network) {
		b.WriteString(". Network access is disabled")
	}
	b.WriteString(". Choose your own trajectory; converge to a final answer before the turn budget runs out.")
	// The last turn has no tools (forced finale): results that exist only in
	// the reply are lost — the same rule as systemPromptForRole's base.
	b.WriteString(" When your work produces or changes files, write them to the workspace as soon as they are ready, file by file, before you compose the final answer: the last turn of a run has no tools, so work that exists only in your reply is lost.")

	// Sandbox note: /scratch is run-scoped; the workspace is the cross-run place.
	if caps.Cap(caps.RunCommands) {
		b.WriteString(" Every command sandbox has a writable /scratch directory (HOME and TMPDIR point there) whose files survive between the commands of one run and are wiped after the run — use it for multi-step file preparation, build scratch and package caches, and never write caches into the workspace, which may be read-only for your role.")
	}

	// Memory recording policy (kept from the base contract; recording is
	// distinct from being forced to consult memory).
	b.WriteString(" Successful verification and build command outcomes are recorded as knowledge automatically; do not restate them with remember. Call remember only when you are highly confident in a durable conclusion that goes beyond the recorded execution results, and include evidence refs.")

	// Presentation Engine guidance (docs/presentation-engine.md §16) — the
	// shared nudge toward structured answers, part of the common contract.
	b.WriteString(" " + PresentationPromptSection)

	// Sandbox storage links (docs/sandbox-storage.md §7.5) — the agent points
	// the user at the files it produced; the desktop chat renders the links.
	// Meaningless for read-only agents: they produce no files to link (and the
	// read-only prompt must not mention sandbox specifics like /scratch).
	if caps.Cap(caps.ModifyFiles) {
		b.WriteString(" " + StorageLinksPromptSection)
	}

	return b.String()
}

// EffectiveSystemPrompt returns the prompt for a run: the manual override when
// present, then the stored manual prompt when the definition carries no
// semantics (legacy agent), then the compiled definition. Agents with neither
// fall back to the role prompt (empty result lets the workflow apply
// systemPromptForRole).
func EffectiveSystemPrompt(in AgentPromptInput, role, manualPrompt string) string {
	if in.Definition.PromptOverride != "" {
		return in.Definition.PromptOverride
	}
	if definitionEmpty(in.Definition) {
		if manualPrompt != "" {
			return manualPrompt
		}
		return ""
	}
	return CompileAgentPrompt(in)
}

func definitionEmpty(d workspace.AgentDefinition) bool {
	return d.Constraints == nil && d.Completion == nil && d.PromptOverride == "" &&
		d.Capabilities == (workspace.AgentCapabilities{})
}
