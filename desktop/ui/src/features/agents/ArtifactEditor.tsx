/**
 * Редактор артефакта (§6.5 плана UX): полноценный markdown-редактор
 * (MDXEditor) поверх тела версии. Сохранность round-trip — общий набор
 * плагинов ui-core (эталон — ArtifactEditor веба, покрыт тестом mdxroundtrip);
 * тема следует приложению. Компонент грузится лениво — тяжёлый бандл
 * редактора оплачивается только при начале правки.
 */

import { useEffect, useRef, useState } from "react";
import { MDXEditor, type MDXEditorMethods } from "@mdxeditor/editor";
import "@mdxeditor/editor/style.css";

import { artifactEditorPlugins } from "@temporality/ui-core/editor";
import { systemPrefersDark } from "../../design/theme";

export function ArtifactEditor({
  markdown,
  onChange,
  onReady,
}: {
  markdown: string;
  onChange: (value: string) => void;
  onReady?: (methods: { getMarkdown: () => string }) => void;
}) {
  const ref = useRef<MDXEditorMethods | null>(null);
  // Палитра MDXEditor управляется классом темы — она должна следовать за
  // темой приложения, а не за жёстко зашитой тёмной. Перерисовка по смене
  // атрибута темы обновляет класс редактора.
  const [, setThemeTick] = useState(0);
  useEffect(() => {
    const observer = new MutationObserver(() => setThemeTick((tick) => tick + 1));
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    return () => observer.disconnect();
  }, []);
  const attr = document.documentElement.getAttribute("data-theme");
  const dark = attr === "dark" || (attr !== "light" && systemPrefersDark());

  // Редактор неуправляемый: markdown входит один раз на монтирование
  // (key со стороны родителя перемонтирует его при смене версии), правки
  // уходят наружу через onChange.
  useEffect(() => {
    if (onReady && ref.current) onReady({ getMarkdown: () => ref.current!.getMarkdown() });
  }, [onReady]);

  return (
    <div className="artifact-editor">
      <MDXEditor
        ref={ref}
        className={dark ? "dark-theme" : "light-theme"}
        markdown={markdown}
        onChange={onChange}
        plugins={artifactEditorPlugins()}
      />
    </div>
  );
}
