//! Personal Supervisor (§14 ТЗ): анализ обязательств, выявление проблем,
//! рекомендации, уровни автономии, принцип ненавязчивости и Calendar
//! Intelligence (§4.6). Детерминированные правила — LLM не требуется.

use chrono::{DateTime, Duration, NaiveDate, Utc};
use serde::{Deserialize, Serialize};

use protocol::ids::{ArtifactId, CalendarEventId, PersonId, ProjectId, TaskId};
use protocol::{
    AgentStatus, AgentTask, CalendarEvent, Goal, GoalStatus, HITLRequestState, HITLRequestWithContext,
    Mandate, Person, PlanningSuggestion, Priority, Project, Task, TaskStatus, TimeBlock, Workspace,
};

/// Стандартный бюджет рабочего времени в день, минуты.
pub const DEFAULT_WORKDAY_MINUTES: u32 = 480;
/// Обязательство не трогали дольше этого срока — «забытое» (§14.2).
pub const FORGOTTEN_AFTER_DAYS: i64 = 14;
/// Задача в работе без обновлений дольше этого срока — «без движения».
pub const STALLED_AFTER_DAYS: i64 = 3;
/// Горизонт приближающегося срока, часы.
pub const DEADLINE_WINDOW_HOURS: i64 = 48;
/// Горизонт срока договорённости, часы.
pub const AGREEMENT_WINDOW_HOURS: i64 = 24;

// ---------------------------------------------------------------------------
// Снимок обязательств (§14.1)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AgreementStatus {
    #[default]
    Open,
    Done,
    Cancelled,
}

/// Договорённость, зафиксированная вручную или извлечённая из встречи (§4.6).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Agreement {
    pub id: String,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner: Option<PersonId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source_event_id: Option<CalendarEventId>,
    #[serde(default)]
    pub status: AgreementStatus,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub linked_task_ids: Vec<TaskId>,
    pub created_at: DateTime<Utc>,
}

/// Снимок обязательств пользователя — вход анализа (§14.1):
/// задачи (личные и командные), календарь, блоки, сроки, договорённости,
/// активные проекты, делегированные задачи и ожидающие согласования.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CommitmentSnapshot {
    /// Момент снимка — детерминированная точка отсчёта анализа.
    pub taken_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub person: Option<Person>,
    #[serde(default)]
    pub tasks: Vec<Task>,
    #[serde(default)]
    pub calendar_events: Vec<CalendarEvent>,
    #[serde(default)]
    pub time_blocks: Vec<TimeBlock>,
    #[serde(default)]
    pub projects: Vec<Project>,
    #[serde(default)]
    pub workspaces: Vec<Workspace>,
    #[serde(default)]
    pub goals: Vec<Goal>,
    #[serde(default)]
    pub agent_tasks: Vec<AgentTask>,
    /// Ожидающие согласования (Waiting for Me).
    #[serde(default)]
    pub pending_approvals: Vec<HITLRequestWithContext>,
    #[serde(default)]
    pub agreements: Vec<Agreement>,
    /// Доступный бюджет рабочего времени, минуты в день.
    #[serde(default = "default_workday_minutes")]
    pub workday_minutes: u32,
}

fn default_workday_minutes() -> u32 {
    DEFAULT_WORKDAY_MINUTES
}

impl Default for CommitmentSnapshot {
    fn default() -> Self {
        Self {
            taken_at: DateTime::<Utc>::UNIX_EPOCH,
            person: None,
            tasks: Vec::new(),
            calendar_events: Vec::new(),
            time_blocks: Vec::new(),
            projects: Vec::new(),
            workspaces: Vec::new(),
            goals: Vec::new(),
            agent_tasks: Vec::new(),
            pending_approvals: Vec::new(),
            agreements: Vec::new(),
            workday_minutes: DEFAULT_WORKDAY_MINUTES,
        }
    }
}

// ---------------------------------------------------------------------------
// Проблемы (§14.2)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Severity {
    Low,
    Medium,
    High,
    Critical,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ProblemKind {
    /// Перегрузка: обязательств больше рабочего времени.
    Overload,
    /// Конфликт расписания.
    ScheduleConflict,
    /// Забытое обязательство: давно не тронуто.
    ForgottenObligation,
    /// Приближающийся или пропущенный срок.
    ApproachingDeadline,
    /// Задача без движения.
    StalledTask,
    /// Неисполненная договорённость.
    UnkeptAgreement,
    /// Несоответствие приоритетов.
    PriorityMismatch,
    /// Блокировка командной работы.
    TeamBlocker,
    /// Задача, целесообразная для делегирования.
    DelegationCandidate,
}

impl ProblemKind {
    pub fn as_str(&self) -> &'static str {
        match self {
            ProblemKind::Overload => "overload",
            ProblemKind::ScheduleConflict => "schedule_conflict",
            ProblemKind::ForgottenObligation => "forgotten_obligation",
            ProblemKind::ApproachingDeadline => "approaching_deadline",
            ProblemKind::StalledTask => "stalled_task",
            ProblemKind::UnkeptAgreement => "unkept_agreement",
            ProblemKind::PriorityMismatch => "priority_mismatch",
            ProblemKind::TeamBlocker => "team_blocker",
            ProblemKind::DelegationCandidate => "delegation_candidate",
        }
    }
}

