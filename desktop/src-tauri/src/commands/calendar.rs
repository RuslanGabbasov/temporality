//! Команды календаря и time blocking (S3, §4).
//!
//! Временной блок — выделение времени под существующее обязательство, а не задача (§4.4).
//! Server-first: `POST/PATCH /v1/desktop/time-blocks`, `GET /v1/desktop/calendar/*`;
//! при недоступном сервере блоки живут в локальном хранилище сессии, изменения
//! уходят в offline-очередь (§16.3). События календаря читаются из снимка сервера.

use std::collections::HashSet;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Mutex;

/// Счётчик локальных (сессионных) блоков — источник уникальных id `tb-N`.
static LOCAL_BLOCK_SEQ: AtomicUsize = AtomicUsize::new(0);

use chrono::{DateTime, Duration, NaiveDate, Utc};
use desktop_core::serverapi::ServerApiError;
use protocol::api::CreateTimeBlockCommand;
use protocol::entities::calendar::{CalendarConflict, PlanningSuggestion};
use protocol::ids::TimeBlockId;
use protocol::{CalendarEvent, TimeBlock};
use serde_json::json;
use tauri::State;

use crate::commands::server;
use crate::state::AppState;

/// Блоки, созданные в этой сессии приложения (in-memory, без персистентности).
static TIME_BLOCKS: Mutex<Vec<TimeBlock>> = Mutex::new(Vec::new());

/// Предложения планирования, полученные в этой сессии.
static PLANNING_SUGGESTIONS: Mutex<Vec<PlanningSuggestion>> = Mutex::new(Vec::new());

fn lock_blocks() -> std::sync::MutexGuard<'static, Vec<TimeBlock>> {
    // Отравление мьютекса не должно ронять команды: состояние блоков восстановимо.
    TIME_BLOCKS.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

fn lock_suggestions() -> std::sync::MutexGuard<'static, Vec<PlanningSuggestion>> {
    PLANNING_SUGGESTIONS.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// События календаря, пересекающие окно [from, to]: живой запрос к серверу
/// (снимок — фолбэк без сети), иначе экран остаётся пустым до WS-события.
#[tauri::command(rename_all = "snake_case")]
pub async fn list_calendar_events(
    state: State<'_, AppState>,
    from: String,
    to: String,
) -> Result<Vec<CalendarEvent>, String> {
    let mut events = if let Some(api) = server::api(&state) {
        match api.fetch_state().await {
            Ok(snapshot) => snapshot.calendar_events,
            Err(error) => {
                if error.is_recoverable() {
                    server::mark_unavailable(&state, &error);
                }
                state.core.state_sync.snapshot().calendar_events
            }
        }
    } else {
        state.core.state_sync.snapshot().calendar_events
    };
    let (Ok(from), Ok(to)) = (parse_instant(&from), parse_instant(&to)) else {
        return Ok(events);
    };
    events.retain(|event| event.start < to && event.end > from);
    Ok(events)
}

