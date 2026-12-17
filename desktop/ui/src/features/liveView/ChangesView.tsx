/**
 * Structured Observability (docs/uee-execution-control-fixes.md §6):
 * Changes View (§5.4 execution-control-plane.md) с diff-просмотром, секции
 * Processes и Network.
 *
 * Честная наблюдаемость (§6.6):
 *   - «нет данных» и «наблюдение недоступно» — разные состояния;
 *   - отсутствие события не означает отсутствия действия;
 *   - каждое событие несёт provenance (кто наблюдал и насколько подтверждено);
 *   - содержимое файлов и сетевых payload не отображается и не хранится в
 *     событии: при отсутствии diff-store показываются метаданные и «содержимое
 *     не сохранено» (§6.2).
 */

import { useMemo, useState } from "react";

import type { EcpExecutionEvent } from "../../api/ecpTypes";
import { useLocale, type MessageKey } from "../../i18n";
import {
  changeEntries,
  eventProvenance,
  filterChanges,
  groupChanges,
  networkRows,
  processRows,
  sectionState,
  type ChangeEntry,
  type ChangeGrouping,
  type ChangeKind,
  type NetworkRow,
  type ProcessRow,
} from "./model";

const PROVENANCE_SOURCE_KEYS: Record<string, MessageKey> = {
  dispatcher: "ecp.provenance.dispatcher",
  adapter: "ecp.provenance.adapter",
  desktop_connector: "ecp.provenance.desktopConnector",
  runtime: "ecp.provenance.runtime",
  agent: "ecp.provenance.agent",
  model: "ecp.provenance.model",
  external: "ecp.provenance.external",
};

const PROVENANCE_CONFIDENCE_KEYS: Record<string, MessageKey> = {
  confirmed: "ecp.provenance.confirmed",
  reported: "ecp.provenance.reported",
  inferred: "ecp.provenance.inferred",
};

/** Provenance события (§6.6): подтверждено Runtime/Adapter/Connector,
 *  заявлено агентом, выведено моделью или источник неизвестен. */
export function ProvenanceBadge({ event }: { event: EcpExecutionEvent }) {
  const { t } = useLocale();
  const { source, confidence } = eventProvenance(event);
  const who = t(PROVENANCE_SOURCE_KEYS[source] ?? "ecp.provenance.unknown");
  const labelKey = PROVENANCE_CONFIDENCE_KEYS[confidence];
  const label = labelKey === undefined ? t("ecp.provenance.unknownSource") : t(labelKey, { who });
  return (
    <span
      className="ecp-provenance"
      title={`${source} · ${confidence}`}
      data-confidence={confidence}
    >
      {label}
    </span>
  );
}

const CHANGE_KIND_KEYS: Record<ChangeKind, MessageKey> = {
  created: "ecp.live.change.created",
  changed: "ecp.live.change.changed",
  deleted: "ecp.live.change.deleted",
  renamed: "ecp.live.change.renamed",
  read: "ecp.live.change.read",
  denied: "ecp.live.change.denied",
  git: "ecp.live.change.git",
};

const CHANGE_FILTERS: readonly (ChangeKind | "all")[] = ["all", "created", "changed", "deleted", "renamed", "read", "denied", "git"];

const GROUPING_KEYS: Record<ChangeGrouping, MessageKey> = {
  path: "ecp.live.changesGroupPath",
  kind: "ecp.live.changesGroupKind",
  time: "ecp.live.changesGroupTime",
};

