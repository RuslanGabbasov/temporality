import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { MarkdownTable } from "./markdown";

describe("MarkdownTable", () => {
  it("обёртывает таблицу в скролл-контейнер artifact-table-wrap", () => {
    const html = renderToStaticMarkup(
      <MarkdownTable>
        <tbody>
          <tr>
            <td>широкая ячейка</td>
          </tr>
        </tbody>
      </MarkdownTable>,
    );
    expect(html).toContain('class="artifact-table-wrap"');
    expect(html.indexOf("artifact-table-wrap")).toBeLessThan(html.indexOf("<table"));
    expect(html).toContain("широкая ячейка");
  });

  it("прокидывает атрибуты таблицы наружу обёртки", () => {
    const html = renderToStaticMarkup(
      <MarkdownTable className="presentation-table">
        <tbody>
          <tr>
            <td>1</td>
          </tr>
        </tbody>
      </MarkdownTable>,
    );
    expect(html).toContain('<table class="presentation-table">');
  });
});
