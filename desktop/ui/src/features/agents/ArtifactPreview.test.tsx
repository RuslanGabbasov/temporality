/**
 * Предпросмотр артефактов: выбор рендера по mime (markdown / текст /
 * изображение / бинарный base64) и SSR-рендер тела документа.
 */

import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

import type { Artifact } from "../../api/types";
import { ArtifactBody, previewKind } from "./ArtifactPreview";

function artifact(overrides: Partial<Artifact> = {}): Artifact {
  return {
    id: "art-1",
    kind: "document",
    title: "Документ",
    mime_type: "text/markdown",
    created_at: "2026-12-07T10:00:00Z",
    current_version: "v1",
    versions: [{ id: "v1", version: 1, created_at: "2026-12-07T10:00:00Z" }],
    review_state: "pending",
    ...overrides,
  };
}

function renderBody(candidate: Artifact, content: string): string {
  return renderToStaticMarkup(<ArtifactBody artifact={candidate} content={content} />);
}

describe("previewKind", () => {
  it("maps mime types to render modes", () => {
    expect(previewKind("text/markdown", "doc").kind).toBe("markdown");
    expect(previewKind(undefined, "doc").kind).toBe("markdown");
    expect(previewKind("text/plain", "log").kind).toBe("text");
    expect(previewKind("application/json", "data").kind).toBe("text");
    expect(previewKind("image/png", "shot").kind).toBe("image");
    expect(previewKind("image/jpeg", "shot").mime).toBe("image/jpeg");
  });

  it("restores the image mime of base64 binaries from the file extension", () => {
    expect(previewKind("application/octet-stream-base64", "photo.PNG")).toEqual({
      kind: "image",
      mime: "image/png",
    });
    expect(previewKind("application/octet-stream-base64", "scheme.svg")).toEqual({
      kind: "image",
      mime: "image/svg+xml",
    });
  });

  it("falls back to binary for base64 payloads without an image extension", () => {
    expect(previewKind("application/octet-stream-base64", "archive.zip").kind).toBe("binary");
  });
});

describe("ArtifactBody", () => {
  it("renders markdown content as formatted html", () => {
    const html = renderBody(artifact(), "# Итог\n\n**Жирный** текст.");
    expect(html).toContain("<h1>Итог</h1>");
    expect(html).toContain("<strong>Жирный</strong>");
  });

  it("renders plain text in a preformatted block", () => {
    const html = renderBody(artifact({ mime_type: "text/plain", title: "log.txt" }), "строка 1\nстрока 2");
    expect(html).toContain("<pre");
    expect(html).toContain("строка 1");
    expect(html).not.toContain("<h1>");
  });

  it("renders image payloads as a base64 data url", () => {
    const html = renderBody(artifact({ mime_type: "image/png", title: "shot.png" }), "QUJDRA==");
    expect(html).toContain('src="data:image/png;base64,QUJDRA=="');
    expect(html).toContain('alt="shot.png"');
  });

  it("renders base64 binary images restored from the extension", () => {
    const html = renderBody(
      artifact({ mime_type: "application/octet-stream-base64", title: "diagram.svg" }),
      "PHN2Zz48L3N2Zz4=",
    );
    expect(html).toContain('src="data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="');
  });

  it("does not pretend to preview non-image binaries", () => {
    const html = renderBody(
      artifact({ mime_type: "application/octet-stream-base64", title: "archive.zip" }),
      "UEsDBA==",
    );
    expect(html).not.toContain("<img");
    expect(html).not.toContain("<pre");
    expect(html).toContain("muted");
  });

  it("renders json payloads as text, not markdown", () => {
    const html = renderBody(artifact({ mime_type: "application/json" }), '{"a": 1}');
    expect(html).toContain("<pre");
    expect(html).toContain("hljs-attr");
    expect(html).toContain("hljs-number");
    expect(html).not.toContain("<h1>");
  });
});