/// Устойчивый отпечаток проблемы: повторные предложения с тем же отпечатком
/// подавляются (§14.5).
pub fn fingerprint(kind: ProblemKind, target_ids: &[String]) -> String {
    let mut ids = target_ids.to_vec();
    ids.sort_unstable();
    format!("{}:{}", kind.as_str(), ids.join(","))
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Problem {
    pub kind: ProblemKind,
    pub severity: Severity,
    pub summary: String,
    pub detail: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub target_ids: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
}

impl Problem {
    pub fn fingerprint(&self) -> String {
        fingerprint(self.kind, &self.target_ids)
    }
}

fn is_active_task(task: &Task) -> bool {
    !matches!(task.status, TaskStatus::Completed | TaskStatus::Cancelled)
}

fn day_start(now: DateTime<Utc>) -> DateTime<Utc> {
    now.date_naive()
        .and_hms_opt(0, 0, 0)
        .expect("midnight is valid")
        .and_utc()
}

fn day_end(now: DateTime<Utc>) -> DateTime<Utc> {
    day_start(now) + Duration::days(1)
}

fn overlap_minutes(a_start: DateTime<Utc>, a_end: DateTime<Utc>, b_start: DateTime<Utc>, b_end: DateTime<Utc>) -> i64 {
    let start = a_start.max(b_start);
    let end = a_end.min(b_end);
    if end > start { (end - start).num_minutes() } else { 0 }
}

fn fmt_hhmm(at: DateTime<Utc>) -> String {
    at.format("%H:%M").to_string()
}

fn event_with_attendees(snapshot: &CommitmentSnapshot, id: &str) -> bool {
    snapshot
        .calendar_events
        .iter()
        .any(|e| e.id.as_str() == id && !e.attendees.is_empty())
}

fn owns_task(snapshot: &CommitmentSnapshot, task: &Task) -> bool {
    task.assignee
        .as_ref()
        .is_none_or(|assignee| snapshot.person.as_ref().is_none_or(|p| *assignee == p.id))
}

/// Перегрузка дня: обязательств больше рабочего времени (§14.2).
pub fn detect_overload(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let (ds, de) = (day_start(now), day_end(now));
    let mut load: i64 = 0;
    let mut targets: Vec<String> = Vec::new();

    for event in &snapshot.calendar_events {
        if event.all_day {
            continue;
        }
        let minutes = overlap_minutes(event.start, event.end, ds, de);
        if minutes > 0 {
            load += minutes;
            targets.push(event.id.as_str().to_string());
        }
    }

    let mut covered_task_ids: Vec<&str> = Vec::new();
    for block in &snapshot.time_blocks {
        let minutes = overlap_minutes(block.start, block.end, ds, de);
        if minutes > 0 {
            load += minutes;
            targets.push(block.id.as_str().to_string());
            if let Some(task_id) = &block.task_id {
                covered_task_ids.push(task_id.as_str());
            }
        }
    }

    for task in &snapshot.tasks {
        if !is_active_task(task) || task.delegated_agent_id.is_some() {
            continue;
        }
        let due_today = task.due_at.is_some_and(|d| d >= ds && d < de);
        let scheduled_today = task.scheduled_at.is_some_and(|s| s >= ds && s < de);
        if (due_today || scheduled_today) && !covered_task_ids.contains(&task.id.as_str()) {
            load += i64::from(task.estimate_minutes.unwrap_or(0));
            targets.push(task.id.as_str().to_string());
        }
    }

    let budget = i64::from(snapshot.workday_minutes.max(1));
    if load <= budget {
        return Vec::new();
    }
    let severity = if load * 2 > budget * 3 { Severity::Critical } else { Severity::High };
    vec![Problem {
        kind: ProblemKind::Overload,
        severity,
        summary: format!("Перегрузка дня: {load} мин обязательств при бюджете {budget} мин"),
        detail: "Обязательств больше рабочего времени: часть работы не поместится в день.".to_string(),
        target_ids: targets,
        due_at: Some(de),
    }]
}

/// Конфликты расписания: пересечения событий и временных блоков дня (§14.2).
pub fn detect_schedule_conflicts(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let (ds, de) = (day_start(now), day_end(now));

    struct Item {
        id: String,
        title: String,
        start: DateTime<Utc>,
        end: DateTime<Utc>,
        external: bool,
    }

    let mut items: Vec<Item> = Vec::new();
    for event in &snapshot.calendar_events {
        if event.all_day || overlap_minutes(event.start, event.end, ds, de) == 0 {
            continue;
        }
        items.push(Item {
            id: event.id.as_str().to_string(),
            title: event.title.clone(),
            start: event.start,
            end: event.end,
            external: !event.attendees.is_empty(),
        });
    }
    for block in &snapshot.time_blocks {
        if overlap_minutes(block.start, block.end, ds, de) == 0 {
            continue;
        }
        items.push(Item {
            id: block.id.as_str().to_string(),
            title: block.title.clone(),
            start: block.start,
            end: block.end,
            external: false,
        });
    }
    items.sort_by(|a, b| a.start.cmp(&b.start).then_with(|| a.end.cmp(&b.end)).then_with(|| a.id.cmp(&b.id)));

    let mut out = Vec::new();
    for i in 0..items.len() {
        for j in (i + 1)..items.len() {
            if items[j].start >= items[i].end {
                break;
            }
            let severity = if items[i].external || items[j].external { Severity::High } else { Severity::Medium };
            out.push(Problem {
                kind: ProblemKind::ScheduleConflict,
                severity,
                summary: format!("Конфликт расписания: «{}» и «{}» пересекаются", items[i].title, items[j].title),
                detail: format!(
                    "Интервалы {}–{} и {}–{} пересекаются.",
                    fmt_hhmm(items[i].start),
                    fmt_hhmm(items[i].end),
                    fmt_hhmm(items[j].start),
                    fmt_hhmm(items[j].end),
                ),
                target_ids: vec![items[i].id.clone(), items[j].id.clone()],
                due_at: Some(items[j].start),
            });
        }
    }
    out
}

/// Забытые обязательства: давно не тронуты (§14.2).
pub fn detect_forgotten_obligations(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let mut out = Vec::new();
    for task in &snapshot.tasks {
        if !is_active_task(task) || task.delegated_agent_id.is_some() {
            continue;
        }
        let idle = now - task.updated_at;
        if idle <= Duration::days(FORGOTTEN_AFTER_DAYS) {
            continue;
        }
        let urgent = task.due_at.is_some_and(|d| d < now + Duration::days(3));
        out.push(Problem {
            kind: ProblemKind::ForgottenObligation,
            severity: if urgent { Severity::High } else { Severity::Medium },
            summary: format!("Обязательство «{}» не трогали {} дн.", task.title, idle.num_days()),
            detail: "Обязательство давно не обновлялось и могло быть забыто.".to_string(),
            target_ids: vec![task.id.as_str().to_string()],
            due_at: task.due_at,
        });
    }
    out
}

/// Приближающиеся сроки задач и проектов (§14.2).
pub fn detect_deadlines(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let mut out = Vec::new();

    for task in &snapshot.tasks {
        if !is_active_task(task) {
            continue;
        }
        let Some(due) = task.due_at else { continue };
        if due < now {
            out.push(Problem {
                kind: ProblemKind::ApproachingDeadline,
                severity: Severity::Critical,
                summary: format!("Срок задачи «{}» пропущен", task.title),
                detail: format!("Срок истёк {} — обязательство не выполнено.", fmt_hhmm(due)),
                target_ids: vec![task.id.as_str().to_string()],
                due_at: Some(due),
            });
        } else if due < now + Duration::hours(DEADLINE_WINDOW_HOURS) {
            out.push(Problem {
                kind: ProblemKind::ApproachingDeadline,
                severity: Severity::High,
                summary: format!("Срок задачи «{}» наступает через {} ч", task.title, (due - now).num_hours()),
                detail: "Срок близко, но под задачу не выделено достаточно времени.".to_string(),
                target_ids: vec![task.id.as_str().to_string()],
                due_at: Some(due),
            });
        }
    }

    for project in &snapshot.projects {
        if project.archived_at.is_some() {
            continue;
        }
        let Some(due) = project.due_at else { continue };
        if due < now {
            out.push(Problem {
                kind: ProblemKind::ApproachingDeadline,
                severity: Severity::High,
                summary: format!("Срок проекта «{}» пропущен", project.name),
                detail: "Ожидаемый результат проекта не достигнут к сроку.".to_string(),
                target_ids: vec![project.id.as_str().to_string()],
                due_at: Some(due),
            });
        } else if due < now + Duration::days(7) {
            out.push(Problem {
                kind: ProblemKind::ApproachingDeadline,
                severity: Severity::Medium,
                summary: format!("Срок проекта «{}» через {} дн.", project.name, (due - now).num_days()),
                detail: "Срок проекта близко — стоит проверить прогресс.".to_string(),
                target_ids: vec![project.id.as_str().to_string()],
                due_at: Some(due),
            });
        }
    }
    out
}

/// Задачи без движения: в работе, но без обновлений; заблокированные агенты (§14.2).
pub fn detect_stalled(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let mut out = Vec::new();

    for task in &snapshot.tasks {
        if !matches!(task.status, TaskStatus::InProgress | TaskStatus::Blocked) || task.delegated_agent_id.is_some() {
            continue;
        }
        let idle = now - task.updated_at;
        if idle <= Duration::days(STALLED_AFTER_DAYS) {
            continue;
        }
        let blocked = task.status == TaskStatus::Blocked;
        out.push(Problem {
            kind: ProblemKind::StalledTask,
            severity: if blocked { Severity::High } else { Severity::Medium },
            summary: format!("Задача «{}» без движения {} дн.", task.title, idle.num_days()),
            detail: if blocked {
                "Задача заблокирована и не двигается.".to_string()
            } else {
                "Задача в работе, но прогресса давно нет.".to_string()
            },
            target_ids: vec![task.id.as_str().to_string()],
            due_at: task.due_at,
        });
    }

    for agent_task in &snapshot.agent_tasks {
        let blocked = agent_task.status == AgentStatus::Blocked || agent_task.blocked_reason.is_some();
        if !blocked {
            continue;
        }
        out.push(Problem {
            kind: ProblemKind::StalledTask,
            severity: Severity::High,
            summary: format!("Делегированная задача «{}» заблокирована", agent_task.title),
            detail: agent_task
                .blocked_reason
                .clone()
                .unwrap_or_else(|| "Агент остановлен и ждёт решения.".to_string()),
            target_ids: vec![agent_task.id.as_str().to_string()],
            due_at: None,
        });
    }
    out
}

/// Неисполненные договорённости (§14.2, §4.6).
pub fn detect_unkept_agreements(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let mut out = Vec::new();
    for agreement in &snapshot.agreements {
        if agreement.status != AgreementStatus::Open {
            continue;
        }
        let problem = match agreement.due_at {
            Some(due) if due < now => Problem {
                kind: ProblemKind::UnkeptAgreement,
                severity: Severity::High,
                summary: format!("Договорённость «{}» не исполнена", agreement.title),
                detail: format!("Срок договорённости истёк {}.", fmt_hhmm(due)),
                target_ids: vec![agreement.id.clone()],
                due_at: Some(due),
            },
            Some(due) if due < now + Duration::hours(AGREEMENT_WINDOW_HOURS) => Problem {
                kind: ProblemKind::UnkeptAgreement,
                severity: Severity::Medium,
                summary: format!("Срок договорённости «{}» наступает", agreement.title),
                detail: "Договорённость должна быть исполнена в ближайшее время.".to_string(),
                target_ids: vec![agreement.id.clone()],
                due_at: Some(due),
            },
            Some(_) => continue,
            None if now - agreement.created_at > Duration::days(7) => Problem {
                kind: ProblemKind::UnkeptAgreement,
                severity: Severity::Low,
                summary: format!("Договорённость «{}» без движения", agreement.title),
                detail: "У договорённости нет срока и прогресс не зафиксирован.".to_string(),
                target_ids: vec![agreement.id.clone()],
                due_at: None,
            },
            None => continue,
        };
        out.push(problem);
    }
    out
}

/// Несоответствие приоритетов (§14.2).
pub fn detect_priority_mismatch(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let mut out = Vec::new();
    for task in &snapshot.tasks {
        if !is_active_task(task) || task.delegated_agent_id.is_some() {
            continue;
        }
        let near_due = task.due_at.is_some_and(|d| d < now + Duration::hours(DEADLINE_WINDOW_HOURS));
        if near_due && matches!(task.priority, Priority::Low | Priority::Normal) {
            out.push(Problem {
                kind: ProblemKind::PriorityMismatch,
                severity: Severity::Medium,
                summary: format!("Приоритет задачи «{}» не соответствует сроку", task.title),
                detail: "Срок близко, но приоритет низкий: задача рискует не попасть в работу.".to_string(),
                target_ids: vec![task.id.as_str().to_string()],
                due_at: task.due_at,
            });
            continue;
        }
        let high = matches!(task.priority, Priority::Critical | Priority::High);
        if high && now - task.updated_at > Duration::days(STALLED_AFTER_DAYS) {
            out.push(Problem {
                kind: ProblemKind::PriorityMismatch,
                severity: Severity::Low,
                summary: format!("Заявленный приоритет задачи «{}» не подтверждается прогрессом", task.title),
                detail: "Высокий приоритет заявлен, но задача давно не двигалась.".to_string(),
                target_ids: vec![task.id.as_str().to_string()],
                due_at: task.due_at,
            });
        }
    }
    out
}

/// Блокировки командной работы (§14.2): командные задачи, цели, согласования.
pub fn detect_team_blockers(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let now = snapshot.taken_at;
    let mut out = Vec::new();

    for task in &snapshot.tasks {
        if !is_active_task(task) || task.workspace_ids.is_empty() {
            continue;
        }
        let mut targets = vec![task.id.as_str().to_string()];
        targets.extend(task.workspace_ids.iter().map(|w| w.as_str().to_string()));
        if task.status == TaskStatus::Blocked {
            out.push(Problem {
                kind: ProblemKind::TeamBlocker,
                severity: Severity::High,
                summary: format!("Командная задача «{}» заблокирована", task.title),
                detail: "Блокировка командной задачи задерживает работу workspace.".to_string(),
                target_ids: targets,
                due_at: task.due_at,
            });
        } else if task.due_at.is_some_and(|d| d < now) {
            out.push(Problem {
                kind: ProblemKind::TeamBlocker,
                severity: Severity::Medium,
                summary: format!("Командное обязательство «{}» просрочено", task.title),
                detail: "Сорвано командное обязательство — участники полагаются на результат.".to_string(),
                target_ids: targets,
                due_at: task.due_at,
            });
        }
    }

    for goal in &snapshot.goals {
        let problem = match goal.status {
            GoalStatus::AtRisk => Problem {
                kind: ProblemKind::TeamBlocker,
                severity: Severity::Medium,
                summary: format!("Цель workspace «{}» под угрозой", goal.title),
                detail: "Прогресс цели отстаёт от ожиданий команды.".to_string(),
                target_ids: vec![goal.id.as_str().to_string()],
                due_at: goal.due_at,
            },
            GoalStatus::Missed => Problem {
                kind: ProblemKind::TeamBlocker,
                severity: Severity::High,
                summary: format!("Цель workspace «{}» сорвана", goal.title),
                detail: "Цель не достигнута — требуется решение по обязательствам команды.".to_string(),
                target_ids: vec![goal.id.as_str().to_string()],
                due_at: goal.due_at,
            },
            _ => continue,
        };
        out.push(problem);
    }

    for pending in &snapshot.pending_approvals {
        if !matches!(pending.state, HITLRequestState::Pending | HITLRequestState::Deferred) {
            continue;
        }
        if now - pending.request.created_at <= Duration::days(1) {
            continue;
        }
        out.push(Problem {
            kind: ProblemKind::TeamBlocker,
            severity: Severity::Medium,
            summary: format!("Согласование «{}» ждёт решения больше суток", pending.request.reason),
            detail: "Отложенное согласование блокирует исполнителей.".to_string(),
            target_ids: vec![pending.request.id.as_str().to_string()],
            due_at: pending.request.deadline,
        });
    }
    out
}

/// Задачи, целесообразные для делегирования агенту (§14.2).
pub fn detect_delegation_candidates(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let mut out = Vec::new();
    for task in &snapshot.tasks {
        if !is_active_task(task) || task.delegated_agent_id.is_some() || task.status == TaskStatus::Delegated {
            continue;
        }
        let routine = matches!(task.priority, Priority::Low | Priority::Normal);
        if routine && task.estimate_minutes.unwrap_or(0) >= 60 {
            out.push(Problem {
                kind: ProblemKind::DelegationCandidate,
                severity: Severity::Low,
                summary: format!("Задача «{}» подходит для делегирования агенту", task.title),
                detail: format!(
                    "Оценка {} мин при приоритете {:?}: рутина может быть передана агенту.",
                    task.estimate_minutes.unwrap_or(0),
                    task.priority,
                ),
                target_ids: vec![task.id.as_str().to_string()],
                due_at: task.due_at,
            });
        }
    }
    out
}

/// Ранжирование проблем: значимость ↓, срок ↑ (без срока — в конце), затем
/// отпечаток — стабильный детерминированный порядок (§14.5).
pub fn rank_problems(mut problems: Vec<Problem>) -> Vec<Problem> {
    problems.sort_by(|a, b| {
        b.severity
            .cmp(&a.severity)
            .then_with(|| (a.due_at.is_none(), a.due_at).cmp(&(b.due_at.is_none(), b.due_at)))
            .then_with(|| a.fingerprint().cmp(&b.fingerprint()))
    });
    problems
}

/// Все детекторы проблем (§14.2).
pub fn detect_problems(snapshot: &CommitmentSnapshot) -> Vec<Problem> {
    let mut problems = Vec::new();
    problems.extend(detect_overload(snapshot));
    problems.extend(detect_schedule_conflicts(snapshot));
    problems.extend(detect_forgotten_obligations(snapshot));
    problems.extend(detect_deadlines(snapshot));
    problems.extend(detect_stalled(snapshot));
    problems.extend(detect_unkept_agreements(snapshot));
    problems.extend(detect_priority_mismatch(snapshot));
    problems.extend(detect_team_blockers(snapshot));
    problems.extend(detect_delegation_candidates(snapshot));
    rank_problems(problems)
}

// ---------------------------------------------------------------------------
// Рекомендации (§14.3)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum RecommendationKind {
    ReplanDay,
    MoveTask,
    ChangePriority,
    DelegateToAgent,
    AskColleague,
    ReserveTime,
    ReduceCommitments,
}

