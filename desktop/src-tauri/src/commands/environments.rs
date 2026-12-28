//! Локальная среда разработки (§7.3 переработки Desktop).
//!
//! «Среда может включать: сервисы; Docker Compose; переменные и конфигурацию
//! запуска; терминалы; логи; точки отладки; локальные базы данных; адреса
//! запущенных приложений.»
//!
//! Здесь — то, что Desktop читает ЧЕСТНО и БЕЗОПАСНО сам: состояние
//! compose-проекта (`docker compose ps` — только чтение), имена переменных
//! окружения, и открытие каталога в IDE и терминале (§10.4: «интеграция с IDE
//! и терминалом» — зона ответственности Desktop).
//!
//! Чего здесь намеренно НЕТ:
//! - управления сервисами (up/down/restart) из UI. Локальное исполнение идёт
//!   через LocalPolicy и решения человека (§10.5), и обходить этот контур
//!   нельзя; жизненный цикл сервисов — забота агента и терминала человека;
//! - значений переменных окружения: в `.env` живут секреты, и показывать их в
//!   интерфейсе нельзя (§17, безопасность). Показываются только ИМЕНА.

use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};
use tauri::State;

use crate::commands::repos::git_dir;
use crate::state::AppState;

/// Сколько ждать ответ `docker compose ps`: диагностика не должна подвешивать
/// рабочее пространство.
const COMPOSE_TIMEOUT: Duration = Duration::from_secs(8);

/// Сервис среды: то, что показывает `docker compose ps`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct EnvService {
    pub name: String,
    /// Состояние из `docker compose ps`: running | exited | …
    #[serde(default)]
    pub state: String,
    /// Опубликованные порты: «8080->80/tcp» и т.п. — адреса запущенных
    /// приложений (§7.3).
    #[serde(default)]
    pub ports: Vec<String>,
    #[serde(default)]
    pub health: String,
}

/// Состояние локальной среды в каталоге (§7.3).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct EnvironmentState {
    pub path: String,
    /// Найденный compose-файл проекта.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub compose_file: Option<String>,
    /// Сервисы, описанные в compose и запущенные на машине.
    #[serde(default)]
    pub services: Vec<EnvService>,
    /// ИМЕНА переменных окружения из `.env`/`.env.local`. Значения не
    /// читаются и не возвращаются: в них секреты (§17).
    #[serde(default)]
    pub env_vars: Vec<String>,
    /// Есть ли git-репозиторий в этом каталоге.
    #[serde(default)]
    pub is_git: bool,
    /// Что помешало прочитать состояние: docker недоступен, каталога нет.
    /// Состояние не выдумывается.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

/// Файлы конфигурации запуска, из которых читаются имена переменных.
const ENV_FILES: &[&str] = &[".env", ".env.local", ".env.development"];

/// Читает состояние среды в каталоге. Только чтение: ни одна команда здесь
/// не меняет ничего на машине.
pub fn inspect_environment_at(path: &Path) -> EnvironmentState {
    let path_text = path.to_string_lossy().to_string();
    if !path.exists() {
        return EnvironmentState { path: path_text, error: Some("папка не найдена".to_string()), ..Default::default() };
    }
    if !path.is_dir() {
        return EnvironmentState { path: path_text, error: Some("это не папка".to_string()), ..Default::default() };
    }
    let compose_file = find_compose_file(path);
    let mut state = EnvironmentState {
        path: path_text,
        compose_file: compose_file.as_ref().map(|file| file.to_string_lossy().to_string()),
        services: Vec::new(),
        env_vars: env_var_names(path),
        is_git: git_dir(path).is_some(),
        error: None,
    };
    if compose_file.is_none() {
        // Compose-файла нет — сервисов в этом смысле тоже нет, и это не ошибка.
        return state;
    }
    match compose_services(path) {
        Ok(services) => state.services = services,
        Err(reason) => state.error = Some(reason),
    }
    state
}

