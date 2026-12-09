/**
 * Единый контракт рендерера тела артефакта (docs/presentation-engine.md §8).
 *
 * `PresentationSlots` — шов между общей логикой и «кожей» платформы: тело и
 * визуализации живут здесь (ui-core), а кнопки/теги/уведомления/поповеры/
 * тултипы каждый клиент подставляет свои (web — Carbon, desktop — примитивы
 * дизайн-токенов). Через этот же шов подключаются рендер markdown и
 * mermaid-диаграмм (у каждого клиента свой стек) и форма HITL (итерация
 * аннотаций/HITL будет инжектировать свой контроллер сюда же).
 */

import type { ComponentType, ReactNode } from "react";

// ---------- IR shapes (mirror kernel/presentation) --------------------------

export interface PresentationAction {
  type?: string;
  label?: string;
  target?: string;
  payload?: unknown;
}

export interface PresentationComponent {
  type?: string;
  id?: string;
  content?: string;
  chartType?: string;
  data?: Record<string, unknown>;
  props?: Record<string, unknown>;
  actions?: PresentationAction[];
  items?: unknown[];
  children?: PresentationComponent[];
}

export interface PresentationDocument {
  version?: string;
  type?: string;
  id?: string;
  title?: string;
  content?: PresentationComponent[];
}

export interface PresentationInteract {
  /** Submit one declared action of the presentation (§11): the handler
   *  routes it into the HITL machinery. Returns false on refusal so the
   *  UI can show the error inline. */
  (presentationID: string, componentID: string, target?: string, payload?: Record<string, unknown>): Promise<boolean>;
}

// ---------- platform chrome contract ----------------------------------------

/** Semantic tone shared by every platform chrome (status tags, alerts). */
export type PresentationTone = "neutral" | "success" | "info" | "warning" | "danger";

/** Tag/badge chrome (Carbon `Tag` in web, `Badge` in desktop). */
export interface PresentationTagProps {
  tone: PresentationTone;
  children: ReactNode;
  className?: string;
}

/** Inline alert chrome (Carbon `InlineNotification` in web). The title is
 *  already normalized (defaults to the upper-cased severity) — the slot only
 *  maps the tone onto its platform kind. */
export interface PresentationNotificationProps {
  severity: PresentationTone;
  title: string;
  subtitle: string;
  className?: string;
}

/** Markdown renderer (each client has its own stack: mermaid fences, images,
 *  workspace linkify). */
export interface PresentationMarkdownProps {
  content: string;
  /** Project whose workspace storage serves in-app refs (web); unused on desktop. */
  project?: string;
  /** Open a referenced file/artifact (path in web, `artifact:<id>` on desktop). */
  onFile?: (path: string) => void;
}

/** Mermaid diagram renderer (one per client, themed from its tokens). */
export interface PresentationMermaidProps {
  chart: string;
}

/** Image source slot: the platform resolves authenticated/relative sources
 *  (web fetches storage refs with the auth header) and renders its own `<img>`. */
export interface PresentationImageProps {
  src: string;
  alt: string;
  project?: string;
}

/** Declarative HITL form (the JSON Schema subset kernel/workspace/forms.go
 *  enforces). Structurally mirrors the web `HumanForm` contract. */
export interface PresentationFormSchema {
  type?: string;
  properties?: Record<string, PresentationFormFieldSchema>;
  required?: string[];
}

export interface PresentationFormFieldSchema {
  type?: string;
  title?: string;
  description?: string;
  enum?: string[];
  minLength?: number;
  maxLength?: number;
  pattern?: string;
  minimum?: number;
  maximum?: number;
  format?: string;
  items?: PresentationFormFieldSchema;
  minItems?: number;
  maxItems?: number;
}

export interface PresentationFormProps {
  schema: PresentationFormSchema;
  disabled?: boolean;
  submitLabel: string;
  onValidSubmit: (values: Record<string, unknown>) => void;
}

/** Platform chrome + platform renderers injected by each app's wrapper.
 *  Everything omitted falls back to a neutral element styled by the shared
 *  `presentation.css` (themeable via the `--tm-*` tokens). */
export interface PresentationSlots {
  Tag?: ComponentType<PresentationTagProps>;
  Notification?: ComponentType<PresentationNotificationProps>;
  Markdown?: ComponentType<PresentationMarkdownProps>;
  Mermaid?: ComponentType<PresentationMermaidProps>;
  Image?: ComponentType<PresentationImageProps>;
  Form?: ComponentType<PresentationFormProps>;
  /** Open/download a referenced file when no per-call-site handler is wired
   *  (web downloads through the kernel storage API with the auth header). */
  downloadFile?: (href: string, project?: string) => void;
}