impl RecommendationKind {
    pub fn as_str(&self) -> &'static str {
        match self {
            RecommendationKind::ReplanDay => "replan_day",
            RecommendationKind::MoveTask => "move_task",
            RecommendationKind::ChangePriority => "change_priority",
            RecommendationKind::DelegateToAgent => "delegate_to_agent",
            RecommendationKind::AskColleague => "ask_colleague",
            RecommendationKind::ReserveTime => "reserve_time",
            RecommendationKind::ReduceCommitments => "reduce_commitments",
        }
    }
}

/// Рекомендация Supervisor: всегда с обоснованием и затрагиваемыми сущностями.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Recommendation {
    pub kind: RecommendationKind,
    pub summary: String,
    pub rationale: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub target_ids: Vec<String>,
    /// Затрагивает других участников — требуется явное подтверждение (§4.5).
    pub requires_authority: bool,
    pub problem_kind: ProblemKind,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
}

impl Recommendation {
    pub fn fingerprint(&self) -> String {
        fingerprint(self.problem_kind, &self.target_ids)
    }

    /// Действие автономии, соответствующее рекомендации (§14.4).
    pub fn autonomy_action(&self) -> AutonomyAction {
        match self.kind {
            RecommendationKind::ReplanDay => AutonomyAction::ReplanDay,
            RecommendationKind::MoveTask => {
                if self.requires_authority {
                    AutonomyAction::RescheduleMeeting
                } else {
                    AutonomyAction::RescheduleOwnTask
                }
            }
            RecommendationKind::ChangePriority => AutonomyAction::ChangeOwnPriority,
            RecommendationKind::DelegateToAgent => AutonomyAction::DelegateTask,
            RecommendationKind::AskColleague => AutonomyAction::AskColleagueHelp,
            RecommendationKind::ReserveTime => AutonomyAction::ReserveTime,
            RecommendationKind::ReduceCommitments => AutonomyAction::ReduceCommitments,
        }
    }

    /// Каноническое представление для контракта `PlanningSuggestion`.
    pub fn to_planning_suggestion(&self) -> PlanningSuggestion {
        PlanningSuggestion {
            id: format!("personal:{}", self.fingerprint()),
            kind: self.kind.as_str().to_string(),
            summary: self.summary.clone(),
            rationale: Some(self.rationale.clone()),
            target_ids: self.target_ids.clone(),
            requires_authority: self.requires_authority,
        }
    }
}

/// Рекомендация по проблеме: проблема → действие → обоснование (§14.3).
pub fn recommend(problem: &Problem, snapshot: &CommitmentSnapshot) -> Recommendation {
    let targets = problem.target_ids.clone();
    let (kind, summary, requires_authority) = match problem.kind {
        ProblemKind::Overload => {
            let involves_others = targets.iter().any(|id| event_with_attendees(snapshot, id));
            if problem.severity >= Severity::Critical {
                (RecommendationKind::ReduceCommitments, "Сократить число активных обязательств", involves_others)
            } else {
                (RecommendationKind::ReplanDay, "Перепланировать день", involves_others)
            }
        }
        ProblemKind::ScheduleConflict => {
            let involves_others = targets.iter().any(|id| event_with_attendees(snapshot, id));
            (RecommendationKind::MoveTask, "Перенести одно из пересекающихся событий", involves_others)
        }
        ProblemKind::ForgottenObligation => (
            RecommendationKind::ReserveTime,
            "Выделить время под обязательство или закрыть его",
            false,
        ),
        ProblemKind::ApproachingDeadline => (
            RecommendationKind::ReserveTime,
            "Выделить время под задачу до срока",
            false,
        ),
        ProblemKind::StalledTask => {
            let blocked = targets.iter().any(|id| {
                snapshot
                    .tasks
                    .iter()
                    .any(|t| t.id.as_str() == *id && t.status == TaskStatus::Blocked)
                    || snapshot.agent_tasks.iter().any(|a| a.id.as_str() == *id)
            });
            if blocked {
                (RecommendationKind::AskColleague, "Запросить помощь коллеги", true)
            } else {
                (RecommendationKind::MoveTask, "Перепланировать задачу", false)
            }
        }
        ProblemKind::UnkeptAgreement => {
            let owned_by_other = targets.iter().any(|id| {
                snapshot.agreements.iter().any(|a| {
                    a.id == *id
                        && a.owner
                            .as_ref()
                            .is_some_and(|owner| snapshot.person.as_ref().is_some_and(|p| *owner != p.id))
                })
            });
            if owned_by_other {
                (RecommendationKind::AskColleague, "Напомнить ответственному о договорённости", true)
            } else {
                (
                    RecommendationKind::ReserveTime,
                    "Выделить время на исполнение договорённости",
                    false,
                )
            }
        }
        ProblemKind::PriorityMismatch => {
            let foreign = targets
                .iter()
                .any(|id| snapshot.tasks.iter().any(|t| t.id.as_str() == *id && !owns_task(snapshot, t)));
            (RecommendationKind::ChangePriority, "Изменить приоритет задачи", foreign)
        }
        ProblemKind::TeamBlocker => (
            RecommendationKind::AskColleague,
            "Запросить помощь коллеги по командной работе",
            true,
        ),
        ProblemKind::DelegationCandidate => (
            RecommendationKind::DelegateToAgent,
            "Делегировать задачу агенту",
            false,
        ),
    };

    Recommendation {
        kind,
        summary: summary.to_string(),
        rationale: problem.detail.clone(),
        target_ids: targets,
        requires_authority,
        problem_kind: problem.kind,
        due_at: problem.due_at,
    }
}

/// Рекомендации по всем проблемам снимка.
pub fn recommend_all(snapshot: &CommitmentSnapshot) -> Vec<Recommendation> {
    detect_problems(snapshot)
        .iter()
        .map(|problem| recommend(problem, snapshot))
        .collect()
}

/// Предложения Supervisor в контракте `PlanningSuggestion` (§4.5).
pub fn planning_suggestions(snapshot: &CommitmentSnapshot) -> Vec<PlanningSuggestion> {
    recommend_all(snapshot)
        .iter()
        .map(Recommendation::to_planning_suggestion)
        .collect()
}

// ---------------------------------------------------------------------------
// Уровни автономии (§14.4)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AutonomyLevel {
    /// Только анализ и предложения.
    Advisory,
    /// Низкорисковые действия после подтверждения пользователя.
    Assisted,
    /// Автоматические операции строго в рамках мандата.
    ScopedAutonomy,
}

