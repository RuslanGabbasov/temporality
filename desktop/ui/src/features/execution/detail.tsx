/** Детали операции в Execution Panel (§19.7): полный контекст Tool Request. */

import type { ExecutionEntry, StreamLine } from "./model";
import { formatTime } from "./model";

const STATUS_LABELS: Record<string, string> = {
  pending: "Ожидает",
  authorized: "Авторизован",
  awaiting_human: "Ждёт решения",
  running: "Исполняется",
  completed: "Завершён",
  failed: "Ошибка",
  denied: "Отклонён",
  cancelled: "Отменён",
};

export function statusLabel(status: string): string {
  return STATUS_LABELS[status] ?? status;
}

interface SessionDetailViewProps {
  entry: ExecutionEntry;
  showDetails: boolean;
  showLog: boolean;
  busy: boolean;
  actionError?: string;
  onToggleDetails: () => void;
  onToggleLog: () => void;
  onStop: () => void;
  onDecide: (decision: "approve" | "reject") => void;
}

function StreamBlock({ lines }: { lines: StreamLine[] }) {
  if (lines.length === 0) {
    return <p className="exec-empty">Поток пуст.</p>;
  }
  return (
    <div className="exec-stream">
      {lines.map((line, index) => (
        <div key={`${line.seq}-${index}`} className={`exec-line exec-line--${line.kind}`}>
          {line.text}
        </div>
      ))}
    </div>
  );
}

