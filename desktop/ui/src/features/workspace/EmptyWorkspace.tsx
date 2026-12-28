/**
 * Пустое рабочее место: сессии ещё нет (§5.1 ТЗ next-ux-refactoring2).
 * Не декоративная заглушка, а начало работы одним действием.
 */

import { Button } from "../../design";
import { useLocale } from "../../i18n";

export interface EmptyWorkspaceProps {
  creating: boolean;
  onCreate: () => void;
}

export function EmptyWorkspace({ creating, onCreate }: EmptyWorkspaceProps) {
  const { t } = useLocale();
  return (
    <section className="empty-ws">
      <h1>{t("empty.title")}</h1>
      <p className="muted">{t("empty.hint")}</p>
      <Button variant="primary" disabled={creating} onClick={onCreate}>
        {t("empty.create")}
      </Button>
    </section>
  );
}