/// Классификация риска действия Supervisor.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ActionRisk {
    /// Низкорисковое действие в собственном контуре пользователя.
    Low,
    /// Затрагивает других участников.
    AffectsOthers,
    /// Никогда не выполняется автоматически (инвариант §14.4).
    NeverAuto,
}

/// Действие Supervisor, оцениваемое по уровню автономии.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AutonomyAction {
    ReplanDay,
    RescheduleOwnTask,
    ReserveTime,
    ChangeOwnPriority,
    DelegateTask,
    ReduceCommitments,
    AskColleagueHelp,
    RescheduleMeeting,
    CancelMeeting,
    ChangeOthersCommitment,
    LegalDecision,
}

impl AutonomyAction {
    pub fn as_str(&self) -> &'static str {
        match self {
            AutonomyAction::ReplanDay => "replan_day",
            AutonomyAction::RescheduleOwnTask => "reschedule_own_task",
            AutonomyAction::ReserveTime => "reserve_time",
            AutonomyAction::ChangeOwnPriority => "change_priority",
            AutonomyAction::DelegateTask => "delegate_task",
            AutonomyAction::ReduceCommitments => "reduce_commitments",
            AutonomyAction::AskColleagueHelp => "ask_colleague",
            AutonomyAction::RescheduleMeeting => "reschedule_meeting",
            AutonomyAction::CancelMeeting => "cancel_meeting",
            AutonomyAction::ChangeOthersCommitment => "change_others_commitment",
            AutonomyAction::LegalDecision => "legal_decision",
        }
    }

    pub fn risk(&self) -> ActionRisk {
        match self {
            AutonomyAction::ReplanDay
            | AutonomyAction::RescheduleOwnTask
            | AutonomyAction::ReserveTime
            | AutonomyAction::ChangeOwnPriority
            | AutonomyAction::DelegateTask
            | AutonomyAction::ReduceCommitments => ActionRisk::Low,
            AutonomyAction::AskColleagueHelp | AutonomyAction::RescheduleMeeting => ActionRisk::AffectsOthers,
            AutonomyAction::CancelMeeting
            | AutonomyAction::ChangeOthersCommitment
            | AutonomyAction::LegalDecision => ActionRisk::NeverAuto,
        }
    }
}

/// Что Supervisor вправе сделать с данным действием на данном уровне автономии.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Clearance {
    /// Только анализ и предложение.
    AnalysisOnly,
    /// Выполнение только после явного подтверждения пользователя.
    RequiresConfirmation,
    /// Автоматическое выполнение (только в мандате).
    AutoAllowed,
}

/// Инвариант §14.4: отмена встреч, изменение чужих обязательств и юридически
/// значимые решения никогда не выполняются автоматически.
pub fn is_forbidden_auto(action: AutonomyAction) -> bool {
    matches!(action.risk(), ActionRisk::NeverAuto)
}

/// Операция разрешена мандатом: мандат активен, операция не запрещена списками
/// и не отнесена к обязательным для человека.
pub fn mandate_permits(mandate: &Mandate, now: DateTime<Utc>, action: AutonomyAction) -> bool {
    if !mandate.is_active(now) {
        return false;
    }
    let op = action.as_str();
    let allowed = mandate
        .limits
        .allowed_operations
        .as_ref()
        .is_none_or(|ops| ops.iter().any(|o| o == op || o == "*"));
    let human_required = mandate
        .limits
        .human_required
        .as_ref()
        .is_some_and(|list| list.iter().any(|o| o == op || o == "*"));
    allowed && !human_required
}

/// Оценка допуска действия по уровню автономии и мандату (§14.4).
pub fn evaluate_autonomy(
    action: AutonomyAction,
    level: AutonomyLevel,
    mandate: Option<&Mandate>,
    now: DateTime<Utc>,
) -> Clearance {
    if is_forbidden_auto(action) {
        return match level {
            AutonomyLevel::Advisory => Clearance::AnalysisOnly,
            _ => Clearance::RequiresConfirmation,
        };
    }
    match level {
        AutonomyLevel::Advisory => Clearance::AnalysisOnly,
        AutonomyLevel::Assisted => Clearance::RequiresConfirmation,
        AutonomyLevel::ScopedAutonomy => match action.risk() {
            ActionRisk::Low => match mandate {
                Some(m) if mandate_permits(m, now, action) => Clearance::AutoAllowed,
                _ => Clearance::RequiresConfirmation,
            },
            _ => Clearance::RequiresConfirmation,
        },
    }
}

/// Действие может быть выполнено без участия пользователя.
pub fn is_auto_allowed(
    action: AutonomyAction,
    level: AutonomyLevel,
    mandate: Option<&Mandate>,
    now: DateTime<Utc>,
) -> bool {
    evaluate_autonomy(action, level, mandate, now) == Clearance::AutoAllowed
}

// ---------------------------------------------------------------------------
// Принцип ненавязчивости (§14.5)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum UserChoice {
    /// «Применить» — принято.
    Accept,
    /// «Позже» — отложено.
    Snooze,
    /// Отклонено.
    Dismiss,
    /// «Не предлагать» — подавить навсегда.
    Suppress,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InterventionRecord {
    pub fingerprint: String,
    pub choice: UserChoice,
    pub at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct IntrusivenessPolicy {
    /// Максимум вмешательств в день (§14.5).
    pub max_interventions_per_day: u32,
    /// «Позже»: повторное предложение не раньше, чем через столько часов.
    pub snooze_hours: u32,
    /// Отклонённое предложение не показывается столько часов.
    pub dismiss_hours: u32,
    /// Показывать только проблемы не ниже этой значимости.
    pub min_severity: Severity,
}

impl Default for IntrusivenessPolicy {
    fn default() -> Self {
        Self {
            max_interventions_per_day: 3,
            snooze_hours: 24,
            dismiss_hours: 72,
            min_severity: Severity::Low,
        }
    }
}

/// Отбор вмешательств: учёт истории решений, подавление повторов,
/// ограничение частоты (§14.5). Вход ранжируется [`rank_problems`].
pub fn select_interventions(
    problems: Vec<Problem>,
    history: &[InterventionRecord],
    now: DateTime<Utc>,
    policy: &IntrusivenessPolicy,
) -> Vec<Problem> {
    let ranked = rank_problems(problems);
    let today_count = history
        .iter()
        .filter(|record| record.at >= day_start(now) && record.at < day_end(now))
        .count();
    let available = policy.max_interventions_per_day.saturating_sub(today_count as u32) as usize;

    let mut selected: Vec<Problem> = Vec::new();
    let mut seen: Vec<String> = Vec::new();
    'outer: for problem in ranked {
        if problem.severity < policy.min_severity {
            continue;
        }
        let fp = problem.fingerprint();
        if seen.contains(&fp) {
            continue;
        }
        seen.push(fp.clone());
        for record in history.iter().filter(|record| record.fingerprint == fp) {
            match record.choice {
                UserChoice::Accept | UserChoice::Suppress => continue 'outer,
                UserChoice::Snooze => {
                    if now < record.at + Duration::hours(i64::from(policy.snooze_hours)) {
                        continue 'outer;
                    }
                }
                UserChoice::Dismiss => {
                    if now < record.at + Duration::hours(i64::from(policy.dismiss_hours)) {
                        continue 'outer;
                    }
                }
            }
        }
        if selected.len() >= available {
            break;
        }
        selected.push(problem);
    }
    selected
}

/// Итоговый отчёт Personal Supervisor: проблемы → рекомендации → предложения.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SupervisorReport {
    pub problems: Vec<Problem>,
    pub recommendations: Vec<Recommendation>,
    pub suggestions: Vec<PlanningSuggestion>,
}

/// Полный анализ снимка с учётом истории решений и принципа ненавязчивости.
pub fn analyze(
    snapshot: &CommitmentSnapshot,
    history: &[InterventionRecord],
    policy: &IntrusivenessPolicy,
) -> SupervisorReport {
    let problems = select_interventions(detect_problems(snapshot), history, snapshot.taken_at, policy);
    let recommendations: Vec<Recommendation> =
        problems.iter().map(|problem| recommend(problem, snapshot)).collect();
    let suggestions: Vec<PlanningSuggestion> =
        recommendations.iter().map(Recommendation::to_planning_suggestion).collect();
    SupervisorReport {
        problems,
        recommendations,
        suggestions,
    }
}

// ---------------------------------------------------------------------------
// Calendar Intelligence (§4.6)
// ---------------------------------------------------------------------------

/// Результат встречи: фиксация договорённостей и извлечение задач.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct MeetingOutcome {
    pub event_id: CalendarEventId,
    pub occurred_at: DateTime<Utc>,
    pub notes: String,
}

const AGREEMENT_MARKERS: &[&str] = &[
    "договорились",
    "договорённость",
    "договоренность",
    "согласовали",
    "next step",
    "next",
    "action",
    "todo",
    "задача",
    "task",
];

fn parse_agreement_line(line: &str) -> Option<(String, bool)> {
    let trimmed = line.trim();
    let lower = trimmed.to_lowercase();
    let (skip_chars, done) = if lower.starts_with("- [x]") || lower.starts_with("* [x]") {
        (5, true)
    } else if lower.starts_with("- [ ]") || lower.starts_with("* [ ]") {
        (5, false)
    } else {
        let mut matched = None;
        for marker in AGREEMENT_MARKERS {
            if lower.starts_with(marker) {
                let rest = &lower[marker.len()..];
                if rest.is_empty() || rest.starts_with(':') || rest.starts_with(' ') {
                    matched = Some((marker.chars().count(), false));
                    break;
                }
            }
        }
        matched?
    };
    let title: String = trimmed.chars().skip(skip_chars).collect();
    let title = title.trim_start_matches([':', ' ', '\t', '—', '-']).trim().to_string();
    if title.is_empty() {
        None
    } else {
        Some((title, done))
    }
}

fn extract_owner(title: &str) -> Option<PersonId> {
    for token in title.split_whitespace() {
        if let Some(name) = token.strip_prefix('@') {
            let name = name.trim_end_matches(|c: char| !c.is_alphanumeric());
            if !name.is_empty() {
                return Some(PersonId::new(name));
            }
        }
    }
    None
}

