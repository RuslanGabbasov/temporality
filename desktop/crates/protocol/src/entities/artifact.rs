//! Артефакты и evidence (§6.4 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::{
    AgentTaskId, ArtifactAnnotationId, ArtifactId, ArtifactVersionId, EvidenceId, PersonId, TaskId,
    WorkspaceId,
};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ArtifactKind {
    Document,
    Report,
    Code,
    Image,
    Table,
    StructuredData,
    Plan,
    CheckResult,
    EvidencePackage,
}

/// Артефакт — полноценный объект результата работы агента (§6.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Artifact {
    pub id: ArtifactId,
    pub kind: ArtifactKind,
    pub title: String,
    /// Описание — подпись результата; необязательно, заполняется ядром.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mime_type: Option<String>,
    /// Тело документа (текст или base64 для бинарных вложений). Приходит
    /// только в GET по id — списки контент не тащат.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub size_bytes: Option<u64>,
    pub created_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub created_by: Option<String>,
    /// Текущая версия.
    pub current_version: ArtifactVersionId,
    #[serde(default)]
    pub versions: Vec<ArtifactVersion>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_task_id: Option<AgentTaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace_id: Option<WorkspaceId>,
    /// Состояние согласования последней версии.
    #[serde(default)]
    pub review_state: ArtifactReviewState,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ArtifactVersion {
    pub id: ArtifactVersionId,
    pub version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content_hash: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub uri: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub summary: Option<String>,
    /// Тело версии (для диффа и просмотра истории).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content: Option<String>,
    /// Статус версии (draft / in_review / approved / rejected).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
    pub created_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ArtifactReviewState {
    #[default]
    Pending,
    Approved,
    Rejected,
    ChangesRequested,
}

/// Согласование артефакта (просмотр, версии, комментарии, решение).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ArtifactReview {
    pub id: String,
    pub artifact_id: ArtifactId,
    pub version_id: ArtifactVersionId,
    pub reviewer: PersonId,
    pub state: ArtifactReviewState,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub comment: Option<String>,
    pub created_at: DateTime<Utc>,
}

/// Пакет свидетельств: намерение, основания, исполнение, результат, проверки (§1.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct EvidencePackage {
    pub id: EvidenceId,
    pub subject_type: String,
    pub subject_id: String,
    pub created_at: DateTime<Utc>,
    /// Составляющие свидетельства: intent, authorization, execution, result, checks.
    pub items: Vec<EvidenceItem>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EvidenceItem {
    pub kind: String,
    pub summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub hash: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub uri: Option<String>,
}

/// Замечание к фрагменту артефакта (§6.4 плана UX): привязка к тексту —
/// версия + офсеты + цитата (устойчивая к правкам копия фрагмента).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ArtifactAnnotation {
    pub id: ArtifactAnnotationId,
    pub version: i32,
    /// comment | change | approve | reject.
    pub kind: String,
    pub quote: String,
    pub start_offset: i32,
    pub end_offset: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub replacement: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub comment: Option<String>,
    pub created_by: String,
    pub created_at: DateTime<Utc>,
    /// Состояние обработки (Team OS): закрыто ли замечание; старые серверы
    /// поля не присылают — считается открытым.
    #[serde(default)]
    pub resolved: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub resolved_by: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub resolved_at: Option<DateTime<Utc>>,
}