function formatWhen(value: string, locale: string): string {
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) return value;
  return at.toLocaleString(locale === "ru" ? "ru-RU" : "en-US", {
    day: "numeric",
    month: "short",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

/**
 * Changes View (§5.4): список изменений с группировкой, фильтрами по типу,
 * авторством (агент/обнаружено) и просмотром diff — ссылка/разворачивание;
 * без сохранённого содержимого честно показываются метаданные (§6.2).
 */
export function ChangesSection({ events }: { events: readonly EcpExecutionEvent[] }) {
  const { t, locale } = useLocale();
  const [kind, setKind] = useState<ChangeKind | "all">("all");
  const [grouping, setGrouping] = useState<ChangeGrouping>("path");
  const entries = useMemo(() => changeEntries(events), [events]);
  const filtered = useMemo(() => filterChanges(entries, kind), [entries, kind]);
  const groups = useMemo(() => groupChanges(filtered, grouping), [filtered, grouping]);

  return (
    <section className="ecp-section">
      <h3>{t("ecp.live.changes")}</h3>
      {entries.length === 0 ? (
        <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
      ) : (
        <>
          <div className="ecp-live__filters">
            {CHANGE_FILTERS.map((value) => (
              <button
                key={value}
                type="button"
                className={`ecp-chip${kind === value ? " ecp-chip--active" : ""}`}
                onClick={() => setKind(value)}
              >
                {value === "all" ? t("ecp.live.filter.all") : t(CHANGE_KIND_KEYS[value])}
              </button>
            ))}
            <label className="ecp-chip ecp-chip--select">
              {t("ecp.live.changesGroupLabel")}
              <select value={grouping} onChange={(event) => setGrouping(event.target.value as ChangeGrouping)}>
                {(Object.keys(GROUPING_KEYS) as ChangeGrouping[]).map((value) => (
                  <option key={value} value={value}>
                    {t(GROUPING_KEYS[value])}
                  </option>
                ))}
              </select>
            </label>
          </div>
          {groups.map((group) => (
            <div key={group.key} className="ecp-changes-group">
              {grouping !== "time" && <div className="ecp-changes-group__key">{group.key || t("ecp.live.change.unknownPath")}</div>}
              <ol className="ecp-timeline">
                {group.entries.map((entry) => (
                  <ChangeRow key={entry.event.event_id} entry={entry} locale={locale} />
                ))}
              </ol>
            </div>
          ))}
        </>
      )}
    </section>
  );
}

function ChangeRow({ entry, locale }: { entry: ChangeEntry; locale: string }) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  return (
    <li className="ecp-change" data-kind={entry.kind}>
      <button type="button" className="ecp-change__head" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <span className="ecp-change__kind">{t(CHANGE_KIND_KEYS[entry.kind])}</span>
        <span className="ecp-change__path">{entry.path}</span>
        {entry.renamedFrom !== undefined && (
          <span className="ecp-muted">← {entry.renamedFrom}</span>
        )}
        <span className="ecp-change__author">
          {t(
            entry.author === "agent"
              ? "ecp.live.authorAgent"
              : entry.author === "observed"
                ? "ecp.live.authorObserved"
                : "ecp.live.authorUnknown",
          )}
        </span>
        <span className="ecp-muted">{formatWhen(entry.at, locale)}</span>
      </button>
      {open && <ChangeDetails entry={entry} />}
    </li>
  );
}

function ChangeDetails({ entry }: { entry: ChangeEntry }) {
  const { t } = useLocale();
  const diffStored = entry.diff.stored;
  return (
    <div className="ecp-change__details">
      <ProvenanceBadge event={entry.event} />
      {entry.git !== undefined && (
        <p className="ecp-status">
          git {entry.git.command ?? "?"}
          {entry.git.branch !== undefined ? ` · ${entry.git.branch}` : ""}
          {entry.git.commit !== undefined ? ` · ${entry.git.commit}` : ""}
          {entry.git.result !== undefined ? ` · ${entry.git.result}` : ""}
        </p>
      )}
      {entry.reason !== undefined && <p className="ecp-status ecp-status--error">{entry.reason}</p>}
      <p className="ecp-status">{t("ecp.live.diffMeta")}</p>
      <ul className="ecp-change__meta">
        {entry.area !== undefined && (
          <li>
            {t("ecp.live.changeArea")}: {entry.area}
          </li>
        )}
        {entry.sizeBefore !== undefined && (
          <li>
            {t("ecp.live.changeSizeBefore")}: {entry.sizeBefore}
          </li>
        )}
        {entry.size !== undefined && (
          <li>
            {t("ecp.live.changeSize")}: {entry.size}
          </li>
        )}
        {entry.diff.hashBefore !== undefined && (
          <li>
            {t("ecp.live.changeHashBefore")}: <code>{entry.diff.hashBefore.slice(0, 16)}…</code>
          </li>
        )}
        {entry.diff.hashAfter !== undefined && (
          <li>
            {t("ecp.live.changeHashAfter")}: <code>{entry.diff.hashAfter.slice(0, 16)}…</code>
          </li>
        )}
      </ul>
      {/* Diff (§6.2): содержимое хранится отдельно от события и может
          отсутствовать — это честно называется, а не выдумывается. */}
      <div className="ecp-change__diff">
        {diffStored ? (
          <p className="ecp-status">
            {t("ecp.live.diffRef")}: <code>{entry.diff.ref}</code>
          </p>
        ) : (
          <p className="ecp-status ecp-status--muted">
            {t("ecp.live.diffNotStored")}
            {entry.diff.ref !== "" ? (
              <>
                {" · "}
                {t("ecp.live.diffRef")}: <code>{entry.diff.ref}</code>
              </>
            ) : null}
          </p>
        )}
      </div>
    </div>
  );
}

const PROCESS_STATUS_KEYS: Record<string, MessageKey> = {
  started: "ecp.live.processStarted",
  exited: "ecp.live.processExited",
  failed: "ecp.live.processFailed",
  terminated: "ecp.live.processTerminated",
  timeout: "ecp.live.processTimeout",
};

/** Processes (§6.3): фактические процессы с маскированными аргументами;
 *  охват наблюдения честен — адаптер видит только свои процессы (§6.4). */
export function ProcessesSection({
  events,
  coverage,
}: {
  events: readonly EcpExecutionEvent[];
  coverage: "full" | "partial" | "none";
}) {
  const { t, locale } = useLocale();
  const rows = useMemo(() => processRows(events), [events]);
  const state = sectionState(rows.length, coverage);
  return (
    <section className="ecp-section">
      <h3>{t("ecp.live.processes")}</h3>
      {state === "unavailable" ? (
        <p className="ecp-section__empty">{t("ecp.live.processesUnavailable")}</p>
      ) : rows.length === 0 ? (
        <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
      ) : (
        <ol className="ecp-timeline">
          {rows.map((row) => (
            <ProcessRowView key={row.event.event_id} row={row} locale={locale} />
          ))}
        </ol>
      )}
      {coverage === "partial" && rows.length > 0 && (
        <p className="ecp-status ecp-status--muted">{t("ecp.live.processesPartial")}</p>
      )}
    </section>
  );
}

function ProcessRowView({ row, locale }: { row: ProcessRow; locale: string }) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  return (
    <li className="ecp-process" data-status={row.status}>
      <button type="button" className="ecp-change__head" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <span className="ecp-change__kind">{t(PROCESS_STATUS_KEYS[row.status] ?? "ecp.live.processStarted")}</span>
        <span className="ecp-change__path">{row.command}</span>
        <span className="ecp-muted">{formatWhen(row.at, locale)}</span>
      </button>
      {open && (
        <div className="ecp-change__details">
          <ProvenanceBadge event={row.event} />
          <ul className="ecp-change__meta">
            {row.executable !== "" && (
              <li>
                {t("ecp.live.processExecutable")}: <code>{row.executable}</code>
              </li>
            )}
            {row.pid !== undefined && (
              <li>
                {t("ecp.live.processPid")}: {row.pid}
              </li>
            )}
            {row.workingDirectory !== undefined && (
              <li>
                {t("ecp.live.processCwd")}: <code>{row.workingDirectory}</code>
              </li>
            )}
            {row.exitCode !== undefined && (
              <li>
                {t("ecp.live.processExit", { code: String(row.exitCode) })}
              </li>
            )}
            {row.durationMs !== undefined && row.durationMs > 0 && (
              <li>{t("ecp.live.processDuration", { ms: String(row.durationMs) })}</li>
            )}
          </ul>
          {row.scope !== undefined && (
            <p className="ecp-status ecp-status--muted">{t("ecp.live.processesPartial")}</p>
          )}
        </div>
      )}
    </li>
  );
}

