// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { act } from "react";
import { createRoot } from "react-dom/client";

import { MockDesktopClient } from "../api/mock";
import { setDesktopClient } from "../api/client";
import { Markdown } from "./Markdown";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function render(content: string): string {
  return renderToStaticMarkup(<Markdown content={content} />);
}

describe("Markdown", () => {
  it("renders headings, lists and paragraphs", () => {
    const html = render("# Заголовок\n\n- первый\n- второй\n\nАбзац.");
    expect(html).toContain("<h1>Заголовок</h1>");
    expect(html).toContain("<li>первый</li>");
    expect(html).toContain("<p>Абзац.</p>");
  });

  it("renders fenced code blocks and inline code", () => {
    const html = render("Вызов `api()`:\n\n```rust\nfn main() {}\n```");
    const text = html.replace(/<[^>]*>/g, "");
    expect(html).toContain("<pre>");
    expect(html).toContain("hljs-keyword"); // блоки кода подсвечиваются
    expect(text).toContain("fn main() {}");
    expect(html).toContain("<code>api()</code>");
  });

  it("renders gfm tables", () => {
    const html = render("| A | B |\n|---|---|\n| 1 | 2 |");
    expect(html).toContain("<table>");
    expect(html).toContain("<th>A</th>");
    expect(html).toContain("<td>1</td>");
  });

  it("прокручивает широкие таблицы в общей обёртке, а не выпирает наружу", () => {
    const html = render("| A | B |\n|---|---|\n| 1 | 2 |");
    // Таблица — внутри скролл-обёртки (общий MarkdownTable, ui-core).
    expect(html).toContain('class="artifact-table-wrap"');
    expect(html.indexOf("artifact-table-wrap")).toBeLessThan(html.indexOf("<table>"));
  });

  it("opens links in a new window and keeps text intact", () => {
    const html = render("См. [документацию](https://example.com/docs).");
    expect(html).toContain('href="https://example.com/docs"');
    expect(html).toContain('target="_blank"');
    expect(html).toContain("документацию");
  });

  it("keeps storage links and marks them as storage chips", () => {
    const html = render("Забрал [отчёт](storage://omni/workspace/reports/report.md).");
    // react-markdown вырезает неизвестные схемы: ссылка обязана дожить до DOM
    // со своим href и чип-классом, иначе агент не сможет показать файл.
    expect(html).toContain('href="storage://omni/workspace/reports/report.md"');
    expect(html).toContain('class="storage-link"');
    expect(html).toContain("отчёт");
  });

  it("passes storage links to the callback instead of navigating", () => {
    let received: { project?: string; area: string; path: string } | null = null;
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      act(() => {
        root.render(
          <Markdown
            content={"Готов [архив](storage://omni/cache/superapp)."}
            onStorageRef={(ref) => {
              received = ref;
            }}
          />,
        );
      });
      const link = container.querySelector("a.storage-link");
      expect(link).not.toBeNull();
      act(() => {
        link!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      });
      expect(received).toEqual({ project: "omni", area: "cache", path: "superapp" });
    } finally {
      act(() => root.unmount());
      container.remove();
    }
  });

  it("renders streamed partial markdown without crashing", () => {
    const html = render("Отвечаю...\n\n```js\nconst partial = tr");
    const text = html.replace(/<[^>]*>/g, "");
    expect(text).toContain("Отвечаю");
    expect(text).toContain("const partial = tr");
  });

  it("renders mermaid blocks as diagram slots, not code", () => {
    const html = render("До\n\n```mermaid\ngraph TD; A-->B\n```\n\nПосле");
    expect(html).not.toContain("graph TD"); // исходник не показывается как код
    expect(html).toContain("muted"); // слот диаграммы (рендер — эффект, в SSR пустой)
  });

  it("keeps artifact: links in-app and anchors for in-document jumps", () => {
    const html = render("См. [спецификацию](artifact:art-1) и [установку](#setup).");
    expect(html).toContain('href="artifact:art-1"');
    expect(html).toContain('href="#setup"');
    expect(html).not.toContain('href="artifact:art-1" target="_blank"');
  });

  it("separates a blockquote from a following table so the table renders", () => {
    const html = render("> цитата\n| A |\n|---|\n| 1 |");
    expect(html).toContain("<table>");
  });

  it("renders presentation fences as live blocks, not code", () => {
    // Артефакты хранят презентации ```presentation-fence'ом с IR-JSON
    // (docs/presentation-engine.md): рендер — общий PresentationView ui-core.
    const doc = { title: "Итоги", content: [{ type: "heading", content: "План", props: { level: 2 } }] };
    const fence = "```presentation\n" + JSON.stringify(doc) + "\n```";
    const html = render(`До\n\n${fence}\n\nПосле`);
    expect(html).toContain("presentation-view");
    expect(html).toContain("presentation-heading");
    expect(html).toContain("План");
    // Проза вокруг блока живёт обычным markdown-рендером.
    expect(html).toContain("<p>До</p>");
    expect(html).toContain("<p>После</p>");
    // Презентация — НЕ потомок .markdown: селекторы `.markdown h1/code/table`
    // перебивали типографику presentation.css («неправильные шрифты»);
    // обёртка сегментов — markdown-blocks, проза — вложенные .markdown.
    expect(html).toContain('class="markdown-blocks"');
    expect(html).not.toContain('<div class="markdown"><div class="presentation-view"');
  });

  it("keeps a broken presentation fence visible as plain markdown", () => {
    // Битый JSON не должен исчезать: fence остаётся видимым текстом
    // (docs/presentation-engine.md — honest text fallback).
    const html = render("До\n\n```presentation\n{not json\n```\n\nПосле");
    const text = html.replace(/<[^>]*>/g, "");
    expect(text).toContain("{not json");
    expect(html).not.toContain("presentation-view");
  });

  it("keeps external images and unresolved workspace paths as-is", () => {
    // Внешний src WebView грузит сам; путь без проекта остаётся видимым
    // (honest fallback веба), а не молча исчезает.
    const html = render("![](https://example.com/x.png)\n\n![скрин](/workspace/out/pic.png)");
    expect(html).toContain('src="https://example.com/x.png"');
    expect(html).toContain('src="/workspace/out/pic.png"');
    expect(html).not.toContain("data:image");
  });

  it("loads /workspace images through the kernel storage when the project is known", async () => {
    const client = new MockDesktopClient();
    const calls: Array<{ cmd: string; args: Record<string, unknown> }> = [];
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      calls.push({ cmd, args: args ?? {} });
      if (cmd === "storage_read_file") {
        return { path: "out/pic.png", mime_type: "image/png", size: 3, base64: "AAA" } as T;
      }
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    setDesktopClient(client);
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      await act(async () => {
        root.render(<Markdown content="![скрин](/workspace/out/pic.png)" project="omni" />);
      });
      await act(async () => {
        await new Promise((resolve) => setTimeout(resolve, 15));
      });
      const img = container.querySelector("img") as HTMLImageElement | null;
      expect(img, "картинка загрузилась из хранилища").not.toBeNull();
      expect(img!.getAttribute("src")).toBe("data:image/png;base64,AAA");
      const call = calls.find((c) => c.cmd === "storage_read_file");
      expect(call?.args).toMatchObject({ project_id: "omni", area: "workspace", path: "out/pic.png" });
    } finally {
      act(() => root.unmount());
      container.remove();
      setDesktopClient(null);
    }
  });

  it("resolves web file-URLs (/kernel-api/v1/workspace/projects/…) to storage reads", async () => {
    // Файл-ссылка веба несёт проект в адресе — проект артефакта не нужен.
    const client = new MockDesktopClient();
    const calls: Array<{ cmd: string; args: Record<string, unknown> }> = [];
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      calls.push({ cmd, args: args ?? {} });
      if (cmd === "storage_read_file") {
        return { path: "out/plan.png", mime_type: "image/jpeg", size: 3, base64: "BBB" } as T;
      }
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    setDesktopClient(client);
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      await act(async () => {
        root.render(
          <Markdown content={"![план](/kernel-api/v1/workspace/projects/p-1/files?path=out%2Fplan.png)"} />,
        );
      });
      await act(async () => {
        await new Promise((resolve) => setTimeout(resolve, 15));
      });
      const img = container.querySelector("img") as HTMLImageElement | null;
      expect(img, "картинка по файл-URL загрузилась").not.toBeNull();
      expect(img!.getAttribute("src")).toBe("data:image/jpeg;base64,BBB");
      const call = calls.find((c) => c.cmd === "storage_read_file");
      expect(call?.args).toMatchObject({ project_id: "p-1", area: "workspace", path: "out/plan.png" });
    } finally {
      act(() => root.unmount());
      container.remove();
      setDesktopClient(null);
    }
  });

  it("loads /workspace images inside presentation fences through the project", async () => {
    // Кейс артефакта-презентации: картинки лежат в IR (image-gallery items[].src).
    // ui-core прокидывает project из PresentationView до слота Image — без этого
    // проект не доходит и /workspace/… остаётся сырым путём («не загружаются»).
    const client = new MockDesktopClient();
    const calls: Array<{ cmd: string; args: Record<string, unknown> }> = [];
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      calls.push({ cmd, args: args ?? {} });
      if (cmd === "storage_read_file") {
        return { path: "uploads/slide.png", mime_type: "image/png", size: 3, base64: "CCC" } as T;
      }
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    setDesktopClient(client);
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const doc = {
      title: "Стратегия",
      content: [
        {
          type: "image-gallery",
          props: { columns: 3 },
          items: [{ src: "/workspace/uploads/slide.png", alt: "Слайд 1" }],
        },
      ],
    };
    try {
      await act(async () => {
        root.render(<Markdown content={"```presentation\n" + JSON.stringify(doc) + "\n```"} project="omni" />);
      });
      await act(async () => {
        await new Promise((resolve) => setTimeout(resolve, 15));
      });
      const img = container.querySelector(".presentation-gallery img") as HTMLImageElement | null;
      expect(img, "картинка галереи презентации загрузилась").not.toBeNull();
      expect(img!.getAttribute("src")).toBe("data:image/png;base64,CCC");
      const call = calls.find((c) => c.cmd === "storage_read_file");
      expect(call?.args).toMatchObject({ project_id: "omni", area: "workspace", path: "uploads/slide.png" });
    } finally {
      act(() => root.unmount());
      container.remove();
      setDesktopClient(null);
    }
  });
});