fn parse_iso_date(candidate: &str) -> Option<NaiveDate> {
    let bytes = candidate.as_bytes();
    if bytes.len() != 10 {
        return None;
    }
    let digit = |i: usize| bytes[i].is_ascii_digit();
    if !(digit(0)
        && digit(1)
        && digit(2)
        && digit(3)
        && bytes[4] == b'-'
        && digit(5)
        && digit(6)
        && bytes[7] == b'-'
        && digit(8)
        && digit(9))
    {
        return None;
    }
    NaiveDate::parse_from_str(candidate, "%Y-%m-%d").ok()
}

fn extract_due(title: &str) -> Option<DateTime<Utc>> {
    for (i, _) in title.char_indices() {
        if let Some(candidate) = title.get(i..i + 10) {
            if let Some(date) = parse_iso_date(candidate) {
                return date.and_hms_opt(0, 0, 0).map(|dt| dt.and_utc());
            }
        }
    }
    None
}

fn normalize_title(title: &str) -> String {
    title
        .to_lowercase()
        .trim_matches(|c: char| !c.is_alphanumeric())
        .split_whitespace()
        .collect::<Vec<_>>()
        .join(" ")
}

fn significant_tokens(title: &str) -> Vec<String> {
    title
        .to_lowercase()
        .split(|c: char| !c.is_alphanumeric())
        .filter(|word| word.chars().count() >= 3)
        .map(str::to_string)
        .collect()
}

/// Извлечение договорённостей из результатов встречи (§4.6).
/// Строки-маркеры и чекбоксы становятся договорённостями; дубли по названию
/// внутри одной встречи не создаются.
pub fn extract_agreements(outcome: &MeetingOutcome) -> Vec<Agreement> {
    let mut out: Vec<Agreement> = Vec::new();
    for line in outcome.notes.lines() {
        let Some((title, done)) = parse_agreement_line(line) else { continue };
        let normalized = normalize_title(&title);
        if normalized.is_empty() || out.iter().any(|a| normalize_title(&a.title) == normalized) {
            continue;
        }
        let owner = extract_owner(&title);
        let due_at = extract_due(&title);
        out.push(Agreement {
            id: format!("agreement:{}:{}", outcome.event_id.as_str(), out.len()),
            title,
            owner,
            due_at,
            source_event_id: Some(outcome.event_id.clone()),
            status: if done { AgreementStatus::Done } else { AgreementStatus::Open },
            linked_task_ids: Vec::new(),
            created_at: outcome.occurred_at,
        });
    }
    out
}

/// Связь договорённости с существующей задачей (без создания дублей, §4.6).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum MatchKind {
    /// Совпадение нормализованного названия.
    Title,
    /// Совпадение по значимым словам.
    Keywords,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AgreementLink {
    pub agreement_id: String,
    pub task_id: TaskId,
    pub match_kind: MatchKind,
}

/// Связывание договорённостей с существующими задачами: точное название,
/// затем пересечение значимых слов. Дубли задач не создаются — возвращается
/// связь с существующей сущностью.
pub fn link_agreements(agreements: &[Agreement], tasks: &[Task]) -> Vec<AgreementLink> {
    let mut links = Vec::new();
    for agreement in agreements {
        if agreement.status != AgreementStatus::Open {
            continue;
        }
        let normalized = normalize_title(&agreement.title);
        if let Some(task) = tasks.iter().find(|t| normalize_title(&t.title) == normalized) {
            links.push(AgreementLink {
                agreement_id: agreement.id.clone(),
                task_id: task.id.clone(),
                match_kind: MatchKind::Title,
            });
            continue;
        }
        let target_tokens = significant_tokens(&agreement.title);
        if target_tokens.is_empty() {
            continue;
        }
        let mut best: Option<(&Task, usize)> = None;
        for task in tasks {
            if !is_active_task(task) {
                continue;
            }
            let task_tokens = significant_tokens(&task.title);
            let overlap = target_tokens.iter().filter(|token| task_tokens.contains(token)).count();
            let bound = target_tokens.len().min(task_tokens.len()).max(1);
            if overlap < 2 || overlap * 2 < bound {
                continue;
            }
            if best.is_none_or(|(_, best_overlap)| overlap > best_overlap) {
                best = Some((task, overlap));
            }
        }
        if let Some((task, _)) = best {
            links.push(AgreementLink {
                agreement_id: agreement.id.clone(),
                task_id: task.id.clone(),
                match_kind: MatchKind::Keywords,
            });
        }
    }
    links
}

/// Договорённость после связывания: либо привязана к существующей задаче,
/// либо требует создания новой.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct LinkedAgreement {
    pub agreement: Agreement,
    pub linked_task: Option<TaskId>,
}

/// Извлечение договорённостей из встречи и связывание с существующими
/// сущностями (§4.6): уже известные открытые договорённости не дублируются.
pub fn extract_and_link(
    outcome: &MeetingOutcome,
    tasks: &[Task],
    known: &[Agreement],
) -> Vec<LinkedAgreement> {
    let mut out = Vec::new();
    for mut agreement in extract_agreements(outcome) {
        let normalized = normalize_title(&agreement.title);
        if known
            .iter()
            .any(|k| k.status == AgreementStatus::Open && normalize_title(&k.title) == normalized)
        {
            continue;
        }
        let link = link_agreements(std::slice::from_ref(&agreement), tasks).into_iter().next();
        match link {
            Some(link) => {
                agreement.linked_task_ids.push(link.task_id.clone());
                out.push(LinkedAgreement { agreement, linked_task: Some(link.task_id) });
            }
            None => out.push(LinkedAgreement { agreement, linked_task: None }),
        }
    }
    out
}

/// Подготовка к встрече (§4.6): контекст из связанных проектов,
/// вопросы и материалы.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct MeetingPrep {
    pub event_id: CalendarEventId,
    pub title: String,
    pub related_project_ids: Vec<ProjectId>,
    pub related_task_ids: Vec<TaskId>,
    pub open_agreement_ids: Vec<String>,
    pub questions: Vec<String>,
    pub materials: Vec<ArtifactId>,
}

fn shares_token(a: &[String], b: &[String]) -> bool {
    a.iter().any(|token| b.contains(token))
}

/// Сбор контекста встречи из связанных проектов и задач (§4.6).
pub fn prepare_meeting(event: &CalendarEvent, snapshot: &CommitmentSnapshot) -> MeetingPrep {
    let now = snapshot.taken_at;
    let title_tokens = significant_tokens(&event.title);

    let related_projects: Vec<&Project> = snapshot
        .projects
        .iter()
        .filter(|project| {
            project.archived_at.is_none()
                && (shares_token(&title_tokens, &significant_tokens(&project.name))
                    || project.members.iter().any(|m| event.attendees.contains(m)))
        })
        .collect();
    let project_ids: Vec<ProjectId> = related_projects.iter().map(|p| p.id.clone()).collect();

    let related_tasks: Vec<&Task> = snapshot
        .tasks
        .iter()
        .filter(|task| {
            is_active_task(task)
                && (task
                    .project_id
                    .as_ref()
                    .is_some_and(|pid| project_ids.contains(pid))
                    || shares_token(&title_tokens, &significant_tokens(&task.title)))
        })
        .collect();
    let task_ids: Vec<TaskId> = related_tasks.iter().map(|t| t.id.clone()).collect();

    let open_agreements: Vec<&Agreement> = snapshot
        .agreements
        .iter()
        .filter(|agreement| {
            agreement.status == AgreementStatus::Open
                && (agreement.source_event_id.as_ref() == Some(&event.id)
                    || agreement.linked_task_ids.iter().any(|tid| task_ids.contains(tid)))
        })
        .collect();

    let mut questions = Vec::new();
    for task in &related_tasks {
        if task.due_at.is_some_and(|due| due < now) {
            questions.push(format!("Задача «{}» просрочена — что блокирует выполнение?", task.title));
        }
    }
    for agreement in &open_agreements {
        questions.push(format!("Исполнение договорённости «{}» — что сделано?", agreement.title));
    }
    for project in &related_projects {
        if project.due_at.is_some_and(|due| due > now) {
            questions.push(format!("Готовность проекта «{}» к сроку — что требуется сделать?", project.name));
        }
    }
    if questions.is_empty() {
        questions.push("Уточнить ожидаемый результат встречи и зафиксировать договорённости.".to_string());
    }

    let mut materials = Vec::new();
    for project in &related_projects {
        for artifact in &project.artifact_ids {
            if !materials.contains(artifact) {
                materials.push(artifact.clone());
            }
        }
    }

    MeetingPrep {
        event_id: event.id.clone(),
        title: event.title.clone(),
        related_project_ids: project_ids,
        related_task_ids: task_ids,
        open_agreement_ids: open_agreements.iter().map(|a| a.id.clone()).collect(),
        questions,
        materials,
    }
}

#[cfg(test)]
mod tests {
    use chrono::TimeZone;

    use protocol::ids::{AgentId, AgentTaskId, ApprovalId, GoalId, MandateId, TimeBlockId, WorkspaceId};
    use protocol::{
        HITLRequest, MandateLimits, MandateScope, RiskLevel,
    };

    use super::*;

    fn at(day: u32, hour: u32, minute: u32) -> DateTime<Utc> {
        Utc.with_ymd_and_hms(2026, 1, day, hour, minute, 0).unwrap()
    }

    fn snapshot() -> CommitmentSnapshot {
        CommitmentSnapshot {
            taken_at: at(5, 9, 0),
            ..Default::default()
        }
    }

    fn task(id: &str, title: &str) -> Task {
        Task {
            id: TaskId::new(id),
            title: title.into(),
            description: None,
            status: TaskStatus::Planned,
            priority: Priority::Normal,
            due_at: None,
            scheduled_at: None,
            estimate_minutes: None,
            assignee: None,
            project_id: None,
            workspace_ids: vec![],
            delegated_agent_id: None,
            delegated_agent_task_id: None,
            recurrence: None,
            source: None,
            created_at: at(1, 9, 0),
            updated_at: at(5, 9, 0),
            completed_at: None,
        }
    }

    fn event(id: &str, title: &str, start: DateTime<Utc>, end: DateTime<Utc>) -> CalendarEvent {
        CalendarEvent {
            id: CalendarEventId::new(id),
            title: title.into(),
            description: None,
            start,
            end,
            all_day: false,
            calendar_id: "work".into(),
            attendees: vec![],
            location: None,
            meeting_url: None,
            source: None,
            recurring: false,
        }
    }