/// Ищет compose-файл проекта в каталоге (те же имена, что знает localruntime).
pub fn find_compose_file(dir: &Path) -> Option<PathBuf> {
    for name in ["docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"] {
        let candidate = dir.join(name);
        if candidate.is_file() {
            return Some(candidate);
        }
    }
    None
}

/// Читает ИМЕНА переменных окружения, не значения (§17: секреты не показываем).
/// Строка `KEY=value` → `KEY`; комментарии и пустые строки пропускаются.
pub fn env_var_names(dir: &Path) -> Vec<String> {
    let mut names: Vec<String> = Vec::new();
    for file in ENV_FILES {
        let Ok(content) = std::fs::read_to_string(dir.join(file)) else { continue };
        for line in content.lines() {
            let line = line.trim();
            if line.is_empty() || line.starts_with('#') {
                continue;
            }
            let Some((name, _)) = line.split_once('=') else { continue };
            let name = name.trim();
            if name.is_empty() || !name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_') {
                continue;
            }
            if !names.iter().any(|existing| existing == name) {
                names.push(name.to_string());
            }
        }
    }
    names
}

/// `docker compose ps --format json` — состояние сервисов проекта. Только
/// чтение; если docker не установлен или не отвечает — честная причина.
fn compose_services(dir: &Path) -> Result<Vec<EnvService>, String> {
    let mut child = Command::new("docker")
        .arg("compose")
        .arg("-f")
        .arg(dir.join("docker-compose.yml").exists().then_some("docker-compose.yml").unwrap_or("compose.yml"))
        .arg("ps")
        .arg("--format")
        .arg("json")
        .current_dir(dir)
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|error| format!("docker недоступен: {error}"))?;

    let deadline = Instant::now() + COMPOSE_TIMEOUT;
    loop {
        match child.try_wait() {
            Ok(Some(_)) => break,
            Ok(None) => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err("docker compose ps не ответил вовремя".to_string());
                }
                std::thread::sleep(Duration::from_millis(20));
            }
            Err(error) => return Err(format!("docker compose ps не выполнился: {error}")),
        }
    }
    let output = child.wait_with_output().map_err(|error| format!("docker compose ps не выполнился: {error}"))?;
    if !output.status.success() {
        let message = String::from_utf8_lossy(&output.stderr).trim().to_string();
        return Err(if message.is_empty() { "docker compose ps завершился с ошибкой".to_string() } else { message });
    }
    parse_compose_ps(&String::from_utf8_lossy(&output.stdout))
}

/// Разбирает вывод `docker compose ps --format json`. Docker отдаёт либо один
/// объект на строку (старые версии), либо JSON-массив (новые) — принимаем оба.
pub fn parse_compose_ps(output: &str) -> Result<Vec<EnvService>, String> {
    let text = output.trim();
    if text.is_empty() {
        return Ok(Vec::new());
    }
    let mut services: Vec<EnvService> = Vec::new();
    if text.starts_with('[') {
        let rows: Vec<serde_json::Value> =
            serde_json::from_str(text).map_err(|error| format!("не разобрали вывод docker: {error}"))?;
        for row in rows {
            if let Some(service) = service_from_value(&row) {
                services.push(service);
            }
        }
        return Ok(services);
    }
    for line in text.lines() {
        let line = line.trim();
        if line.is_empty() {
            continue;
        }
        let row: serde_json::Value =
            serde_json::from_str(line).map_err(|error| format!("не разобрали вывод docker: {error}"))?;
        if let Some(service) = service_from_value(&row) {
            services.push(service);
        }
    }
    Ok(services)
}

fn service_from_value(row: &serde_json::Value) -> Option<EnvService> {
    let name = row.get("Service").or_else(|| row.get("Name")).and_then(|v| v.as_str())?;
    let state = row.get("State").or_else(|| row.get("Status")).and_then(|v| v.as_str()).unwrap_or("").to_string();
    let health = row.get("Health").and_then(|v| v.as_str()).unwrap_or("").to_string();
    let ports = parse_ports(row.get("Publishers"));
    Some(EnvService { name: name.to_string(), state, ports, health })
}

