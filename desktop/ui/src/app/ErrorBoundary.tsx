import { Component, type ErrorInfo, type ReactNode } from "react";

import { t } from "../i18n";

interface ErrorBoundaryProps {
  children: ReactNode;
  /** Подпись области (например, название виджета) для сообщения об ошибке. */
  scope?: string;
}

interface ErrorBoundaryState {
  error: Error | null;
}

/**
 * Страховка рендера: без неё любая ошибка компонента размонтирует всё
 * приложение (чёрный экран). Показывает ошибку и позволяет продолжить работу.
 */
export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  state: ErrorBoundaryState = { error: null };

  static getDerivedStateFromError(error: Error): ErrorBoundaryState {
    return { error };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error("render error", this.props.scope ?? "app", error, info.componentStack);
  }

  render(): ReactNode {
    const { error } = this.state;
    if (error === null) {
      return this.props.children;
    }
    return (
      <div className="error-boundary">
        <h2>{t("error.renderTitle")}{this.props.scope ? `: ${this.props.scope}` : ""}</h2>
        <p className="error-boundary__message">{error.message}</p>
        <details>
          <summary>{t("error.details")}</summary>
          <pre className="error-boundary__stack">{error.stack}</pre>
        </details>
        <div className="error-boundary__actions">
          <button type="button" onClick={() => this.setState({ error: null })}>
            {t("error.tryAgain")}
          </button>
          <button type="button" onClick={() => window.location.reload()}>
            {t("error.reload")}
          </button>
        </div>
      </div>
    );
  }
}