    fn block(id: &str, title: &str, start: DateTime<Utc>, end: DateTime<Utc>) -> TimeBlock {
        TimeBlock {
            id: TimeBlockId::new(id),
            title: title.into(),
            start,
            end,
            task_id: None,
            calendar_id: None,
            recurrence: None,
            focus: false,
        }
    }

    fn agreement(id: &str, title: &str) -> Agreement {
        Agreement {
            id: id.into(),
            title: title.into(),
            owner: None,
            due_at: None,
            source_event_id: None,
            status: AgreementStatus::Open,
            linked_task_ids: vec![],
            created_at: at(1, 9, 0),
        }
    }

    fn agent_task(id: &str, title: &str) -> AgentTask {
        AgentTask {
            id: AgentTaskId::new(id),
            agent_id: AgentId::new("agent-1"),
            saga_id: None,
            source_task_id: None,
            workspace_id: None,
            title: title.into(),
            status: AgentStatus::Running,
            stage: None,
            expected_result: None,
            blocked_reason: None,
            progress: None,
            budget_used: None,
            artifact_ids: vec![],
            created_at: at(1, 9, 0),
            updated_at: at(5, 8, 0),
            completed_at: None,
        }
    }

    fn approval(id: &str, created_at: DateTime<Utc>) -> HITLRequestWithContext {
        HITLRequestWithContext {
            request: HITLRequest {
                id: ApprovalId::new(id),
                requester: "agent".into(),
                reason: "нужно решение".into(),
                effect_summary: "изменение плана".into(),
                affected_resources: vec![],
                risks: vec![],
                reviewer_summaries: vec![],
                on_reject: None,
                grants_permission: None,
                risk: RiskLevel::R2,
                tool_request_id: None,
                policy_decision_id: None,
                created_at,
                deadline: None,
                critical: false,
            },
            state: HITLRequestState::Pending,
            policy_decision: None,
        }
    }

    fn goal(id: &str, title: &str, status: GoalStatus) -> Goal {
        Goal {
            id: GoalId::new(id),
            workspace_id: WorkspaceId::new("ws-1"),
            title: title.into(),
            description: None,
            status,
            owner_id: None,
            priority: None,
            parent_goal_id: None,
            saga_id: None,
            progress_kind: None,
            due_at: None,
            progress: None,
            criteria: Vec::new(),
            created_at: None,
            task_ids: Vec::new(),
            updated_at: at(5, 9, 0),
        }
    }

    fn mandate(ops: Option<Vec<&str>>) -> Mandate {
        Mandate {
            id: MandateId::new("mandate-1"),
            scope: MandateScope::Agent { agent_id: AgentId::new("agent-1") },
            limits: MandateLimits {
                allowed_operations: ops.map(|list| list.iter().map(|s| s.to_string()).collect()),
                ..Default::default()
            },
            issued_at: at(1, 9, 0),
            expires_at: None,
            issued_by: "user".into(),
            parent_mandate_id: None,
            revoked: false,
        }
    }

    // --- Детекторы проблем (§14.2) -----------------------------------------

    #[test]
    fn overload_detected_when_obligations_exceed_workday() {
        let mut snap = snapshot();
        snap.calendar_events.push(event("e1", "Планёрка", at(5, 9, 0), at(5, 13, 0)));
        snap.time_blocks.push(block("b1", "Фокус", at(5, 13, 0), at(5, 17, 0)));
        let mut t = task("t1", "Отчёт");
        t.due_at = Some(at(5, 18, 0));
        t.estimate_minutes = Some(120);
        snap.tasks.push(t);

        let problems = detect_overload(&snap);
        assert_eq!(problems.len(), 1);
        assert_eq!(problems[0].kind, ProblemKind::Overload);
        assert_eq!(problems[0].severity, Severity::High);
        assert!(problems[0].target_ids.contains(&"e1".to_string()));
        assert!(problems[0].target_ids.contains(&"t1".to_string()));
    }

    #[test]
    fn overload_severity_critical_above_one_and_half_budget() {
        let mut snap = snapshot();
        snap.calendar_events.push(event("e1", "Марафон", at(5, 9, 0), at(5, 17, 0)));
        snap.time_blocks.push(block("b1", "Дожим", at(5, 17, 0), at(5, 21, 30)));

        let problems = detect_overload(&snap);
        assert_eq!(problems[0].severity, Severity::Critical);
        let recommendation = recommend(&problems[0], &snap);
        assert_eq!(recommendation.kind, RecommendationKind::ReduceCommitments);
    }

    #[test]
    fn no_overload_within_budget() {
        let mut snap = snapshot();
        snap.calendar_events.push(event("e1", "Планёрка", at(5, 10, 0), at(5, 11, 0)));
        assert!(detect_overload(&snap).is_empty());
    }

    #[test]
    fn schedule_conflict_with_external_attendee_is_high() {
        let mut snap = snapshot();
        let mut meeting = event("e1", "Совещание", at(5, 10, 0), at(5, 11, 0));
        meeting.attendees = vec![PersonId::new("p2")];
        snap.calendar_events.push(meeting);
        snap.time_blocks.push(block("b1", "Работа", at(5, 10, 30), at(5, 11, 30)));

        let problems = detect_schedule_conflicts(&snap);
        assert_eq!(problems.len(), 1);
        assert_eq!(problems[0].kind, ProblemKind::ScheduleConflict);
        assert_eq!(problems[0].severity, Severity::High);
        assert_eq!(problems[0].target_ids, vec!["e1".to_string(), "b1".to_string()]);
    }

    #[test]
    fn schedule_conflict_between_own_blocks_is_medium() {
        let mut snap = snapshot();
        snap.time_blocks.push(block("b1", "Работа", at(5, 10, 0), at(5, 11, 0)));
        snap.time_blocks.push(block("b2", "Разбор", at(5, 10, 30), at(5, 11, 30)));

        let problems = detect_schedule_conflicts(&snap);
        assert_eq!(problems.len(), 1);
        assert_eq!(problems[0].severity, Severity::Medium);
    }

    #[test]
    fn forgotten_obligation_not_touched_for_two_weeks() {
        let mut snap = snapshot();
        let mut stale = task("t1", "Старый долг");
        stale.updated_at = at(5, 9, 0) - Duration::days(20);
        snap.tasks.push(stale);
        snap.tasks.push(task("t2", "Свежая задача"));

        let problems = detect_forgotten_obligations(&snap);
        assert_eq!(problems.len(), 1);
        assert_eq!(problems[0].kind, ProblemKind::ForgottenObligation);
        assert_eq!(problems[0].target_ids, vec!["t1".to_string()]);
    }

    #[test]
    fn deadlines_approaching_and_overdue() {
        let mut snap = snapshot();
        let mut overdue = task("t1", "Просрочено");
        overdue.due_at = Some(at(4, 9, 0));
        let mut soon = task("t2", "Скоро");
        soon.due_at = Some(at(5, 12, 0));
        snap.tasks.push(overdue);
        snap.tasks.push(soon);
        snap.projects.push(Project {
            id: ProjectId::new("proj-1"),
            name: "Альфа".into(),
            description: None,
            outcome: None,
            task_ids: vec![],
            members: vec![],
            workspace_ids: vec![],
            agent_ids: vec![],
            due_at: Some(at(8, 9, 0)),
            artifact_ids: vec![],
            created_at: at(1, 9, 0),
            updated_at: at(5, 9, 0),
            archived_at: None,
        });

        let problems = detect_deadlines(&snap);
        let overdue_problem = problems.iter().find(|p| p.target_ids == vec!["t1".to_string()]).unwrap();
        assert_eq!(overdue_problem.severity, Severity::Critical);
        let soon_problem = problems.iter().find(|p| p.target_ids == vec!["t2".to_string()]).unwrap();
        assert_eq!(soon_problem.severity, Severity::High);
        let project_problem = problems.iter().find(|p| p.target_ids == vec!["proj-1".to_string()]).unwrap();
        assert_eq!(project_problem.severity, Severity::Medium);
    }

    #[test]
    fn stalled_tasks_and_blocked_agent() {
        let mut snap = snapshot();
        let mut in_progress = task("t1", "В работе");
        in_progress.status = TaskStatus::InProgress;
        in_progress.updated_at = at(5, 9, 0) - Duration::days(5);
        let mut blocked = task("t2", "Заблокирована");
        blocked.status = TaskStatus::Blocked;
        blocked.updated_at = at(5, 9, 0) - Duration::days(5);
        snap.tasks.push(in_progress);
        snap.tasks.push(blocked);
        let mut delegated = agent_task("at-1", "Сбор данных");
        delegated.blocked_reason = Some("нет доступа".into());
        snap.agent_tasks.push(delegated);

        let problems = detect_stalled(&snap);
        assert_eq!(problems.len(), 3);
        let in_progress_problem = problems.iter().find(|p| p.target_ids == vec!["t1".to_string()]).unwrap();
        assert_eq!(in_progress_problem.severity, Severity::Medium);
        let blocked_problem = problems.iter().find(|p| p.target_ids == vec!["t2".to_string()]).unwrap();
        assert_eq!(blocked_problem.severity, Severity::High);
        let agent_problem = problems.iter().find(|p| p.target_ids == vec!["at-1".to_string()]).unwrap();
        assert_eq!(agent_problem.detail, "нет доступа");
    }

    #[test]
    fn unkept_agreements_detected() {
        let mut snap = snapshot();
        let mut overdue = agreement("agr-1", "Отправить протокол");
        overdue.due_at = Some(at(4, 9, 0));
        let mut due_soon = agreement("agr-2", "Согласовать бюджет");
        due_soon.due_at = Some(at(5, 12, 0));
        let mut done = agreement("agr-3", "Закрытая договорённость");
        done.status = AgreementStatus::Done;
        done.due_at = Some(at(4, 9, 0));
        snap.agreements.push(overdue);
        snap.agreements.push(due_soon);
        snap.agreements.push(done);

        let problems = detect_unkept_agreements(&snap);
        assert_eq!(problems.len(), 2);
        let overdue_problem = problems.iter().find(|p| p.target_ids == vec!["agr-1".to_string()]).unwrap();
        assert_eq!(overdue_problem.severity, Severity::High);
        let soon_problem = problems.iter().find(|p| p.target_ids == vec!["agr-2".to_string()]).unwrap();
        assert_eq!(soon_problem.severity, Severity::Medium);
    }