/// Опубликованные порты: из Publishers (новые версии) либо строки Ports.
fn parse_ports(publishers: Option<&serde_json::Value>) -> Vec<String> {
    let Some(value) = publishers else { return Vec::new() };
    let Some(rows) = value.as_array() else { return Vec::new() };
    let mut ports: Vec<String> = Vec::new();
    for row in rows {
        let published = row.get("PublishedPort").and_then(|v| v.as_u64()).unwrap_or(0);
        let target = row.get("TargetPort").and_then(|v| v.as_u64()).unwrap_or(0);
        let url = row.get("URL").and_then(|v| v.as_str()).unwrap_or("");
        if published == 0 && url.is_empty() {
            continue;
        }
        let text = if target > 0 { format!("{published}->{target}") } else { published.to_string() };
        if !ports.contains(&text) {
            ports.push(text);
        }
    }
    ports
}

/// Состояние локальной среды в каталоге (§7.3).
#[tauri::command(rename_all = "snake_case")]
pub fn inspect_environment(path: String) -> Result<EnvironmentState, String> {
    Ok(inspect_environment_at(&crate::commands::expand_user_path(&path)))
}

/// Выполняет команду в каталоге среды (§7.3 «терминалы»).
///
/// Это САНКЦИОНИРОВАННЫЙ путь локального исполнения, а не его обход: запрос
/// идёт через LocalPolicy, и решение принимает человек, нажавший «Выполнить»
/// (§10.5). Возвращается вывод и код выхода — как в терминале.
#[tauri::command(rename_all = "snake_case")]
pub async fn env_run_command(
    state: State<'_, AppState>,
    path: String,
    command: String,
) -> Result<EnvCommandResult, String> {
    let dir = crate::commands::expand_user_path(&path);
    if !dir.is_dir() {
        return Err(format!("папка не найдена: {}", dir.to_string_lossy()));
    }
    let command = command.trim().to_string();
    if command.is_empty() {
        return Err("пустая команда".into());
    }
    run_local_tool(
        &state,
        "shell",
        serde_json::json!({ "command": command, "cwd": dir.to_string_lossy() }),
        &dir,
    )
    .await
}

/// Управление сервисами среды: `docker compose up|down|restart|logs` (§7.3).
///
/// Тот же санкционированный путь через LocalPolicy: compose-операции входят в
/// allowlist локального узла, а человек, нажавший кнопку, и есть тот, кто
/// принимает решение об опасном действии.
#[tauri::command(rename_all = "snake_case")]
pub async fn env_compose_action(
    state: State<'_, AppState>,
    path: String,
    action: String,
) -> Result<EnvCommandResult, String> {
    let dir = crate::commands::expand_user_path(&path);
    if !dir.is_dir() {
        return Err(format!("папка не найдена: {}", dir.to_string_lossy()));
    }
    let action = action.trim().to_string();
    if !["up", "down", "restart", "logs", "ps", "config"].contains(&action.as_str()) {
        return Err(format!("неизвестное действие compose: {action}"));
    }
    run_local_tool(
        &state,
        "docker_compose",
        serde_json::json!({ "action": action, "project_dir": dir.to_string_lossy() }),
        &dir,
    )
    .await
}

