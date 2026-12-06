//! Контракт движка расширений (§11.4): сценарии виджетов, обработчики событий,
//! вычисляемые показатели, пользовательские представления, обработка данных.
//!
//! Движки реализуют один trait: детерминированный мини-интерпретатор выражений
//! (`ExprEngine`) и Rune (`RuneEngine`) взаимозаменяемы.

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use serde_json::Value as Json;

use crate::error::ExtensionError;
use crate::sandbox::{EmittedEvent, ExecEnv, ExecUsage};

/// Сценарий использования расширения (§11.4).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ScriptKind {
    /// Персональный виджет.
    Widget,
    /// Обработчик событий.
    EventHandler,
    /// Вычисляемый показатель.
    ComputedMetric,
    /// Пользовательское представление.
    CustomView,
    /// Небольшой сценарий обработки данных.
    DataProcessing,
}

/// Движок исполнения сценария.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EngineKind {
    /// Детерминированный мини-интерпретатор выражений.
    Expr,
    /// Rune (песочница без доступа к ОС).
    Rune,
}

/// Запрос на исполнение сценария.
#[derive(Debug, Clone, PartialEq)]
pub struct ScriptRequest {
    pub kind: ScriptKind,
    pub engine: EngineKind,
    /// Исходный код: выражение/карта выражений (`expr`) или программа Rune (`rune`).
    pub source: String,
    /// Входные данные сценария (только значения).
    pub input: Json,
    /// Снимок ленты событий хоста для SDK-чтения (`events:read`).
    pub events: BTreeMap<String, Json>,
}

impl ScriptRequest {
    pub fn new(kind: ScriptKind, engine: EngineKind, source: impl Into<String>, input: Json) -> Self {
        Self {
            kind,
            engine,
            source: source.into(),
            input,
            events: BTreeMap::new(),
        }
    }

    pub fn with_events(mut self, events: BTreeMap<String, Json>) -> Self {
        self.events = events;
        self
    }
}

/// Результат исполнения сценария: вычисленное состояние (config → state).
#[derive(Debug, Clone, PartialEq)]
pub struct ExecOutcome {
    /// Вычисленное состояние виджета/показателя.
    pub state: Json,
    /// События, записанные через SDK (`events:write`).
    pub events: Vec<EmittedEvent>,
    /// Вычисленные показатели (`metrics:compute`).
    pub metrics: BTreeMap<String, f64>,
    /// Потребление ресурсов запуском.
    pub usage: ExecUsage,
}

/// Движок исполнения сценариев расширений.
///
/// Реализации обязаны работать только через `ExecEnv` (песочница + SDK):
/// без сетевых/файловых API, с лимитами ресурсов, таймаутами и отменой.
pub trait ExtensionEngine {
    /// Имя движка (для диагностики и выбора в конфигурации).
    fn name(&self) -> &'static str;

    /// Исполнить сценарий в песочнице.
    fn run(&self, request: &ScriptRequest, env: &ExecEnv) -> Result<ExecOutcome, ExtensionError>;

    /// Проверка синтаксиса сценария без исполнения (установка расширения).
    fn validate(&self, source: &str) -> Result<(), ExtensionError>;
}
