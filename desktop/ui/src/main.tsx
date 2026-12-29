import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import "./design/tokens.css";
import "./design/layout.css";
import { WindowRoot } from "./app/WindowRoot";
import { ErrorBoundary } from "./app/ErrorBoundary";

const rootEl = document.getElementById("root");
if (!rootEl) throw new Error("root element not found");

createRoot(rootEl).render(
  <StrictMode>
    <ErrorBoundary>
      <WindowRoot />
    </ErrorBoundary>
  </StrictMode>,
);
