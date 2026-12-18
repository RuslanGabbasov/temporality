/**
 * Разметка потоковых событий чата: компактные строки ленты активности
 * («Ход 53 · 💭 2.1с · 1.2k ток», «⚙ tool: detail»). Перенесено из
 * веб-клиента без изменения поведения (эталон — debugger/src/Workspace.tsx,
 * тесты — debugger/src/Workspace.test.tsx); десктоп использует ту же
 * семантику строк, что и веб.
 */

import { compactTokens, formatDuration, pluralT, type TranslateFn } from "../format";
import { describeDecisionResponse } from "./decisionResponse";

export interface ChatStreamLine {
  text: string;
  fragment?: boolean;
  /** Тайминг шага трассы («+2s») — правый край строки; заполняет десктоп. */
  time?: string;
  /** Локальное исполнение на машине пользователя (§5.2) — опасная операция,
   *  строка выделяется цветом опасности. */
  local?: boolean;
}

/** Compact human label for pseudo-tools: team/plan read as words, not ids. */
export function pseudoToolLabel(tool: unknown, t: TranslateFn): string {
  const name = typeof tool === "string" && tool ? tool : "tool";
  if (name === "team") return t("runs.event.team");
  if (name === "plan") return t("runs.event.plan");
  return name;
}

/** Локальное исполнение на узле пользователя (§5.2 плана UX): эти вызовы идут
 *  мимо серверных сандбоксов и трогают реальную машину — они выделяются и в
 *  ленте чата, и в трейсе, а десктоп ещё и уведомляет о них (§13).
 *  Имена — из журнала ядра (tool.started: tool), без префикса local_.
 *  Это же множество безопасно для неизвестных имён: не совпало — не локальное. */
export const LOCAL_EXECUTION_TOOLS: ReadonlySet<string> = new Set([
  "local_shell",
  "local_docker",
  "local_compose",
  "local_http",
  "local_files",
]);

/** Вызов инструмента — локальное исполнение на машине пользователя (§5.2). */
export function isLocalExecutionTool(tool: unknown): boolean {
  return typeof tool === "string" && LOCAL_EXECUTION_TOOLS.has(tool);
}

/**
 * Pull a human-meaningful detail out of a tool call's arguments — the what
 * it is doing right now line. Works on complete JSON and on a partial args
 * stream (the model writes arguments token by token): falls back to a regex
 * over the raw text.
 */
export function toolArgDetail(rawArgs: string): string {
  const raw = (rawArgs || "").trim();
  if (!raw) return "";
  let detail = "";
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    for (const key of [
      "command",
      "path",
      "file_path",
      "url",
      "query",
      "title",
      "note",
      "skill_id",
      "artifact_id",
      "pattern",
    ]) {
      const value = parsed[key];
      if (typeof value === "string" && value.trim()) {
        detail = value.trim();
        break;
      }
      if (Array.isArray(value) && value.length && typeof value[0] === "string") {
        detail = value.join(" ");
        break;
      }
    }
  } catch {
    // Partial stream: regex the known keys out of the raw prefix. Built via
    // new RegExp — three adjacent regex literals in one array trip esbuild's
    // literal scanner.
    const patterns = [
      '"command"\\s*:\\s*\\[\\s*"((?:[^"\\\\]|\\\\.)*)',
      '"(?:path|file_path|url|query|title|note|skill_id|artifact_id|pattern)"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)',
      '"command"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)',
    ];
    for (const pattern of patterns) {
      const m = raw.match(new RegExp(pattern));
      if (m?.[1]) {
        detail = m[1];
        break;
      }
    }
    if (!detail && raw.length > 2) detail = raw.slice(-30);
  }
  detail = detail.replace(/\s+/g, " ").trim();
  return detail.length > 64 ? detail.slice(0, 61) + "…" : detail;
}

/**
 * One-line question preview for the activity feed — newlines squashed, so a
 * long ask stays a single status line like the other stream events.
 */
export function squashQuestion(text: string, cap = 100): string {
  const squashed = text.replace(/\s+/g, " ").trim();
  return squashed.length > cap ? squashed.slice(0, cap - 3) + "…" : squashed;
}

