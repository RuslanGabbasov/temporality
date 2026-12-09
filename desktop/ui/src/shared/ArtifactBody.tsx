/**
 * Тело артефакта — общий блок (панель артефактов, предпросмотр, карточки в
 * чате): выбор рендера по mime (markdown / текст с подсветкой / изображение /
 * бинарник). Markdown-тело рендерится унифицированным компонентом
 * @temporality/ui-core (presentation-блоки, диаграммы, сегментация) —
 * платформенные примитивы подаются слотами (artifactSlots.tsx), стили —
 * presentation.css + «кожа» artifactRender.css.
 */

import "@temporality/ui-core/presentation/presentation.css";
import "./artifactRender.css";

import type { Artifact } from "../api/types";
import { MarkdownWithPresentations, SlotsProvider, previewKind } from "@temporality/ui-core";
import { EmptyState } from "../design";
import { highlightCode, languageFromMime } from "../design/highlight";
import { ArtifactRefContext, DESKTOP_SLOTS } from "./artifactSlots";

export { previewKind, type PreviewKind } from "@temporality/ui-core";
import { useLocale } from "../i18n";

export function ArtifactBody({
  artifact,
  content,
  onArtifactRef,
}: {
  artifact: Artifact;
  content: string;
  /** Ссылка `artifact:<id>` в документе — открыть связанный артефакт (§6.2). */
  onArtifactRef?: (artifactId: string) => void;
}) {
  const { t } = useLocale();
  const { kind, mime } = previewKind(artifact.mime_type, artifact.title);
  if (content === "") {
    return <EmptyState compact title={t("agents.previewEmpty")} />;
  }
  if (kind === "image") {
    return (
      <div className="artifact-preview__image">
        <img src={`data:${mime};base64,${content}`} alt={artifact.title} />
      </div>
    );
  }
  if (kind === "binary") {
    return <p className="muted">{t("agents.previewBinary")}</p>;
  }
  if (kind === "markdown") {
    // Единый рендер тела: ```presentation блоки становятся живыми
    // презентациями (диаграммы, KPI, таблицы), остальное — markdown.
    return (
      <ArtifactRefContext.Provider value={onArtifactRef ?? (() => {})}>
        <SlotsProvider components={DESKTOP_SLOTS}>
          <MarkdownWithPresentations content={content} />
        </SlotsProvider>
      </ArtifactRefContext.Provider>
    );
  }
  return (
    <pre
      className="artifact-content"
      dangerouslySetInnerHTML={{
        __html: highlightCode(content, languageFromMime(artifact.mime_type, artifact.title)),
      }}
    />
  );
}
