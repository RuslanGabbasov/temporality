//! Agent Supervision (§7 ТЗ): независимый контур контроля поведения агентов.
//!
//! - [`risk`] — классификация риска операций (R0–R4, контекстная);
//! - [`policy`] — детерминированный Policy Engine (LLM не может отменить его решения);
//! - [`mandate`] — проверка мандатов и наследования ограничений (§9);
//! - [`decision`] — механизм принятия решения (§7.5);
//! - [`reviewers`] — модели независимых контролёров (§7.3);
//! - [`inspect`] — Result Inspection: недоверенные результаты инструментов (§7.7, §17.3);
//! - [`hitl`] — запросы к человеку и семантика отложенных решений (§8);
//! - [`audit`] — аудит решений Supervision;
//! - [`personal`] — Personal Supervisor: обязательства, проблемы, рекомендации,
//!   автономия, ненавязчивость и Calendar Intelligence (§14, §4.5–4.6).

pub mod audit;
pub mod decision;
pub mod hitl;
pub mod inspect;
pub mod mandate;
pub mod personal;
pub mod policy;
pub mod reviewers;
pub mod risk;
