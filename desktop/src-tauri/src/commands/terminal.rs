//! Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2).
//!
//! «Терминалы и локальные сервисы должны быть доступны в контексте конкретной
//! рабочей сессии. Важно: не смешивать процессы разных сессий; не завершать
//! процессы при переключении; показывать фактическое состояние; позволять
//! вернуться к нужному терминалу».
//!
//! Здесь команды, которыми UI управляет настоящим PTY. Терминал принадлежит
//! сессии, а не открытому экрану: список фильтруется по `session_id`, и
//! переключение сессий ничего не закрывает.
//!
//! Это путь ЧЕЛОВЕКА, в отличие от `execute_tool_request`, которым ходит агент.
//! Политика локального исполнения тут не применяется: человек в своей оболочке
//! на своей машине не агент, и ограничивать его собственный терминал нечем и
//! незачем (§7.4 ТЗ требует не ослаблять безопасность агента — она и не
//! ослабляется, это другой вход).

use std::sync::Arc;

use localruntime::terminal::OutputSink;
use localruntime::TerminalInfo;
use tauri::{Emitter, State};

use crate::state::AppState;

/// Имя события с выводом терминала.
pub const TERMINAL_DATA_EVENT: &str = "desktop://terminal-data";

#[derive(Debug, Clone, serde::Serialize)]
pub struct TerminalChunk {
    pub terminal_id: String,
    /// Пустая строка означает, что процесс завершился (§8.4 «показывать
    /// фактическое состояние»).
    pub chunk: String,
}

/// Открывает терминал в рабочем каталоге сессии.
///
/// Ничего не запускается само: терминал появляется только по этому вызову,
/// то есть по явному действию человека.
#[tauri::command(rename_all = "snake_case")]
pub fn terminal_open(
    app: tauri::AppHandle,
    state: State<'_, AppState>,
    session_id: String,
    path: String,
    cols: u16,
    rows: u16,
) -> Result<TerminalInfo, String> {
    let terminals = Arc::clone(&state.terminals);
    let sink_app = app.clone();
    let sink_terminals = Arc::clone(&terminals);
    let sink: OutputSink = Arc::new(move |terminal_id: &str, chunk: &str| {
        // Хвост вывода копится в реестре: вернувшись в сессию, человек увидит
        // свою работу, а не пустой экран.
        let _ = sink_terminals.append_output(terminal_id, chunk);
        let _ = sink_app.emit(
            TERMINAL_DATA_EVENT,
            TerminalChunk {
                terminal_id: terminal_id.to_string(),
                chunk: chunk.to_string(),
            },
        );
    });
    terminals
        .open(&session_id, &path, cols, rows, sink)
        .map_err(|error| error.to_string())
}

/// Ввод человека в терминал.
#[tauri::command(rename_all = "snake_case")]
pub fn terminal_write(state: State<'_, AppState>, terminal_id: String, data: String) -> Result<(), String> {
    state
        .terminals
        .write(&terminal_id, &data)
        .map_err(|error| error.to_string())
}

/// Размер окна терминала.
#[tauri::command(rename_all = "snake_case")]
pub fn terminal_resize(
    state: State<'_, AppState>,
    terminal_id: String,
    cols: u16,
    rows: u16,
) -> Result<(), String> {
    state
        .terminals
        .resize(&terminal_id, cols, rows)
        .map_err(|error| error.to_string())
}

/// Закрывает один терминал по явному действию человека.
#[tauri::command(rename_all = "snake_case")]
pub fn terminal_close(state: State<'_, AppState>, terminal_id: String) -> Result<(), String> {
    state
        .terminals
        .close(&terminal_id)
        .map_err(|error| error.to_string())
}

/// Терминалы этой рабочей сессии. Чужие не возвращаются и не закрываются.
#[tauri::command(rename_all = "snake_case")]
pub fn terminal_list(state: State<'_, AppState>, session_id: String) -> Result<Vec<TerminalInfo>, String> {
    Ok(state.terminals.list(&session_id))
}

/// Закрывает все терминалы сессии — действие человека, а не побочный эффект
/// переключения.
#[tauri::command(rename_all = "snake_case")]
pub fn terminal_close_session(state: State<'_, AppState>, session_id: String) -> Result<usize, String> {
    Ok(state.terminals.close_session(&session_id))
}
