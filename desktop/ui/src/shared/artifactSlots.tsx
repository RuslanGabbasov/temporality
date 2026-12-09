/**
 * «Кожа» десктопа над унифицированным рендером Presentation Engine
 * (@temporality/ui-core, эталон — веб): платформенные примитивы дизайн-системы
 * подставляются в контракт PresentationSlots — теги/бейджи, уведомления,
 * markdown/mermaid стек приложения, картинки, HITL-формы и скачивание файлов.
 * Сам рендер IR (компоненты, диаграммы, деградации) живёт в пакете.
 */

import { createContext, useContext } from "react";

import type {
  PresentationFormProps,
  PresentationImageProps,
  PresentationMarkdownProps,
  PresentationMermaidProps,
  PresentationNotificationProps,
  PresentationSlots,
  PresentationTagProps,
} from "@temporality/ui-core";
import { Badge, Markdown, cx } from "../design";
import { MermaidDiagram } from "../design/MermaidDiagram";

/** Ссылка `artifact:<id>` из документа — навигация приложения (§6.2). В
 *  контексте тела артефакта её ведёт общий колбэк; листовой markdown про
 *  mention-чипы не знает. */
export const ArtifactRefContext = createContext<(artifactId: string) => void>(() => {});

function DesktopTag({ tone, children, className }: PresentationTagProps) {
  return <Badge tone={tone} className={className}>{children}</Badge>;
}

function DesktopNotification({ severity, title, subtitle, className }: PresentationNotificationProps) {
  return (
    <div className={cx("artifact-notification", `artifact-notification--${severity}`, className)} role="status">
      <strong>{title}</strong>
      <div>{subtitle}</div>
    </div>
  );
}

function DesktopMarkdown({ content }: PresentationMarkdownProps) {
  const onArtifactRef = useContext(ArtifactRefContext);
  return <Markdown content={content} onArtifactRef={onArtifactRef} />;
}

function DesktopMermaid({ chart }: PresentationMermaidProps) {
  return <MermaidDiagram chart={chart} />;
}

// In-app пути (/workspace/…) у десктопа нет файлового API Tauri — остаются
// как есть (http(s) открываются); разрешение хранилища — задача подключения
// storage-команд Rust Core.
function DesktopImage({ src, alt }: PresentationImageProps) {
  return <img src={src} alt={alt} loading="lazy" />;
}

// HITL-формы в презентациях: десктоп их пока не отправляет (нет интерактивного
// контракта действий) — поля читаются, кнопка отправки недоступна.
function DesktopForm({ schema, disabled, submitLabel }: PresentationFormProps) {
  return (
    <div className={cx("presentation-form", disabled && "presentation-form-static")}>
      {Object.entries(schema.properties ?? {}).map(([name, field]) => (
        <div key={name} className="presentation-keyvalue-row">
          <span className="presentation-keyvalue-row__label">{field.title ?? name}</span>
          <span className="presentation-keyvalue-row__value">
            {field.description ?? (field.enum ? field.enum.join(" · ") : field.type ?? "")}
          </span>
        </div>
      ))}
      <span className="presentation-button-static">{submitLabel}</span>
    </div>
  );
}

// Скачивание файлов презентаций: внешние URL открываются системным способом,
// in-app пути ждут файлового API (см. DesktopImage).
function desktopDownloadFile(href: string): void {
  if (/^https?:\/\//.test(href)) window.open(href, "_blank", "noopener");
}

export const DESKTOP_SLOTS: PresentationSlots = {
  Tag: DesktopTag,
  Notification: DesktopNotification,
  Markdown: DesktopMarkdown,
  Mermaid: DesktopMermaid,
  Image: DesktopImage,
  Form: DesktopForm,
  downloadFile: desktopDownloadFile,
};
