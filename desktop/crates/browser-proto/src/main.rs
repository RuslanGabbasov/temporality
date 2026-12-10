//! Технический прототип локального браузера пользователя (§12.5, вариант A):
//! управляемый локальный Chromium с CDP и выделенным профилем. Цепочка
//! проверки: запуск/подключение → создание вкладки → навигация → ожидание
//! загрузки → DOM-снимок → клик/заполнение → скриншот.
//!
//! Безопасность (§12.5): профиль живёт на диске пользователя, cookies и
//! storage агенту не возвращаются, поля паролей в DOM-снимке маскируются.

mod cdp;

use std::path::PathBuf;
use std::process::Command;
use std::time::Duration;

use base64::Engine;
use serde_json::{json, Value};

struct Config {
    chrome: Option<String>,
    profile: PathBuf,
    port: u16,
    url: String,
    click: Option<String>,
    fill: Option<(String, String)>,
    screenshot: Option<PathBuf>,
}

const USAGE: &str = "browser-proto --url <URL> [--chrome <path>] [--profile <dir>] [--port <n>]
       [--click <selector>] [--fill <selector> <text>] [--screenshot <file.png>]";

fn parse_args<I: Iterator<Item = String>>(args: I) -> Result<Config, String> {
    let mut chrome = None;
    let mut profile = None;
    let mut port = 9333u16;
    let mut url = None;
    let mut click = None;
    let mut fill = None;
    let mut screenshot = None;

    let mut args = args.peekable();
    while let Some(arg) = args.next() {
        match arg.as_str() {
            "--chrome" => chrome = Some(args.next().ok_or("--chrome needs a value")?),
            "--profile" => profile = Some(PathBuf::from(args.next().ok_or("--profile needs a value")?)),
            "--port" => {
                port = args
                    .next()
                    .ok_or("--port needs a value")?
                    .parse()
                    .map_err(|err| format!("--port: {err}"))?
            }
            "--url" => url = Some(args.next().ok_or("--url needs a value")?),
            "--click" => click = Some(args.next().ok_or("--click needs a selector")?),
            "--fill" => {
                let selector = args.next().ok_or("--fill needs a selector")?;
                let text = args.next().ok_or("--fill needs text")?;
                fill = Some((selector, text));
            }
            "--screenshot" => {
                screenshot = Some(PathBuf::from(args.next().ok_or("--screenshot needs a file")?))
            }
            other => return Err(format!("unknown argument: {other}\n{USAGE}")),
        }
    }
    let profile = profile.unwrap_or_else(|| {
        PathBuf::from(std::env::var("HOME").unwrap_or_else(|_| ".".into()))
            .join(".temporality/browser-proto")
    });
    Ok(Config {
        chrome,
        profile,
        port,
        url: url.ok_or_else(|| format!("--url is required\n{USAGE}"))?,
        click,
        fill,
        screenshot,
    })
}

/// Кандидаты в бинарники Chromium-браузера по платформам (§7 чек-листа).
fn chrome_candidates() -> Vec<String> {
    let mut list = Vec::new();
    if let Ok(path) = std::env::var("BROWSER_PROTO_CHROME") {
        list.push(path);
    }
    #[cfg(target_os = "macos")]
    list.extend([
        "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome".into(),
        "/Applications/Chromium.app/Contents/MacOS/Chromium".into(),
        "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge".into(),
    ]);
    #[cfg(target_os = "linux")]
    list.extend([
        "google-chrome".into(),
        "chromium".into(),
        "chromium-browser".into(),
    ]);
    #[cfg(target_os = "windows")]
    list.extend([
        "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe".into(),
        "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe".into(),
    ]);
    list
}

/// Запуск видимого окна с выделенным профилем: пользователь логинится сам (§12.5).
fn spawn_chrome(config: &Config) -> Result<(), String> {
    let binary = config
        .chrome
        .clone()
        .or_else(|| chrome_candidates().into_iter().next())
        .ok_or("Chromium-браузер не найден; укажите --chrome или BROWSER_PROTO_CHROME")?;
    std::fs::create_dir_all(&config.profile)
        .map_err(|err| format!("profile dir: {err}"))?;
    Command::new(&binary)
        .arg(format!("--remote-debugging-port={}", config.port))
        .arg(format!("--user-data-dir={}", config.profile.display()))
        .arg("--no-first-run")
        .arg("--no-default-browser-check")
        .arg("about:blank")
        .spawn()
        .map_err(|err| format!("launch {binary}: {err}"))?;
    Ok(())
}

