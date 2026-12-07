import { AppShell } from "./app/AppShell";
import { I18nProvider } from "./i18n";

export function App() {
  return (
    <I18nProvider>
      <AppShell />
    </I18nProvider>
  );
}