/** Network (§6.5): наблюдаемые сетевые действия + честная availability-плашка
 *  (unavailable ≠ «сети не было»). */
export function NetworkSection({
  events,
  coverage,
}: {
  events: readonly EcpExecutionEvent[];
  coverage: "full" | "partial" | "none";
}) {
  const { t, locale } = useLocale();
  const rows = useMemo(() => networkRows(events), [events]);
  const state = sectionState(rows.length, coverage);
  return (
    <section className="ecp-section">
      <h3>{t("ecp.live.network")}</h3>
      {state === "unavailable" ? (
        <p className="ecp-section__empty">{t("ecp.live.networkUnavailable")}</p>
      ) : rows.length === 0 ? (
        <p className="ecp-section__empty">{t("ecp.live.networkNoData")}</p>
      ) : (
        <ol className="ecp-timeline">
          {rows.map((row) => (
            <NetworkRowView key={row.event.event_id} row={row} locale={locale} />
          ))}
        </ol>
      )}
      {state === "data" && coverage === "partial" && (
        <p className="ecp-status ecp-status--muted">{t("ecp.live.networkPartial")}</p>
      )}
    </section>
  );
}

function NetworkRowView({ row, locale }: { row: NetworkRow; locale: string }) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const address = row.port !== undefined ? `${row.host}:${row.port}` : row.host;
  return (
    <li className="ecp-network" data-result={row.result ?? ""}>
      <button type="button" className="ecp-change__head" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <span className="ecp-change__kind">
          {t(`ecp.live.network.${row.event.event_type.slice("network.".length)}` as MessageKey)}
        </span>
        <span className="ecp-change__path">{address}</span>
        {row.decision !== undefined && (
          <span className={`ecp-badge ecp-badge--${row.decision === "denied" ? "danger" : "muted"}`}>{row.decision}</span>
        )}
        <span className="ecp-muted">{formatWhen(row.at, locale)}</span>
      </button>
      {open && (
        <div className="ecp-change__details">
          <ProvenanceBadge event={row.event} />
          <ul className="ecp-change__meta">
            {row.protocol !== undefined && (
              <li>
                {t("ecp.live.networkProtocol")}: {row.protocol}
              </li>
            )}
            {row.direction !== undefined && (
              <li>
                {t("ecp.live.networkDirection")}: {row.direction}
              </li>
            )}
            {row.initiator !== undefined && row.initiator !== "" && (
              <li>
                {t("ecp.live.networkInitiator")}: <code>{row.initiator}</code>
              </li>
            )}
            {row.policy !== undefined && (
              <li>
                {t("ecp.live.networkPolicy")}: <code>{row.policy}</code>
              </li>
            )}
            {row.statusCode !== undefined && row.statusCode > 0 && (
              <li>
                {t("ecp.live.networkStatus")}: {row.statusCode}
              </li>
            )}
            {row.tunnelId !== undefined && (
              <li>
                {t("ecp.live.networkTunnel")}: <code>{row.tunnelId}</code>
              </li>
            )}
          </ul>
          {row.reason !== undefined && <p className="ecp-status">{row.reason}</p>}
        </div>
      )}
    </li>
  );
}