/// Конфликты дня: `GET /v1/desktop/calendar/conflicts?date=` (fallback — без конфликтов).
#[tauri::command(rename_all = "snake_case")]
pub async fn list_calendar_conflicts(state: State<'_, AppState>, day: String) -> Result<Vec<CalendarConflict>, String> {
    if let Some(api) = server::api(&state) {
        match api.calendar_conflicts(&day).await {
            Ok(conflicts) => return Ok(conflicts),
            Err(error) if error.is_recoverable() => server::mark_unavailable(&state, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    Ok(vec![])
}

/// Предложения планирования: `GET /v1/desktop/calendar/planning-suggestions?date=`
/// (fallback — предложения, полученные в этой сессии).
#[tauri::command(rename_all = "snake_case")]
pub async fn list_planning_suggestions(
    state: State<'_, AppState>,
    day: String,
) -> Result<Vec<PlanningSuggestion>, String> {
    if let Some(api) = server::api(&state) {
        match api.planning_suggestions(&day).await {
            Ok(suggestions) => return Ok(suggestions),
            Err(error) if error.is_recoverable() => server::mark_unavailable(&state, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    Ok(lock_suggestions().clone())
}

/// Временные блоки дня: снимок сервера и блоки, созданные в этой сессии.
/// `day` — день `YYYY-MM-DD`: возвращаются блоки, пересекающие его. Локальная
/// копия, у которой на сервере уже есть близнец с тем же содержанием (реплей
/// offline-очереди присвоил новый id), скрывается — иначе после восстановления
/// связи блок задваивается.
#[tauri::command(rename_all = "snake_case")]
pub fn list_time_blocks(
    state: State<'_, AppState>,
    day: Option<String>,
) -> Result<Vec<TimeBlock>, String> {
    list_time_blocks_via(&state, day)
}

pub fn list_time_blocks_via(app: &AppState, day: Option<String>) -> Result<Vec<TimeBlock>, String> {
    let snapshot = app.core.state_sync.snapshot();
    let mut blocks = snapshot.time_blocks.clone();
    let server_content: HashSet<(String, String, String)> = snapshot
        .time_blocks
        .iter()
        .map(|block| (block.title.clone(), block.start.to_rfc3339(), block.end.to_rfc3339()))
        .collect();
    for block in lock_blocks().iter() {
        let content = (block.title.clone(), block.start.to_rfc3339(), block.end.to_rfc3339());
        if server_content.contains(&content) {
            continue;
        }
        blocks.push(block.clone());
    }
    let Some(day) = day else {
        return Ok(blocks);
    };
    let (start, end) = day_window(&day)?;
    Ok(blocks
        .into_iter()
        .filter(|block| block.start < end && block.end > start)
        .collect())
}

/// Окно дня в UTC: [00:00, 24:00) заданной календарной даты.
fn day_window(day: &str) -> Result<(DateTime<Utc>, DateTime<Utc>), String> {
    let date = NaiveDate::parse_from_str(day, "%Y-%m-%d")
        .map_err(|err| format!("некорректный день `{day}`: {err}"))?;
    let start = date
        .and_hms_opt(0, 0, 0)
        .expect("midnight is valid")
        .and_utc();
    Ok((start, start + Duration::days(1)))
}

/// Решение по предложению планирования: `accept` — принять, `dismiss` — отклонить.
/// Серверного эндпоинта в v1 нет — предложение снимается локально.
#[tauri::command(rename_all = "snake_case")]
pub async fn resolve_planning_suggestion(id: String, action: String) -> Result<(), String> {
    if action != "accept" && action != "dismiss" {
        return Err(format!("недопустимое действие предложения: {action}"));
    }
    let mut suggestions = lock_suggestions();
    let index = suggestions
        .iter()
        .position(|suggestion| suggestion.id == id)
        .ok_or_else(|| format!("предложение не найдено: {id}"))?;
    suggestions.remove(index);
    Ok(())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn create_time_block(
    state: State<'_, AppState>,
    cmd: CreateTimeBlockCommand,
) -> Result<TimeBlock, String> {
    create_time_block_via(&state, cmd).await
}

pub async fn create_time_block_via(app: &AppState, cmd: CreateTimeBlockCommand) -> Result<TimeBlock, String> {
    if let Some(api) = server::api(app) {
        match api.create_time_block(&cmd).await {
            Ok(block) => return Ok(block),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    // Сначала локальная копия: её id связывает offline-очередь
                    // с последующим удалением (отмена отложенного создания).
                    let payload = server::payload(&cmd);
                    let block = create_time_block_local(cmd).await?;
                    server::enqueue(
                        app,
                        "timeblocks.create",
                        "time_block",
                        block.id.as_str().to_string(),
                        payload,
                    );
                    return Ok(block);
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    create_time_block_local(cmd).await
}

async fn create_time_block_local(cmd: CreateTimeBlockCommand) -> Result<TimeBlock, String> {
    if cmd.end <= cmd.start {
        return Err("временной блок: конец должен быть позже начала".into());
    }
    let mut blocks = lock_blocks();
    // Сквозной счётчик процесса: id по длине списка при параллельных
    // созданиях давал коллизию (два блока с одним id).
    let seq = LOCAL_BLOCK_SEQ.fetch_add(1, Ordering::Relaxed) + 1;
    let block = TimeBlock {
        id: TimeBlockId::new(format!("tb-{seq}")),
        title: cmd.title,
        start: cmd.start,
        end: cmd.end,
        task_id: cmd.task_id,
        calendar_id: None,
        recurrence: cmd.recurrence,
        focus: cmd.focus.unwrap_or(false),
    };
    blocks.push(block.clone());
    Ok(block)
}

#[tauri::command(rename_all = "snake_case")]
pub async fn move_time_block(
    state: State<'_, AppState>,
    block_id: String,
    start: String,
    end: String,
) -> Result<TimeBlock, String> {
    move_time_block_via(&state, block_id, start, end).await
}

pub async fn move_time_block_via(
    app: &AppState,
    block_id: String,
    start: String,
    end: String,
) -> Result<TimeBlock, String> {
    if let Some(api) = server::api(app) {
        let body = json!({ "block_id": block_id, "start": start, "end": end });
        match api.update_time_block(&block_id, &body).await {
            Ok(block) => return Ok(block),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "timeblocks.update", "time_block", block_id.clone(), body);
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    move_time_block_local(block_id, start, end).await
}

async fn move_time_block_local(block_id: String, start: String, end: String) -> Result<TimeBlock, String> {
    let start = parse_instant(&start)?;
    let end = parse_instant(&end)?;
    if end <= start {
        return Err("временной блок: конец должен быть позже начала".into());
    }
    let mut blocks = lock_blocks();
    let block = blocks
        .iter_mut()
        .find(|block| block.id.as_str() == block_id)
        .ok_or_else(|| format!("временной блок не найден: {block_id}"))?;
    block.start = start;
    block.end = end;
    Ok(block.clone())
}

/// Удаление блока (серия целиком — id базового блока). Локальная сессионная
/// копия убирается сразу, её отложенные офлайн-мутации отменяются — иначе
/// реплей offline-очереди «воскресит» удалённый блок.
#[tauri::command(rename_all = "snake_case")]
pub async fn delete_time_block(state: State<'_, AppState>, block_id: String) -> Result<(), String> {
    delete_time_block_via(&state, block_id).await
}

pub async fn delete_time_block_via(app: &AppState, block_id: String) -> Result<(), String> {
    let local = {
        let mut blocks = lock_blocks();
        blocks
            .iter()
            .position(|block| block.id.as_str() == block_id)
            .map(|index| blocks.remove(index))
    };
    app.core
        .state_sync
        .cancel_mutations("time_block", &block_id);

    if let Some(api) = server::api(app) {
        match api.delete_time_block(&block_id).await {
            Ok(()) => return Ok(()),
            // На сервере блока и не было (локальное офлайн-создание).
            Err(ServerApiError::NotFound(_)) => return Ok(()),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(
                        app,
                        "timeblocks.delete",
                        "time_block",
                        block_id.clone(),
                        json!({ "block_id": block_id }),
                    );
                    return Ok(());
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    if local.is_some() {
        Ok(())
    } else {
        Err(format!("временной блок не найден: {block_id}"))
    }
}

fn parse_instant(value: &str) -> Result<DateTime<Utc>, String> {
    DateTime::parse_from_rfc3339(value)
        .map(|instant| instant.with_timezone(&Utc))
        .map_err(|err| format!("некорректный момент времени `{value}`: {err}"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::entities::task::RecurrenceRule;

    fn app_state() -> AppState {
        AppState::for_tests()
    }

    fn suggestion(id: &str) -> PlanningSuggestion {
        PlanningSuggestion {
            id: id.into(),
            kind: "time_block".into(),
            summary: "Запланировать фокус-сессию".into(),
            rationale: None,
            target_ids: vec!["task-1".into()],
            requires_authority: false,
        }
    }

    #[tokio::test]
    async fn resolve_planning_suggestion_accepts_valid_actions() {
        lock_suggestions().push(suggestion("ps-accept"));
        resolve_planning_suggestion("ps-accept".into(), "accept".into()).await.unwrap();
        assert!(!lock_suggestions().iter().any(|s| s.id == "ps-accept"));

        lock_suggestions().push(suggestion("ps-dismiss"));
        resolve_planning_suggestion("ps-dismiss".into(), "dismiss".into()).await.unwrap();
        assert!(!lock_suggestions().iter().any(|s| s.id == "ps-dismiss"));
    }

    #[tokio::test]
    async fn resolve_planning_suggestion_rejects_unknown_action_or_id() {
        assert!(resolve_planning_suggestion("ps-x".into(), "archive".into()).await.is_err());
        assert!(resolve_planning_suggestion("ps-missing".into(), "accept".into()).await.is_err());
    }

    fn block_cmd(title: &str) -> CreateTimeBlockCommand {
        let start = DateTime::parse_from_rfc3339("2026-12-07T10:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        let end = DateTime::parse_from_rfc3339("2026-12-07T11:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        CreateTimeBlockCommand {
            title: title.into(),
            start,
            end,
            task_id: None,
            focus: None,
            recurrence: None,
        }
    }

    #[tokio::test]
    async fn create_time_block_applies_focus_and_recurrence() {
        let mut command = block_cmd("Фокус-сессия");
        command.focus = Some(true);
        command.recurrence = Some(RecurrenceRule {
            frequency: "weekly".into(),
            interval: Some(1),
            by_weekday: vec!["mo".into()],
            until: None,
            occurrences: Some(4),
        });
        let block = create_time_block_via(&app_state(), command).await.unwrap();
        assert!(block.focus);
        assert_eq!(block.recurrence.expect("recurrence").frequency, "weekly");

        let plain = create_time_block_via(&app_state(), block_cmd("Обычный блок")).await.unwrap();
        assert!(!plain.focus);
        assert!(plain.recurrence.is_none());
    }

    #[tokio::test]
    async fn create_time_block_rejects_inverted_interval() {
        let mut command = block_cmd("Некорректный");
        command.end = command.start;
        assert!(create_time_block_via(&app_state(), command).await.is_err());
    }

    #[tokio::test]
    async fn move_time_block_moves_local_block() {
        let block = create_time_block_via(&app_state(), block_cmd("Перенести")).await.unwrap();
        let moved = move_time_block_via(
            &app_state(),
            block.id.as_str().to_string(),
            "2026-12-07T12:00:00Z".into(),
            "2026-12-07T13:00:00Z".into(),
        )
        .await
        .unwrap();
        assert_eq!(moved.start.to_rfc3339(), "2026-12-07T12:00:00+00:00");
    }

    fn block(id: &str, title: &str) -> TimeBlock {
        TimeBlock {
            id: TimeBlockId::new(id.to_string()),
            title: title.into(),
            start: DateTime::parse_from_rfc3339("2026-12-07T10:00:00Z")
                .unwrap()
                .with_timezone(&Utc),
            end: DateTime::parse_from_rfc3339("2026-12-07T11:00:00Z")
                .unwrap()
                .with_timezone(&Utc),
            task_id: None,
            calendar_id: None,
            recurrence: None,
            focus: false,
        }
    }

    #[test]
    fn list_time_blocks_hides_session_twin_of_server_block() {
        let state = app_state();
        state
            .core
            .state_sync
            .replace_snapshot(protocol::UserStateSnapshot {
                time_blocks: vec![block("tb-dedup-srv", "Дедуп-сервер")],
                ..Default::default()
            });
        // Локальная копия с другим id, но тем же содержанием (реплей очереди).
        lock_blocks().push(block("tb-dedup-twin", "Дедуп-сервер"));
        // Другой блок — не близнец, остаётся.
        let mut kept = block("tb-dedup-kept", "Дедуп-локальный");
        kept.start = DateTime::parse_from_rfc3339("2026-12-07T14:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        kept.end = DateTime::parse_from_rfc3339("2026-12-07T15:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        lock_blocks().push(kept);

        let listed = list_time_blocks_via(&state, None).unwrap();
        let ids: Vec<&str> = listed.iter().map(|b| b.id.as_str()).collect();
        // Глобальный TIME_BLOCKS делится с параллельными тестами — проверяем
        // состав по уникальным id, а не точное равенство списка.
        assert!(ids.contains(&"tb-dedup-srv"), "серверный блок на месте: {ids:?}");
        assert!(ids.contains(&"tb-dedup-kept"), "неблизнец локальной копии остаётся: {ids:?}");
        assert!(!ids.contains(&"tb-dedup-twin"), "близнец скрыт: {ids:?}");
    }

    #[tokio::test]
    async fn delete_time_block_removes_local_copy_and_cancels_pending_create() {
        let state = app_state();
        // AppState в тестах подхватывает реальный файл персистенции —
        // проверяем очередь относительно стартового значения.
        let before = state.core.state_sync.queued_mutations();
        let block = create_time_block_via(&state, block_cmd("Офлайн-блок")).await.unwrap();
        state
            .core
            .state_sync
            .enqueue_mutation(desktop_core::state::QueuedMutation::new(
                "time_block",
                block.id.as_str().to_string(),
                "timeblocks.create",
                serde_json::Value::Null,
            ));
        assert_eq!(state.core.state_sync.queued_mutations(), before + 1);

        delete_time_block_via(&state, block.id.as_str().to_string())
            .await
            .unwrap();

        assert!(!lock_blocks().iter().any(|b| b.id.as_str() == block.id.as_str()));
        // Отложенное создание отменено — реплей не «воскресит» блок.
        assert_eq!(state.core.state_sync.queued_mutations(), before);
    }

    #[tokio::test]
    async fn delete_time_block_reports_unknown_block() {
        assert!(delete_time_block_via(&app_state(), "tb-missing".into())
            .await
            .is_err());
    }

    #[test]
    fn day_window_parses_day_and_rejects_garbage() {
        let (start, end) = day_window("2026-12-07").unwrap();
        assert_eq!(start.to_rfc3339(), "2026-12-07T00:00:00+00:00");
        assert_eq!(end.to_rfc3339(), "2026-12-08T00:00:00+00:00");
        assert!(day_window("07.12.2026").is_err());
    }

    #[test]
    fn day_window_keeps_blocks_overlapping_the_day() {
        let (day_start, day_end) = day_window("2026-12-07").unwrap();
        let overlaps = |start: &str, end: &str| {
            let start = DateTime::parse_from_rfc3339(start).unwrap().with_timezone(&Utc);
            let end = DateTime::parse_from_rfc3339(end).unwrap().with_timezone(&Utc);
            start < day_end && end > day_start
        };
        assert!(overlaps("2026-12-06T23:30:00Z", "2026-12-07T00:30:00Z"));
        assert!(overlaps("2026-12-07T23:30:00Z", "2026-12-08T00:30:00Z"));
        assert!(!overlaps("2026-12-08T00:00:00Z", "2026-12-08T01:00:00Z"));
        assert!(!overlaps("2026-12-06T10:00:00Z", "2026-12-06T11:00:00Z"));
    }
}