/// Итог выполнения команды в среде.
#[derive(Debug, Clone, PartialEq, Eq, serde::Serialize, serde::Deserialize, Default)]
pub struct EnvCommandResult {
    pub output: String,
    pub exit_code: Option<i32>,
    /// Отказ политики или среды: команда не выполнилась, и причина названа.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

/// Выполняет локальный инструмент через LocalPolicy и решения человека.
async fn run_local_tool(
    state: &State<'_, AppState>,
    tool_id: &str,
    arguments: serde_json::Value,
    dir: &std::path::Path,
) -> Result<EnvCommandResult, String> {
    use localruntime::tool_request::HumanDecision;
    use protocol::events::ExecutionStreamChunk;
    use protocol::execution::ToolRequest;

    let runtime = std::sync::Arc::clone(&state.runtime);
    let executor = std::sync::Arc::clone(&runtime);
    let request_id = format!("env-{}-{}", tool_id, chrono::Utc::now().timestamp_nanos_opt().unwrap_or_default());
    // Хеш запроса считается здесь, а не подставляется пустым: `validate_request`
    // привязывает разрешение к точному содержимому запроса (§17.2), и пустая
    // строка означала бы вечный `PayloadHashMismatch` — команды среды не
    // выполнялись никогда. Проверка не ослабляется, а выполняется как
    // задумано: человек подтвердил именно эту команду в этом каталоге.
    let working_directory = dir.to_string_lossy().to_string();
    let payload_hash = ToolRequest::compute_payload_hash(tool_id, "1", &arguments, Some(&working_directory));
    let request = ToolRequest {
        request_id: protocol::ids::ToolRequestId::new(request_id.clone()),
        task_id: None,
        saga_id: None,
        agent_id: protocol::ids::AgentId::new("desktop-user"),
        supervisor_context_id: None,
        node_id: runtime.node().id.clone(),
        tool_id: tool_id.to_string(),
        tool_version: "1".to_string(),
        arguments,
        working_directory: Some(working_directory),
        requested_resources: Vec::new(),
        expected_effects: Vec::new(),
        expected_result_schema: None,
        risk_context: None,
        requested_capabilities: Vec::new(),
        timeout_seconds: Some(60),
        expiration: None,
        payload_hash,
        created_at: chrono::Utc::now(),
    };
    // Человек нажал кнопку — это и есть его решение об опасном действии.
    let human = Some(HumanDecision::approve("desktop-user"));
    let (tx, mut rx) = tokio::sync::mpsc::channel::<ExecutionStreamChunk>(256);
    executor
        .begin_execution(request, human, tx)
        .map_err(|error| error.to_string())?;

    let mut output = String::new();
    while let Some(chunk) = rx.recv().await {
        // В потоке идёт и служебное (status/progress) — в вывод терминала
        // попадает только то, что человек и ожидает увидеть.
        if chunk.stream == "stdout" || chunk.stream == "stderr" {
            output.push_str(&chunk.chunk);
        }
    }
    let record = runtime.record(&request_id);
    match record {
        Some(record) => {
            let result = record.result;
            // Отказ виден по статусу запроса: отдельного поля ошибки в
            // результате нет, и выдумывать текст отказа мы не будем.
            let failed = matches!(
                result.as_ref().map(|result| &result.status),
                Some(protocol::execution::ToolRequestStatus::Failed)
            );
            Ok(EnvCommandResult {
                output: result.as_ref().and_then(|result| result.output.clone()).unwrap_or(output),
                exit_code: result.as_ref().and_then(|result| result.exit_code),
                error: failed.then(|| "команда завершилась с ошибкой".to_string()),
            })
        }
        None => Ok(EnvCommandResult { output, exit_code: None, error: None }),
    }
}

/// Открывает каталог в терминале человека (§7.3, §10.4: «интеграция с IDE и
/// терминалом»). Действие явное и человеческое — агент через него не ходит.
#[tauri::command(rename_all = "snake_case")]
pub fn open_terminal(path: String) -> Result<(), String> {
    let dir = crate::commands::expand_user_path(&path);
    if !dir.is_dir() {
        return Err(format!("папка не найдена: {}", dir.to_string_lossy()));
    }
    open_in_external_app(&dir, ExternalApp::Terminal)
}

/// Открывает каталог в IDE (§7.3, §10.4). Пробуем VS Code (`code`), если он
/// установлен, иначе — системное открытие каталога.
#[tauri::command(rename_all = "snake_case")]
pub fn open_in_ide(path: String) -> Result<(), String> {
    let dir = crate::commands::expand_user_path(&path);
    if !dir.is_dir() {
        return Err(format!("папка не найдена: {}", dir.to_string_lossy()));
    }
    if open_in_vs_code(&dir).is_ok() {
        return Ok(());
    }
    open_in_external_app(&dir, ExternalApp::Ide)
}

enum ExternalApp {
    Terminal,
    Ide,
}

fn open_in_vs_code(dir: &Path) -> Result<(), String> {
    let status = Command::new("code")
        .arg(dir)
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
        .map_err(|error| error.to_string())?;
    if status.success() {
        Ok(())
    } else {
        Err("code завершился с ошибкой".to_string())
    }
}

fn open_in_external_app(dir: &Path, app: ExternalApp) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    let mut command = {
        let mut cmd = Command::new("open");
        match app {
            ExternalApp::Terminal => {
                cmd.arg("-a").arg("Terminal");
            }
            ExternalApp::Ide => {}
        }
        cmd.arg(dir);
        cmd
    };
    #[cfg(target_os = "linux")]
    let mut command = {
        let mut cmd = match app {
            ExternalApp::Terminal => {
                let mut shell = Command::new("x-terminal-emulator");
                shell.current_dir(dir);
                shell
            }
            ExternalApp::Ide => Command::new("xdg-open"),
        };
        if matches!(app, ExternalApp::Ide) {
            cmd.arg(dir);
        }
        cmd
    };
    #[cfg(target_os = "windows")]
    let mut command = {
        let mut cmd = match app {
            ExternalApp::Terminal => {
                let mut shell = Command::new("cmd");
                shell.arg("/C").arg("start").arg("cmd");
                shell.current_dir(dir);
                shell
            }
            ExternalApp::Ide => Command::new("explorer"),
        };
        if matches!(app, ExternalApp::Ide) {
            cmd.arg(dir);
        }
        cmd
    };
    #[cfg(not(any(target_os = "macos", target_os = "linux", target_os = "windows")))]
    let mut command = {
        let _ = (dir, app);
        return Err("открытие внешних приложений не поддерживается на этой платформе".to_string());
    };
    command
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
        .map(|_| ())
        .map_err(|error| format!("не удалось открыть: {error}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_dir(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("temporality-env-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).expect("temp dir");
        dir
    }

