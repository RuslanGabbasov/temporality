/**
 * Mermaid-диаграмма (§6.2 плана UX): ```mermaid блок → SVG. Восстановление
 * кривых диаграмм — общая логика ui-core (эталон — веб); тема собирается из
 * дизайн-токенов приложения. Ошибка рендера деградирует в исходник диаграммы —
 * документ не ломается никогда.
 */

import { useEffect, useId, useState } from "react";

import { normalizeErDiagram, readableOnFill, repairFlowchartIds } from "@temporality/ui-core";
import { systemPrefersDark } from "./theme";
import { useLocale } from "../i18n";

/** Тема диаграмм из дизайн-токенов: диаграмма разговаривает с темой приложения,
 *  а не с фиксированной палитрой mermaid. */
function desktopMermaidTheme(): { darkMode: boolean; themeVariables: Record<string, string> } {
  const styles = getComputedStyle(document.documentElement);
  const token = (name: string, fallback: string) => styles.getPropertyValue(name).trim() || fallback;
  const attr = document.documentElement.getAttribute("data-theme");
  const darkMode = attr === "dark" || (attr !== "light" && systemPrefersDark());
  const background = token("--color-bg", darkMode ? "#0f1f1d" : "#f7f5f0");
  const surface = token("--color-surface", background);
  const surface2 = token("--color-surface-2", surface);
  const border = token("--color-border", darkMode ? "#2a403b" : "#d8d5cd");
  const text = token("--color-text", darkMode ? "#f1eee7" : "#0f1f1d");
  const text2 = token("--color-text-muted", text);
  const accent = token("--color-accent", "#2a6b63");
  const palette = [
    accent,
    token("--color-info", "#5c7f7a"),
    token("--color-success", "#4f7d5e"),
    token("--color-warning", "#a37b3f"),
    token("--color-danger", "#b96b61"),
    text2,
  ];
  const chart = (n: number) => palette[(n - 1) % palette.length]!;
  // Ветки mindmap/git-graph красятся из рампы — как в вебе: метка подбирается
  // по контрасту заливки (readableOnFill), иначе текст тонет в светлой полосе.
  const ramp: Record<string, string> = {};
  for (let n = 1; n <= 11; n++) {
    const fill = chart(((n - 1) % 6) + 1);
    ramp[`cScale${n}`] = fill;
    ramp[`cScaleInv${n}`] = fill;
    ramp[`cScaleLabel${n}`] = darkMode ? readableOnFill(fill) : text;
  }
  ramp.cScale0 = accent;
  ramp.cScaleInv0 = accent;
  ramp.cScaleLabel0 = readableOnFill(accent);
  return {
    darkMode,
    themeVariables: {
      background,
      fontFamily: styles.fontFamily || "sans-serif",
      primaryColor: surface2,
      primaryTextColor: text,
      primaryBorderColor: border,
      secondaryColor: surface,
      secondaryTextColor: text,
      tertiaryColor: background,
      tertiaryTextColor: text2,
      mainBkg: surface2,
      nodeBorder: border,
      clusterBkg: background,
      clusterBorder: border,
      titleColor: text,
      textColor: text,
      lineColor: darkMode ? text2 : accent,
      edgeLabelBackground: background,
      noteBkgColor: surface,
      noteTextColor: text,
      noteBorderColor: border,
      pie1: chart(1), pie2: chart(2), pie3: chart(3), pie4: chart(4), pie5: chart(5), pie6: chart(6),
      pie7: chart(1), pie8: chart(2),
      pieTitleTextColor: text,
      pieLegendTextColor: text2,
      pieSectionTextColor: background,
      pieOuterStrokeColor: border,
      pieStrokeColor: background,
      attributeBackgroundColorEven: darkMode ? "rgba(255,255,255,0.05)" : "rgba(15,31,29,0.05)",
      attributeBackgroundColorOdd: darkMode ? "rgba(255,255,255,0.10)" : "rgba(15,31,29,0.09)",
      rowEven: darkMode ? "rgba(255,255,255,0.05)" : "rgba(15,31,29,0.05)",
      rowOdd: darkMode ? "rgba(255,255,255,0.10)" : "rgba(15,31,29,0.09)",
      git0: accent,
      gitBranchLabel0: readableOnFill(accent),
      THEME_COLOR_LIMIT: "12",
      ...ramp,
    },
  };
}

export function MermaidDiagram({ chart }: { chart: string }) {
  const { t } = useLocale();
  const [svg, setSvg] = useState("");
  const [failed, setFailed] = useState(false);
  // Смена темы переписывает атрибуты <html> — перерисовываем диаграмму.
  const [themeTick, setThemeTick] = useState(0);
  const id = useId().replace(/[^a-zA-Z0-9]/g, "");

  useEffect(() => {
    const observer = new MutationObserver(() => setThemeTick((tick) => tick + 1));
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme", "class"] });
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const mermaid = (await import("mermaid")).default;
        const { darkMode, themeVariables } = desktopMermaidTheme();
        mermaid.initialize({
          startOnLoad: false,
          securityLevel: "strict",
          theme: "base",
          darkMode,
          themeVariables,
          suppressErrorRendering: true,
        });
        const render = async (candidate: string): Promise<string | null> => {
          // Parse-first: битый рендер рисует «бомбу ошибки» прямо в документ.
          const parse = await mermaid.parse(candidate, { suppressErrors: true });
          if (parse === false) return null;
          const { svg: out } = await mermaid.render(`mmd-${id}-${Math.random().toString(36).slice(2, 8)}`, candidate);
          return out;
        };
        // Первая попытка — как написано (с починкой ER-атрибутов), вторая —
        // с восстановлением зарезервированных имён узлов (общая логика ui-core).
        let out = await render(normalizeErDiagram(chart));
        if (out === null) out = await render(repairFlowchartIds(normalizeErDiagram(chart)));
        if (cancelled) return;
        if (out === null) setFailed(true);
        else setSvg(out);
      } catch {
        if (!cancelled) setFailed(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [chart, id, themeTick]);

  if (failed) {
    return (
      <pre className="artifact-content" title={t("agents.diagramFailed")}>
        {chart}
      </pre>
    );
  }
  if (svg === "") return <p className="muted">{t("agents.diagramRendering")}</p>;
  return <div className="mermaid-diagram" dangerouslySetInnerHTML={{ __html: svg }} />;
}
