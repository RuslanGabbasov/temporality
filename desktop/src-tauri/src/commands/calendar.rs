//! Команды календаря и time blocking (S3, §4).
//!
//! Временной блок — выделение времени под существующее обязательство, а не задача (§4.4).
//! Источник истины по событиям, конфликтам и предложениям Supervisor — сервер; здесь
//! in-memory хранилище блоков и предложений, созданных/полученных в сессии, чтобы
//! команды работали до появления серверного API синхронизации
//! (UI держит отображаемое состояние в сессии).

use std::sync::Mutex;

use chrono::{DateTime, Duration, NaiveDate, Utc};
use protocol::api::CreateTimeBlockCommand;
use protocol::entities::calendar::{CalendarConflict, PlanningSuggestion};
use protocol::ids::TimeBlockId;
use protocol::{CalendarEvent, TimeBlock};
use tauri::State;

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

#[tauri::command(rename_all = "snake_case")]
pub fn list_calendar_events(from: String, to: String) -> Result<Vec<CalendarEvent>, String> {
    let _ = (from, to);
    Ok(vec![])
}

#[tauri::command(rename_all = "snake_case")]
pub fn list_calendar_conflicts(day: String) -> Result<Vec<CalendarConflict>, String> {
    let _ = day;
    Ok(vec![])
}

#[tauri::command(rename_all = "snake_case")]
pub fn list_planning_suggestions(day: String) -> Result<Vec<PlanningSuggestion>, String> {
    let _ = day;
    Ok(lock_suggestions().clone())
}

/// Временные блоки дня: снимок сервера и блоки, созданные в этой сессии.
/// `day` — день `YYYY-MM-DD`: возвращаются блоки, пересекающие его.
#[tauri::command(rename_all = "snake_case")]
pub fn list_time_blocks(
    state: State<'_, AppState>,
    day: Option<String>,
) -> Result<Vec<TimeBlock>, String> {
    let mut blocks = state.core.state_sync.snapshot().time_blocks;
    blocks.extend(lock_blocks().iter().cloned());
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
pub async fn create_time_block(cmd: CreateTimeBlockCommand) -> Result<TimeBlock, String> {
    if cmd.end <= cmd.start {
        return Err("временной блок: конец должен быть позже начала".into());
    }
    let mut blocks = lock_blocks();
    let block = TimeBlock {
        id: TimeBlockId::new(format!("tb-{}", blocks.len() + 1)),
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
pub async fn move_time_block(block_id: String, start: String, end: String) -> Result<TimeBlock, String> {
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

fn parse_instant(value: &str) -> Result<DateTime<Utc>, String> {
    DateTime::parse_from_rfc3339(value)
        .map(|instant| instant.with_timezone(&Utc))
        .map_err(|err| format!("некорректный момент времени `{value}`: {err}"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::entities::task::RecurrenceRule;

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
        let block = create_time_block(command).await.unwrap();
        assert!(block.focus);
        assert_eq!(block.recurrence.expect("recurrence").frequency, "weekly");

        let plain = create_time_block(block_cmd("Обычный блок")).await.unwrap();
        assert!(!plain.focus);
        assert!(plain.recurrence.is_none());
    }

    #[tokio::test]
    async fn create_time_block_rejects_inverted_interval() {
        let mut command = block_cmd("Некорректный");
        command.end = command.start;
        assert!(create_time_block(command).await.is_err());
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