/// Выражение DOM-снимка: заголовки, ссылки, поля форм; пароли маскируются.
const SNAPSHOT_JS: &str = r#"(() => {
  const pick = (sel, map, cap) => Array.from(document.querySelectorAll(sel)).slice(0, cap).map(map);
  return JSON.stringify({
    url: location.href,
    title: document.title,
    headings: pick("h1,h2", (el) => ({ tag: el.tagName, text: el.innerText.trim().slice(0, 80) }), 10),
    links: pick("a[href]", (el) => ({ text: el.innerText.trim().slice(0, 60), href: el.getAttribute("href") }), 10),
    fields: pick("input,textarea,select", (el) => ({
      name: el.getAttribute("name") || el.getAttribute("id") || "",
      type: el.type === "password" ? "password (masked)" : (el.type || el.tagName.toLowerCase()),
    }), 10),
  });
})()"#;

async fn evaluate(client: &mut cdp::CdpClient, session: &str, expression: &str) -> Result<Value, String> {
    let result = client
        .command(
            Some(session),
            "Runtime.evaluate",
            json!({ "expression": expression, "returnByValue": true }),
        )
        .await?;
    Ok(result["result"]["value"].clone())
}

#[tokio::main]
async fn main() -> Result<(), String> {
    let config = parse_args(std::env::args().skip(1))?;

    // 1. Подключение: уже запущенный браузер пользователя — подключаемся,
    //    иначе запускаем видимое окно с выделенным профилем.
    let version = match cdp::devtools_version(config.port).await {
        Ok(version) => version,
        Err(_) => {
            spawn_chrome(&config)?;
            let mut attempts = 0;
            loop {
                match cdp::devtools_version(config.port).await {
                    Ok(version) => break version,
                    Err(err) if attempts < 50 => {
                        attempts += 1;
                        tokio::time::sleep(Duration::from_millis(200)).await;
                        let _ = err;
                    }
                    Err(err) => return Err(format!("browser did not start: {err}")),
                }
            }
        }
    };
    let ws_url = version["webSocketDebuggerUrl"]
        .as_str()
        .ok_or("no webSocketDebuggerUrl in /json/version")?
        .to_string();
    let mut client = cdp::CdpClient::connect(&ws_url).await?;
    println!("connected: {ws_url}");

    // 2. Вкладка и сессия внутри цели.
    let target = client
        .command(None, "Target.createTarget", json!({ "url": "about:blank" }))
        .await?;
    let target_id = target["targetId"].as_str().ok_or("no targetId")?.to_string();
    let attached = client
        .command(
            None,
            "Target.attachToTarget",
            json!({ "targetId": target_id, "flatten": true }),
        )
        .await?;
    let session = attached["sessionId"].as_str().ok_or("no sessionId")?.to_string();
    client.command(Some(&session), "Page.enable", json!({})).await?;
    client.command(Some(&session), "Runtime.enable", json!({})).await?;

    // 3. Навигация и ожидание загрузки.
    client
        .command(Some(&session), "Page.navigate", json!({ "url": config.url }))
        .await?;
    println!("navigated: {}", config.url);
    for _ in 0..75 {
        let state = evaluate(&mut client, &session, "document.readyState").await?;
        if state.as_str() == Some("complete") {
            break;
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
    }

    // 4. DOM-снимок (семантическое представление страницы для агента).
    let snapshot = evaluate(&mut client, &session, SNAPSHOT_JS).await?;
    println!("snapshot: {snapshot}");

    // 5. Действия: клик и заполнение по селектору.
    if let Some(selector) = &config.click {
        let expression = format!(
            "(() => {{ const el = document.querySelector({}); if (!el) return 'not-found'; el.scrollIntoView({{block:'center'}}); el.click(); return 'clicked'; }})()",
            serde_json::to_string(selector).map_err(|err| err.to_string())?,
        );
        let outcome = evaluate(&mut client, &session, &expression).await?;
        println!("click {selector}: {outcome}");
    }
    if let Some((selector, text)) = &config.fill {
        let expression = format!(
            "(() => {{ const el = document.querySelector({}); if (!el) return 'not-found'; el.value = {}; el.dispatchEvent(new Event('input', {{bubbles:true}})); el.dispatchEvent(new Event('change', {{bubbles:true}})); return 'filled'; }})()",
            serde_json::to_string(selector).map_err(|err| err.to_string())?,
            serde_json::to_string(text).map_err(|err| err.to_string())?,
        );
        let outcome = evaluate(&mut client, &session, &expression).await?;
        println!("fill {selector}: {outcome}");
    }

    // 6. Скриншот той же страницы (второе представление одного target).
    if let Some(path) = &config.screenshot {
        let shot = client
            .command(
                Some(&session),
                "Page.captureScreenshot",
                json!({ "format": "png" }),
            )
            .await?;
        let data = shot["data"].as_str().ok_or("no screenshot data")?;
        let png = base64::engine::general_purpose::STANDARD
            .decode(data)
            .map_err(|err| format!("screenshot base64: {err}"))?;
        std::fs::write(path, png).map_err(|err| format!("write {path:?}: {err}"))?;
        println!("screenshot: {}", path.display());
    }
    Ok(())
}
