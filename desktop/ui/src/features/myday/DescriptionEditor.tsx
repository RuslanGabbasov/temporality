/**
 * Описание задачи — тихий markdown-редактор (как в веб-карточке): движок
 * MDXEditor с общим набором плагинов ui-core и без тулбара — шорты
 * (`` ` ``, «- », «> ») делают форматирование. Тяжёлый бандл грузится
 * лениво; тема следует приложению.
 */

import { useEffect, useRef, useState } from "react";
import { MDXEditor, type MDXEditorMethods } from "@mdxeditor/editor";
import "@mdxeditor/editor/style.css";

import { artifactEditorPlugins } from "@temporality/ui-core/editor";
import { systemPrefersDark } from "../../design/theme";

export function DescriptionEditor({
  markdown,
  onChange,
  placeholder,
}: {
  /** Начальный текст; смена задачи требует перемонтирования (key). */
  markdown: string;
  onChange: (value: string) => void;
  placeholder?: string;
}) {
  const [initial] = useState(markdown);
  const ref = useRef<MDXEditorMethods | null>(null);
  const [, setThemeTick] = useState(0);
  useEffect(() => {
    const observer = new MutationObserver(() => setThemeTick((tick) => tick + 1));
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    return () => observer.disconnect();
  }, []);
  const attr = document.documentElement.getAttribute("data-theme");
  const dark = attr === "dark" || (attr !== "light" && systemPrefersDark());

  return (
    <div className="task-md-editor">
      <MDXEditor
        ref={ref}
        className={dark ? "dark-theme" : "light-theme"}
        markdown={initial}
        onChange={onChange}
        placeholder={placeholder}
        plugins={artifactEditorPlugins(false)}
      />
    </div>
  );
}