export function SessionDetailView({
  entry,
  showDetails,
  showLog,
  busy,
  actionError,
  onToggleDetails,
  onToggleLog,
  onStop,
  onDecide,
}: SessionDetailViewProps) {
  const { session, request, policy, result, inspection, observation } = entry;
  const status = result?.status ?? session.status;
  const running = status === "running" || status === "authorized" || status === "pending";

  return (
    <div className="exec-detail">
      <div className="exec-detail__head">
        <span className={`exec-badge exec-badge--${status}`}>{statusLabel(status)}</span>
        <span className="exec-detail__tool">{request ? `${request.tool_id}@${request.tool_version}` : session.request_id}</span>
      </div>

      <section className="exec-section">
        <h3>Запрос</h3>
        <dl className="exec-meta">
          <dt>Инициатор</dt>
          <dd>{request?.agent_id ?? "—"}</dd>
          <dt>Задача</dt>
          <dd>{request?.task_id ?? "—"}</dd>
          <dt>Инструмент</dt>
          <dd>{request ? `${request.tool_id} ${request.tool_version}` : "—"}</dd>
          <dt>Начато</dt>
          <dd>{formatTime(session.started_at)}</dd>
          <dt>Завершён</dt>
          <dd>{formatTime(session.finished_at)}</dd>
        </dl>
        {request && (
          <details className="exec-params">
            <summary>Параметры</summary>
            <pre>{JSON.stringify(request.arguments, null, 2)}</pre>
            {request.working_directory && <p className="exec-muted">Каталог: {request.working_directory}</p>}
          </details>
        )}
      </section>

      <section className="exec-section">
        <h3>Решение Supervisor</h3>
        {request ? (
          <p className="exec-muted">
            Контекст: {request.supervisor_context_id ?? "не задан"}
            {request.risk_context ? ` · риск: ${JSON.stringify(request.risk_context)}` : ""}
          </p>
        ) : (
          <p className="exec-empty">Нет данных.</p>
        )}
        {policy && (
          <div className="exec-policy">
            <p>
              Локальная политика:{" "}
              <strong className={policy.allowed ? "exec-ok" : "exec-bad"}>
                {policy.allowed ? "разрешено" : "отклонено"}
              </strong>
            </p>
            {policy.reasons.map((reason) => (
              <p key={reason.code} className="exec-muted">
                {reason.code}: {reason.detail}
              </p>
            ))}
          </div>
        )}
      </section>

      <section className="exec-section">
        <h3>Разрешение пользователя</h3>
        {!entry.human_required && !policy?.require_human ? (
          <p className="exec-muted">Не требовалось.</p>
        ) : entry.human_decision ? (
          <p className="exec-muted">Решение: {entry.human_decision}</p>
        ) : status === "awaiting_human" ? (
          <div className="exec-actions">
            <button type="button" onClick={() => onDecide("approve")} disabled={busy}>
              Разрешить
            </button>
            <button type="button" onClick={() => onDecide("reject")} disabled={busy}>
              Отклонить
            </button>
          </div>
        ) : (
          <p className="exec-muted">Требовалось явное разрешение пользователя.</p>
        )}
      </section>

      <section className="exec-section">
        <h3>Поток выполнения</h3>
        <StreamBlock lines={entry.lines} />
      </section>

      {showDetails && (
        <section className="exec-section">
          <h3>Фактические действия</h3>
          {observation ? (
            <ul className="exec-list">
              {(observation.processes ?? []).map((p) => (
                <li key={`p-${p}`}>процесс: {p}</li>
              ))}
              {(observation.child_processes ?? []).map((p) => (
                <li key={`c-${p}`}>дочерний процесс: {p}</li>
              ))}
              {(observation.file_operations ?? []).map((f) => (
                <li key={`f-${f}`}>файл: {f}</li>
              ))}
              {(observation.network_connections ?? []).map((n) => (
                <li key={`n-${n}`}>сеть: {n}</li>
              ))}
              {(observation.violations ?? []).map((v) => (
                <li key={`v-${v}`} className="exec-bad">
                  выход за пределы: {v}
                </li>
              ))}
              {observation.peak_memory_bytes !== undefined && (
                <li>пик памяти: {Math.round(observation.peak_memory_bytes / 1024)} KiB</li>
              )}
              {observation.cpu_seconds !== undefined && <li>CPU: {observation.cpu_seconds.toFixed(2)}s</li>}
            </ul>
          ) : (
            <p className="exec-empty">Нет наблюдений.</p>
          )}
        </section>
      )}

      <section className="exec-section">
        <h3>Результат</h3>
        {result ? (
          <>
            <p className="exec-muted">
              exit code: {result.exit_code ?? "—"}
              {result.output_truncated ? " · вывод обрезан" : ""}
            </p>
            <pre className="exec-output">{result.output ?? ""}</pre>
          </>
        ) : (
          <p className="exec-empty">Результат ещё не сформирован.</p>
        )}
      </section>

      <section className="exec-section">
        <h3>Результат проверки</h3>
        {inspection ? (
          <ul className="exec-list">
            {inspection.redactions.length === 0 && inspection.injection_flags.length === 0 && (
              <li className="exec-ok">секреты и подозрительные инструкции не обнаружены</li>
            )}
            {inspection.redactions.map((r) => (
              <li key={r.kind} className="exec-bad">
                замаскировано: {r.kind} × {r.count}
              </li>
            ))}
            {inspection.injection_flags.map((f) => (
              <li key={f.rule} className="exec-bad">
                injection: {f.rule} — {f.summary}
              </li>
            ))}
            <li>схема: {inspection.schema_ok === null ? "не запрашивалась" : inspection.schema_ok ? "OK" : "нарушена"}</li>
            {inspection.output_truncated && <li className="exec-bad">вывод превысил лимит и был обрезан</li>}
          </ul>
        ) : (
          <p className="exec-empty">Проверка не выполнялась.</p>
        )}
      </section>

      <section className="exec-section">
        <h3>Передача результата агенту</h3>
        <p className={`exec-handoff exec-handoff--${entry.handoff}`}>
          {entry.handoff === "delivered"
            ? "Передан агенту (данные замаскированы и нормализованы)."
            : entry.handoff === "inspected"
              ? "Прошёл проверку, ожидает передачи."
              : "Ожидает результата."}
        </p>
      </section>

      {entry.error && (
        <section className="exec-section">
          <h3>Ошибка</h3>
          <p className="exec-bad">{entry.error}</p>
        </section>
      )}

      <div className="exec-actions">
        <button type="button" onClick={onStop} disabled={busy || !running}>
          Стоп
        </button>
        <button type="button" onClick={onToggleDetails}>
          {showDetails ? "Скрыть сведения" : "Запросить сведения"}
        </button>
        <button type="button" onClick={onToggleLog}>
          {showLog ? "Скрыть журнал" : "Полный журнал"}
        </button>
      </div>
      {actionError && <p className="exec-bad">{actionError}</p>}

      {showLog && (
        <section className="exec-section">
          <h3>Полный журнал</h3>
          <pre className="exec-output">
            {entry.journal.length > 0
              ? entry.journal.join("\n")
              : entry.lines.map((l) => `[${l.kind}] ${l.text}`).join("")}
          </pre>
        </section>
      )}
    </div>
  );
}