    #[test]
    fn priority_mismatch_detected() {
        let mut snap = snapshot();
        let mut low = task("t1", "Важное, но тихое");
        low.priority = Priority::Low;
        low.due_at = Some(at(6, 9, 0));
        let mut claimed = task("t2", "Громкое заявление");
        claimed.priority = Priority::Critical;
        claimed.updated_at = at(5, 9, 0) - Duration::days(6);
        snap.tasks.push(low);
        snap.tasks.push(claimed);

        let problems = detect_priority_mismatch(&snap);
        assert_eq!(problems.len(), 2);
        let low_problem = problems.iter().find(|p| p.target_ids == vec!["t1".to_string()]).unwrap();
        assert_eq!(low_problem.severity, Severity::Medium);
        let claimed_problem = problems.iter().find(|p| p.target_ids == vec!["t2".to_string()]).unwrap();
        assert_eq!(claimed_problem.severity, Severity::Low);
    }

    #[test]
    fn team_blockers_detected() {
        let mut snap = snapshot();
        let mut blocked = task("t1", "Командная блокировка");
        blocked.status = TaskStatus::Blocked;
        blocked.workspace_ids = vec![WorkspaceId::new("ws-1")];
        let mut overdue = task("t2", "Командное обязательство");
        overdue.workspace_ids = vec![WorkspaceId::new("ws-1")];
        overdue.due_at = Some(at(4, 9, 0));
        snap.tasks.push(blocked);
        snap.tasks.push(overdue);
        snap.goals.push(goal("g1", "Запуск", GoalStatus::AtRisk));
        snap.goals.push(goal("g2", "Сдача", GoalStatus::Missed));
        snap.pending_approvals.push(approval("ap-1", at(3, 9, 0)));

        let problems = detect_team_blockers(&snap);
        assert_eq!(problems.len(), 5);
        assert!(problems.iter().any(|p| p.severity == Severity::High && p.summary.contains("заблокирована")));
        assert!(problems.iter().any(|p| p.summary.contains("под угрозой")));
        assert!(problems.iter().any(|p| p.summary.contains("сорвана")));
        assert!(problems.iter().any(|p| p.summary.contains("ждёт решения")));
    }

    #[test]
    fn delegation_candidates_detected() {
        let mut snap = snapshot();
        let mut routine = task("t1", "Рутина");
        routine.estimate_minutes = Some(90);
        let mut critical = task("t2", "Срочное");
        critical.priority = Priority::Critical;
        critical.estimate_minutes = Some(90);
        let mut delegated = task("t3", "Уже делегировано");
        delegated.estimate_minutes = Some(90);
        delegated.delegated_agent_id = Some(AgentId::new("agent-1"));
        snap.tasks.push(routine);
        snap.tasks.push(critical);
        snap.tasks.push(delegated);

        let problems = detect_delegation_candidates(&snap);
        assert_eq!(problems.len(), 1);
        assert_eq!(problems[0].target_ids, vec!["t1".to_string()]);
    }

    // --- Ранжирование и ненавязчивость (§14.5) -----------------------------

    fn problem(kind: ProblemKind, severity: Severity, targets: &[&str]) -> Problem {
        Problem {
            kind,
            severity,
            summary: "проблема".into(),
            detail: "обоснование".into(),
            target_ids: targets.iter().map(|t| t.to_string()).collect(),
            due_at: None,
        }
    }

    #[test]
    fn rank_problems_orders_by_severity_then_due() {
        let mut low = problem(ProblemKind::StalledTask, Severity::Low, &["t1"]);
        low.due_at = Some(at(6, 9, 0));
        let mut high_late = problem(ProblemKind::ApproachingDeadline, Severity::High, &["t2"]);
        high_late.due_at = Some(at(7, 9, 0));
        let mut high_early = problem(ProblemKind::ApproachingDeadline, Severity::High, &["t3"]);
        high_early.due_at = Some(at(5, 12, 0));
        let no_due = problem(ProblemKind::TeamBlocker, Severity::High, &["t4"]);

        let ranked = rank_problems(vec![low, high_late, no_due, high_early]);
        assert_eq!(ranked[0].target_ids, vec!["t3".to_string()]);
        assert_eq!(ranked[1].target_ids, vec!["t2".to_string()]);
        assert_eq!(ranked[2].target_ids, vec!["t4".to_string()]);
        assert_eq!(ranked[3].target_ids, vec!["t1".to_string()]);
    }

    #[test]
    fn select_interventions_suppresses_snoozes_and_limits_frequency() {
        let now = at(5, 9, 0);
        let policy = IntrusivenessPolicy::default();
        let p1 = problem(ProblemKind::Overload, Severity::High, &["t1"]);
        let p2 = problem(ProblemKind::StalledTask, Severity::Medium, &["t2"]);
        let p3 = problem(ProblemKind::DelegationCandidate, Severity::Low, &["t3"]);

        let history = vec![
            InterventionRecord { fingerprint: p1.fingerprint(), choice: UserChoice::Suppress, at: at(4, 9, 0) },
            InterventionRecord { fingerprint: p2.fingerprint(), choice: UserChoice::Snooze, at: at(5, 8, 0) },
            InterventionRecord { fingerprint: p3.fingerprint(), choice: UserChoice::Accept, at: at(4, 9, 0) },
        ];
        let selected = select_interventions(vec![p1.clone(), p2.clone(), p3.clone()], &history, now, &policy);
        assert!(selected.is_empty());
    }

    #[test]
    fn select_interventions_reappears_after_snooze_expires() {
        let now = at(5, 9, 0);
        let policy = IntrusivenessPolicy::default();
        let p1 = problem(ProblemKind::Overload, Severity::High, &["t1"]);
        let history = vec![InterventionRecord {
            fingerprint: p1.fingerprint(),
            choice: UserChoice::Snooze,
            at: at(4, 9, 0),
        }];
        let selected = select_interventions(vec![p1], &history, now, &policy);
        assert_eq!(selected.len(), 1);

        let dismissed = vec![InterventionRecord {
            fingerprint: selected[0].fingerprint(),
            choice: UserChoice::Dismiss,
            at: at(5, 8, 0),
        }];
        assert!(select_interventions(vec![selected[0].clone()], &dismissed, now, &policy).is_empty());
    }

    #[test]
    fn select_interventions_limits_per_day_and_deduplicates() {
        let now = at(5, 9, 0);
        let policy = IntrusivenessPolicy { max_interventions_per_day: 1, ..Default::default() };
        let p1 = problem(ProblemKind::Overload, Severity::High, &["t1"]);
        let p1_dup = problem(ProblemKind::Overload, Severity::High, &["t1"]);
        let p2 = problem(ProblemKind::StalledTask, Severity::Medium, &["t2"]);

        let selected = select_interventions(vec![p1.clone(), p1_dup, p2], &[], now, &policy);
        assert_eq!(selected.len(), 1);
        assert_eq!(selected[0].fingerprint(), p1.fingerprint());

        let history = vec![InterventionRecord {
            fingerprint: p1.fingerprint(),
            choice: UserChoice::Dismiss,
            at: at(5, 8, 0),
        }];
        let exhausted = IntrusivenessPolicy { max_interventions_per_day: 2, ..Default::default() };
        assert!(select_interventions(vec![p1], &history, now, &exhausted).is_empty());
    }

    #[test]
    fn analyze_builds_aligned_report() {
        let mut snap = snapshot();
        let mut t = task("t1", "Скоро сдать");
        t.priority = Priority::High;
        t.due_at = Some(at(5, 12, 0));
        snap.tasks.push(t);

        let report = analyze(&snap, &[], &IntrusivenessPolicy::default());
        assert_eq!(report.problems.len(), 1);
        assert_eq!(report.recommendations.len(), 1);
        assert_eq!(report.suggestions.len(), 1);
        assert_eq!(report.suggestions[0].target_ids, vec!["t1".to_string()]);
        assert_eq!(report.suggestions[0].kind, "reserve_time");
    }

    // --- Рекомендации (§14.3) ---------------------------------------------

    #[test]
    fn meeting_conflict_recommendation_requires_authority() {
        let mut snap = snapshot();
        let mut meeting = event("e1", "Встреча", at(5, 10, 0), at(5, 11, 0));
        meeting.attendees = vec![PersonId::new("p2")];
        snap.calendar_events.push(meeting);
        snap.time_blocks.push(block("b1", "Работа", at(5, 10, 30), at(5, 11, 30)));

        let problems = detect_schedule_conflicts(&snap);
        let recommendation = recommend(&problems[0], &snap);
        assert_eq!(recommendation.kind, RecommendationKind::MoveTask);
        assert!(recommendation.requires_authority);
        assert_eq!(recommendation.autonomy_action(), AutonomyAction::RescheduleMeeting);
    }

    #[test]
    fn own_task_recommendations_do_not_require_authority() {
        let mut snap = snapshot();
        let mut t = task("t1", "Своя задача");
        t.due_at = Some(at(5, 12, 0));
        snap.tasks.push(t);

        let problems = detect_deadlines(&snap);
        let recommendation = recommend(&problems[0], &snap);
        assert_eq!(recommendation.kind, RecommendationKind::ReserveTime);
        assert!(!recommendation.requires_authority);

        let suggestion = recommendation.to_planning_suggestion();
        assert!(suggestion.id.starts_with("personal:"));
        assert_eq!(suggestion.kind, "reserve_time");
        assert_eq!(suggestion.target_ids, vec!["t1".to_string()]);
        assert!(!suggestion.requires_authority);
        assert!(suggestion.rationale.is_some());
    }