/** Format a stream event into a human-readable status line. */
export function formatStreamEvent(
  type: string,
  outer: any,
  t: TranslateFn,
  locale: string,
): string | null {
  const d = outer.data ?? outer;
  // Timeline prefix: seconds since run start, when the caller knows it.
  const elapsed = Number(d.elapsed_s);
  const prefix =
    Number.isFinite(elapsed) && elapsed >= 5 ? `+${formatDuration(elapsed * 1000, t)} ` : "";
  switch (type) {
    case "run.started":
      return (
        t("chat.stream.run_started") + (d.model ? t("chat.stream.model_suffix", { model: String(d.model) }) : "")
      );
    case "run.queued":
      return t("chat.stream.queued");
    case "model.completed": {
      // One compact line per turn: thinking time (when the live stream saw
      // reasoning deltas), tokens, provider latency.
      const tokens = d.total_tokens
        ? t("chat.stream.tokens_suffix", { tokens: compactTokens(Number(d.total_tokens)) })
        : "";
      const thinking = d.thinking_s
        ? t("chat.stream.thinking_suffix", { seconds: Number(d.thinking_s).toFixed(1) })
        : "";
      const latency = d.latency_ms
        ? t("chat.stream.latency_suffix", { seconds: (d.latency_ms / 1000).toFixed(1) })
        : "";
      return prefix + t("chat.stream.model_turn", { turn: String(d.turn ?? "") }) + thinking + tokens + latency;
    }
    case "model.attempt": {
      // Silent-recovery markers: without a line the user sees the chat freeze
      // for minutes while the kernel quietly retries a stalled provider.
      // The routing marker (reason=routed) is NOT a retry: it just names the
      // provider that served the call — show it as one quiet line, and skip
      // the line entirely for the default routing (no news is no noise).
      if (d.reason === "routed") {
        const route = String(d.route ?? "");
        if (!route || route === "default") return "";
        return prefix + t("chat.stream.model_route", { route });
      }
      const attempt = String(d.attempt ?? "?");
      if (d.reason === "stream_timeout") return t("chat.stream.model_attempt_timeout", { attempt });
      if (d.reason === "stream_fallback") return t("chat.stream.model_attempt_fallback", { attempt });
      if (d.reason === "provider_risk") return t("chat.stream.model_attempt_risk", { attempt });
      return t("chat.stream.model_attempt_retry", { attempt });
    }
    case "knowledge.proposed":
      return t("chat.stream.learned", { proposition: String(d.proposition ?? "").slice(0, 60) });
    // ── lasting value produced by the run (milestones an observer wants) ──
    case "artifact.authored":
      return t("chat.stream.artifact_created", { name: String(d.title ?? d.artifact_id ?? "") });
    case "artifact.updated":
      return (
        prefix +
        t("chat.stream.artifact_updated", {
          id: String(d.artifact_id ?? ""),
          version: String(d.version ?? ""),
        })
      );
    case "artifact.submitted":
      return t("chat.stream.artifact_submitted", { id: String(d.artifact_id ?? "") });
    case "artifact.review.approved":
      return t("chat.stream.artifact_approved", { name: String(d.title ?? d.artifact_id ?? "") });
    case "artifact.review.rejected":
      return t("chat.stream.artifact_rejected", { name: String(d.title ?? d.artifact_id ?? "") });
    case "skill.proposed":
      return t("chat.stream.skill_proposed", { name: String(d.skill_name ?? d.skill_id ?? "") });
    // ── план работы (§5.3): вехи жизненного цикла видны, пошаговый шум
    //    задач (started/completed/…) молчит. ──
    case "plan.started":
      return prefix + t("chat.stream.plan_started");
    case "plan.completed":
      return prefix + t("chat.stream.plan_completed");
    case "plan.aborted":
      return prefix + t("chat.stream.plan_aborted");
    case "plan.stopped":
      return prefix + t("chat.stream.plan_stopped");
    case "plan.task.failed":
      return prefix + t("chat.stream.plan_task_failed", { task: String(d.task_id ?? "") });
    case "plan.task.rejected":
      return prefix + t("chat.stream.plan_task_rejected", { task: String(d.task_id ?? "") });
    case "plan.task.skipped":
      return prefix +
        t("chat.stream.plan_task_skipped", {
          task: String(d.task_id ?? ""),
          reason: String(d.reason ?? ""),
        });
    // A blocked tool is a failed attempt the observer must see: the ⚙ line
    // above announced the call, the block explains why nothing happened.
    case "tool.blocked": {
      const reason = String(d.reason ?? "");
      const human =
        reason === "approval_timeout"
          ? t("chat.stream.block_reason_timeout")
          : reason === "approval_rejected"
            ? t("chat.stream.block_reason_rejected")
            : reason === "approval_arguments_mismatch"
              ? t("chat.stream.block_reason_mismatch")
              : reason;
      return prefix + t("chat.stream.tool_blocked", { reason: human });
    }
    // The supervisor's verdict on an uncertain step — oversight, not noise:
    // it tells whether the run's actions actually happened.
    case "operation.reconciled": {
      const effect = String(d.effect ?? "");
      const human =
        effect === "occurred"
          ? t("chat.stream.reconciled_happened")
          : effect === "none"
            ? t("chat.stream.reconciled_absent")
            : t("chat.stream.reconciled_unclear");
      const note = String(d.note ?? "").slice(0, 80);
      return prefix + t("chat.stream.step_reconciled", { verdict: human }) + (note ? ` — ${note}` : "");
    }

    // agent-to-agent collaboration: the blocking waits and the async mail
    // that explain a silent stall or a mid-run context jump.
    case "agent.asked": {
      // ask_agent BLOCKS until the answer or the timeout: this line is
      // why the chat goes quiet — the run is waiting on another agent.
      const askText =
        typeof d.payload === "string" && d.payload.trim() ? ": " + d.payload.slice(0, 60) : "";
      return t("chat.stream.agent_asked", { agent: String(d.to_agent ?? d.to_run ?? "?") }) + askText;
    }
    case "agent.ask_expired":
      return t("chat.stream.agent_ask_expired", { seconds: String(d.timeout_seconds ?? "?") });
    case "agent.ask_undeliverable":
      return t("chat.stream.agent_ask_undeliverable", { reason: String(d.reason ?? "").slice(0, 80) });
    case "agent.message.received":
      return t(String(d.type) === "ask" ? "chat.stream.agent_incoming_ask" : "chat.stream.agent_incoming_msg", {
        agent: String(d.from_agent ?? d.from_run ?? "?"),
      });
    case "agent.answer.received":
      return t("chat.stream.agent_answer_received", { agent: String(d.from_agent ?? d.from_run ?? "?") });
    case "agent.replied":
      return t("chat.stream.agent_replied");
    case "agent.followup_started":
      return t("chat.stream.agent_followup");
    case "run.completed":
      return t("chat.stream.completed", {
        turns: pluralT(t, locale, "chat.stream.turns_n", Number(d.turns ?? 0)),
      });
    case "run.user_note":
      // Confirmation that a mid-run chat message was drained into the model's
      // conversation (turn = the turn that will consume it). When the lead was
      // blocked on a delegation, the note was also steered into the running
      // children's mailboxes.
      return t("chat.stream.note_accepted", { turn: String(d.turn ?? "") }) + (d.forwarded ? t("chat.stream.note_forwarded") : "");
    case "run.note_dropped":
      return t("chat.stream.note_dropped", { turn: String(d.turn ?? "") });
    case "run.failed":
      return t("chat.stream.failed", { error: String(d.error ?? "unknown") });
    case "human.requested":
      return `❓ ${squashQuestion(String(d.question ?? ""))}`;
    case "human.reasked":
      return t("chat.stream.question_reasked", { policy: String(d.policy ?? "") });
    case "human.answered":
      // JSON решения полномочий (мандат-карточка) показываем по-человечески:
      // «Мандат выдан (активен) · mandate-req-…» вместо сырого JSON.
      return t("chat.stream.question_answered", {
        response: describeDecisionResponse(String(d.response ?? ""), t).slice(0, 80),
      });
    case "human.cancelled":
      return t("chat.stream.question_cancelled");
    case "human.timed_out":
      return t("chat.stream.question_timed_out");
    case "human.rejected":
      return t("chat.stream.question_rejected");
    case "tool.started": {
      const tool = pseudoToolLabel(d.tool ?? d.name ?? "", t);
      const detail = toolArgDetail(String(d.arguments ?? d.args ?? ""));
      return prefix + t("chat.stream.tool_started", { tool, detail });
    }
    case "tool.failed": {
      const tool = pseudoToolLabel(d.tool ?? d.name ?? "", t);
      return prefix + t("chat.stream.tool_failed", { tool, error: String(d.error ?? "").slice(0, 60) });
    }
    default:
      // tool.completed and turn.completed stay silent: the started line told
      // the story, counts are noise in a compact trace.
      return null;
  }
}

/**
 * The activity-feed line for an intermediate model answer: elapsed prefix
 * plus the turn's text, clamped to two lines in CSS with an ellipsis — the
 * JS cap only bounds pathological cases before the string enters state.
 */
export function chatFragmentLine(
  elapsedS: number | undefined,
  text: string,
  t: TranslateFn,
  locale: string,
): ChatStreamLine {
  void locale;
  const prefix = elapsedS !== undefined && elapsedS >= 5 ? `+${formatDuration(elapsedS * 1000, t)} ` : "";
  return {
    text: prefix + t("chat.stream.fragment", { text: squashQuestion(text, 240) }),
    fragment: true,
  };
}