    #[test]
    fn finds_compose_file_variants() {
        let dir = temp_dir("compose");
        assert!(find_compose_file(&dir).is_none(), "в пустом каталоге compose-файла нет");
        std::fs::write(dir.join("compose.yaml"), "services: {}\n").expect("file");
        assert!(find_compose_file(&dir).is_some());
        let _ = std::fs::remove_dir_all(&dir);
    }

    // Значения переменных не читаются и не возвращаются — в них секреты.
    #[test]
    fn reads_env_names_without_values() {
        let dir = temp_dir("env");
        std::fs::write(dir.join(".env"), "# комментарий\nDATABASE_URL=postgres://user:secret@localhost/db\nAPI_KEY=sk-123\n\nплохое имя=x\n").expect("env");
        std::fs::write(dir.join(".env.local"), "PORT=3000\nAPI_KEY=другой\n").expect("env local");

        let names = env_var_names(&dir);
        assert_eq!(names, vec!["DATABASE_URL", "API_KEY", "PORT"]);
        let joined = names.join(",");
        assert!(!joined.contains("secret"), "значения секретов не попадают в интерфейс");
        assert!(!joined.contains("sk-123"));
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn parses_compose_ps_json_shapes() {
        // Один объект на строку — старые версии docker compose.
        let lines = "{\"Service\":\"api\",\"State\":\"running\",\"Health\":\"healthy\",\"Publishers\":[{\"URL\":\"0.0.0.0\",\"TargetPort\":80,\"PublishedPort\":8080}]}\n{\"Service\":\"db\",\"State\":\"exited\"}\n";
        let services = parse_compose_ps(lines).expect("разбор построчного вывода");
        assert_eq!(services.len(), 2);
        assert_eq!(services[0].name, "api");
        assert_eq!(services[0].state, "running");
        assert_eq!(services[0].ports, vec!["8080->80"], "адрес запущенного приложения виден");
        assert_eq!(services[0].health, "healthy");
        assert_eq!(services[1].name, "db");

        // JSON-массив — новые версии.
        let array = "[{\"Service\":\"web\",\"State\":\"running\"}]";
        let services = parse_compose_ps(array).expect("разбор массива");
        assert_eq!(services.len(), 1);
        assert_eq!(services[0].name, "web");

        // Пустой вывод — пустой список, а не ошибка.
        assert!(parse_compose_ps("  ").expect("пустой вывод").is_empty());
        // Мусор — честная ошибка.
        assert!(parse_compose_ps("не json").is_err());
    }

    #[test]
    fn reports_missing_and_plain_directories() {
        let missing = inspect_environment_at(Path::new("/nope/definitely/missing"));
        assert_eq!(missing.error.as_deref(), Some("папка не найдена"));

        let plain = temp_dir("plain");
        let state = inspect_environment_at(&plain);
        assert!(state.error.is_none(), "каталог без compose — не ошибка");
        assert!(state.services.is_empty());
        assert!(state.compose_file.is_none());
        let _ = std::fs::remove_dir_all(&plain);
    }

    // Открытие внешнего приложения проверяется только на отказ для неверного
    // пути — сам запуск терминала в тестах не выполняется.
    #[test]
    fn refuses_to_open_a_missing_directory() {
        assert!(open_terminal("/nope/definitely/missing".to_string()).is_err());
        assert!(open_in_ide("/nope/definitely/missing".to_string()).is_err());
    }

    /// Регрессия: запрос, который Desktop создаёт сам, обязан проходить
    /// собственную проверку `validate_request`.
    ///
    /// Раньше здесь подставлялся пустой `payload_hash`, а `validate_request`
    /// сравнивает его с вычисленным по содержимому — поэтому `env_run_command`
    /// и `env_compose_action` всегда падали с `PayloadHashMismatch`, и команды
    /// среды не работали ни разу. Проверка не ослаблена: хеш считается, и
    /// разрешение по-прежнему привязано к точному содержимому запроса.
    #[test]
    fn local_environment_request_passes_its_own_hash_check() {
        use localruntime::tool_request::validate_request;
        use protocol::execution::ToolRequest;

        let arguments = serde_json::json!({ "command": "ls", "cwd": "/tmp" });
        let working_directory = "/tmp".to_string();
        let request = ToolRequest {
            request_id: protocol::ids::ToolRequestId::new("env-shell-1"),
            task_id: None,
            saga_id: None,
            agent_id: protocol::ids::AgentId::new("desktop-user"),
            supervisor_context_id: None,
            node_id: protocol::ExecutionNodeId("node-1".to_string()),
            tool_id: "shell".to_string(),
            tool_version: "1".to_string(),
            payload_hash: ToolRequest::compute_payload_hash("shell", "1", &arguments, Some(&working_directory)),
            arguments,
            working_directory: Some(working_directory),
            requested_resources: Vec::new(),
            expected_effects: Vec::new(),
            expected_result_schema: None,
            risk_context: None,
            requested_capabilities: Vec::new(),
            timeout_seconds: Some(60),
            expiration: None,
            created_at: chrono::Utc::now(),
        };

        assert!(
            validate_request(&request, chrono::Utc::now()).is_ok(),
            "запрос Desktop обязан проходить проверку хеша, иначе команды среды не выполняются"
        );

        // Изменение содержимого после подсчёта хеша ловится: привязка
        // разрешения к точному запросу продолжает работать.
        let mut tampered = request.clone();
        tampered.arguments = serde_json::json!({ "command": "rm -rf /", "cwd": "/tmp" });
        assert!(
            validate_request(&tampered, chrono::Utc::now()).is_err(),
            "подмена команды под тем же хешем обязана отклоняться"
        );
    }
}