    #[test]
    fn foreign_task_priority_change_requires_authority() {
        let mut snap = snapshot();
        snap.person = Some(Person {
            id: PersonId::new("p1"),
            display_name: "Я".into(),
            email: None,
            avatar_url: None,
            availability: Default::default(),
        });
        let mut t = task("t1", "Чужая задача");
        t.assignee = Some(PersonId::new("p2"));
        t.due_at = Some(at(5, 12, 0));
        snap.tasks.push(t);

        let problems = detect_priority_mismatch(&snap);
        let recommendation = recommend(&problems[0], &snap);
        assert_eq!(recommendation.kind, RecommendationKind::ChangePriority);
        assert!(recommendation.requires_authority);
        assert_eq!(recommendation.autonomy_action(), AutonomyAction::ChangeOwnPriority);
    }

    #[test]
    fn delegation_candidate_recommends_delegation() {
        let mut snap = snapshot();
        let mut t = task("t1", "Рутина");
        t.estimate_minutes = Some(60);
        snap.tasks.push(t);

        let problems = detect_delegation_candidates(&snap);
        let recommendation = recommend(&problems[0], &snap);
        assert_eq!(recommendation.kind, RecommendationKind::DelegateToAgent);
        assert!(!recommendation.requires_authority);
    }

    // --- Уровни автономии (§14.4) -----------------------------------------

    #[test]
    fn advisory_is_analysis_only_for_all_actions() {
        let now = at(5, 9, 0);
        let actions = [
            AutonomyAction::ReplanDay,
            AutonomyAction::RescheduleOwnTask,
            AutonomyAction::ReserveTime,
            AutonomyAction::ChangeOwnPriority,
            AutonomyAction::DelegateTask,
            AutonomyAction::ReduceCommitments,
            AutonomyAction::AskColleagueHelp,
            AutonomyAction::RescheduleMeeting,
            AutonomyAction::CancelMeeting,
            AutonomyAction::ChangeOthersCommitment,
            AutonomyAction::LegalDecision,
        ];
        for action in actions {
            assert_eq!(
                evaluate_autonomy(action, AutonomyLevel::Advisory, None, now),
                Clearance::AnalysisOnly,
            );
        }
    }

    #[test]
    fn assisted_performs_low_risk_only_after_confirmation() {
        let now = at(5, 9, 0);
        assert_eq!(
            evaluate_autonomy(AutonomyAction::ReserveTime, AutonomyLevel::Assisted, None, now),
            Clearance::RequiresConfirmation,
        );
    }

    #[test]
    fn scoped_autonomy_auto_only_within_mandate() {
        let now = at(5, 9, 0);
        let full = mandate(None);
        let narrow = mandate(Some(vec!["reserve_time"]));

        assert_eq!(
            evaluate_autonomy(AutonomyAction::ReserveTime, AutonomyLevel::ScopedAutonomy, Some(&full), now),
            Clearance::AutoAllowed,
        );
        assert!(is_auto_allowed(
            AutonomyAction::ReserveTime,
            AutonomyLevel::ScopedAutonomy,
            Some(&narrow),
            now,
        ));
        assert_eq!(
            evaluate_autonomy(AutonomyAction::ChangeOwnPriority, AutonomyLevel::ScopedAutonomy, Some(&narrow), now),
            Clearance::RequiresConfirmation,
        );
        assert_eq!(
            evaluate_autonomy(AutonomyAction::ReserveTime, AutonomyLevel::ScopedAutonomy, None, now),
            Clearance::RequiresConfirmation,
        );
    }

    #[test]
    fn mandate_limits_block_auto_execution() {
        let now = at(5, 9, 0);
        let human_required = Mandate {
            limits: MandateLimits {
                human_required: Some(vec!["reserve_time".into()]),
                ..Default::default()
            },
            ..mandate(None)
        };
        assert!(!mandate_permits(&human_required, now, AutonomyAction::ReserveTime));
        assert_eq!(
            evaluate_autonomy(AutonomyAction::ReserveTime, AutonomyLevel::ScopedAutonomy, Some(&human_required), now),
            Clearance::RequiresConfirmation,
        );

        let expired = Mandate { expires_at: Some(at(4, 9, 0)), ..mandate(None) };
        assert!(!mandate_permits(&expired, now, AutonomyAction::ReserveTime));
    }

    #[test]
    fn cancel_meeting_is_never_auto_at_any_level() {
        let now = at(5, 9, 0);
        let full = mandate(None);
        let levels = [AutonomyLevel::Advisory, AutonomyLevel::Assisted, AutonomyLevel::ScopedAutonomy];
        let forbidden = [
            AutonomyAction::CancelMeeting,
            AutonomyAction::ChangeOthersCommitment,
            AutonomyAction::LegalDecision,
        ];
        for action in forbidden {
            assert!(is_forbidden_auto(action));
            for level in levels {
                assert_ne!(
                    evaluate_autonomy(action, level, Some(&full), now),
                    Clearance::AutoAllowed,
                    "{:?} must never be auto at {:?}",
                    action,
                    level,
                );
                assert!(!is_auto_allowed(action, level, Some(&full), now));
            }
        }
    }

    #[test]
    fn affects_others_always_requires_confirmation() {
        let now = at(5, 9, 0);
        let full = mandate(None);
        for action in [AutonomyAction::AskColleagueHelp, AutonomyAction::RescheduleMeeting] {
            assert_eq!(
                evaluate_autonomy(action, AutonomyLevel::ScopedAutonomy, Some(&full), now),
                Clearance::RequiresConfirmation,
            );
        }
    }

    // --- Calendar Intelligence (§4.6) -------------------------------------

    fn outcome(notes: &str) -> MeetingOutcome {
        MeetingOutcome {
            event_id: CalendarEventId::new("e1"),
            occurred_at: at(5, 12, 0),
            notes: notes.into(),
        }
    }

    #[test]
    fn extract_agreements_from_meeting_notes() {
        let notes = "\
Договорились: подготовить отчёт @anna до 2026-01-10
- [ ] Согласовать бюджет
- [x] Отправить протокол
просто заметка
Action: обновить дорожную карту
Договорились: подготовить отчёт @anna до 2026-01-10";

        let agreements = extract_agreements(&outcome(notes));
        assert_eq!(agreements.len(), 4);
        assert_eq!(agreements[0].title, "подготовить отчёт @anna до 2026-01-10");
        assert_eq!(agreements[0].owner, Some(PersonId::new("anna")));
        assert_eq!(agreements[0].due_at, Some(at(10, 0, 0)));
        assert_eq!(agreements[0].status, AgreementStatus::Open);
        assert_eq!(agreements[1].title, "Согласовать бюджет");
        assert_eq!(agreements[2].status, AgreementStatus::Done);
        assert_eq!(agreements[3].title, "обновить дорожную карту");
    }

    #[test]
    fn link_agreements_matches_existing_tasks() {
        let mut exact = task("t1", "Подготовить отчёт по продажам");
        exact.priority = Priority::Normal;
        let keywords = task("t2", "бюджет проекта клиента");
        let tasks = vec![exact, keywords];

        let agreements = vec![
            agreement("agr-1", "Подготовить отчёт по продажам"),
            agreement("agr-2", "согласовать бюджет проекта"),
            agreement("agr-3", "выпустить пресс-релиз"),
        ];

        let links = link_agreements(&agreements, &tasks);
        assert_eq!(links.len(), 2);
        assert_eq!(links[0].task_id, TaskId::new("t1"));
        assert_eq!(links[0].match_kind, MatchKind::Title);
        assert_eq!(links[1].task_id, TaskId::new("t2"));
        assert_eq!(links[1].match_kind, MatchKind::Keywords);
    }

    #[test]
    fn extract_and_link_avoids_duplicates() {
        let tasks = vec![task("t1", "Подготовить отчёт")];
        let mut known = agreement("agr-old", "Подготовить отчёт");
        known.status = AgreementStatus::Open;

        let linked = extract_and_link(
            &outcome("Договорились: Подготовить отчёт\nЗадача: написать письмо"),
            &tasks,
            std::slice::from_ref(&known),
        );
        assert_eq!(linked.len(), 1);
        assert_eq!(linked[0].agreement.title, "написать письмо");
        assert_eq!(linked[0].linked_task, None);
    }

    #[test]
    fn prepare_meeting_collects_context_questions_and_materials() {
        let mut snap = snapshot();
        let mut meeting = event("e1", "Синк по проекту Альфа", at(5, 14, 0), at(5, 15, 0));
        meeting.attendees = vec![PersonId::new("p2")];
        snap.calendar_events.push(meeting.clone());

        snap.projects.push(Project {
            id: ProjectId::new("proj-1"),
            name: "Альфа".into(),
            description: None,
            outcome: None,
            task_ids: vec![],
            members: vec![PersonId::new("p2")],
            workspace_ids: vec![],
            agent_ids: vec![],
            due_at: Some(at(10, 9, 0)),
            artifact_ids: vec![ArtifactId::new("art-1")],
            created_at: at(1, 9, 0),
            updated_at: at(5, 9, 0),
            archived_at: None,
        });
        let mut t = task("t1", "Подготовить слайды");
        t.project_id = Some(ProjectId::new("proj-1"));
        t.due_at = Some(at(4, 9, 0));
        snap.tasks.push(t);
        let mut open = agreement("agr-1", "Согласовать смету");
        open.source_event_id = Some(CalendarEventId::new("e1"));
        snap.agreements.push(open);

        let prep = prepare_meeting(&meeting, &snap);
        assert_eq!(prep.related_project_ids, vec![ProjectId::new("proj-1")]);
        assert_eq!(prep.related_task_ids, vec![TaskId::new("t1")]);
        assert_eq!(prep.open_agreement_ids, vec!["agr-1".to_string()]);
        assert_eq!(prep.materials, vec![ArtifactId::new("art-1")]);
        assert!(prep.questions.iter().any(|q| q.contains("просрочена")));
        assert!(prep.questions.iter().any(|q| q.contains("договорённости")));
        assert!(prep.questions.iter().any(|q| q.contains("Готовность проекта")));

        let unrelated = event("e2", "Личная встреча", at(5, 18, 0), at(5, 19, 0));
        let empty_prep = prepare_meeting(&unrelated, &snap);
        assert!(empty_prep.related_project_ids.is_empty());
        assert_eq!(
            empty_prep.questions,
            vec!["Уточнить ожидаемый результат встречи и зафиксировать договорённости.".to_string()],
        );
    }
}
