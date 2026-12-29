/**
 * Маппинг события трейса на запрос превью — общий контракт web и desktop.
 * Картинки в describe-only режиме это единственная визуальная запись того,
 * что агент реально увидел, поэтому связка «событие → запрос» закреплена
 * тестами: сломается она — превью молча исчезнет в обоих клиентах.
 */

import { describe, expect, it } from "vitest";

import { tracePreviewKey, tracePreviewOf } from "./preview";

describe("tracePreviewOf: сохранённые картинки трассы", () => {
  const run = "run-42";

  it("tool.completed с images даёт запрос trace-image", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: {
        tool: "browser",
        output: "image attached: image/png 1568x882 … [describe-only mode …]",
        images: [{ name: "frame-1call-7-0.png", mime_type: "image/png", width: 1568, height: 882, bytes: 74666 }],
      },
    });
    expect(request).toEqual({
      kind: "trace-image",
      run,
      images: [{ name: "frame-1call-7-0.png", mime_type: "image/png", width: 1568, height: 882, bytes: 74666 }],
    });
  });

  it("сохранённые originals важнее пути рабочего файла того же тула", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: {
        tool: "view_image",
        arguments: '{"path":"/workspace/shot.png"}',
        images: [{ name: "op-0.png" }],
      },
    });
    expect(request?.kind).toBe("trace-image");
  });

  it("на tool.started картинок ещё нет — originals появляются с завершением", () => {
    const request = tracePreviewOf({
      type: "tool.started",
      context: { run },
      data: { tool: "browser", arguments: '{"action":"screenshot"}', images: [{ name: "op-0.png" }] },
    });
    expect(request).toBeNull();
  });

  it("старые события view_image без refs берут путь рабочего файла", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: { tool: "view_image", arguments: '{"path":"/workspace/shot.png"}' },
    });
    expect(request).toEqual({ kind: "image", path: "shot.png" });
  });

  it("битые ссылки отбрасываются вместо сломанного превью", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: { tool: "browser", images: [{ mime_type: "image/png" }, "garbage", { name: "" }] },
    });
    expect(request).toBeNull();
  });

  it("без id рана endpoint картинок не адресуется", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      data: { tool: "browser", images: [{ name: "op-0.png" }] },
    });
    expect(request).toBeNull();
  });

  it("write_file сохраняет фрагмент файла", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: { tool: "write_file", arguments: '{"path":"a.txt","content":"hello"}' },
    });
    expect(request).toEqual({ kind: "file", path: "a.txt", content: "hello" });
  });

  it("edit_file берёт new_string, когда content нет", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: { tool: "edit_file", arguments: '{"path":"a.txt","new_string":"patched"}' },
    });
    expect(request).toEqual({ kind: "file", path: "a.txt", content: "patched" });
  });

  it("десктопный tool.running (склеенный старт) тоже даёт превью по пути", () => {
    const request = tracePreviewOf({
      type: "tool.running",
      context: { run },
      data: { tool: "view_image", arguments: '{"path":"/workspace/shot.png"}' },
    });
    expect(request).toEqual({ kind: "image", path: "shot.png" });
  });

  it("прочие события трейса превью не строят", () => {
    expect(tracePreviewOf({ type: "model.completed", data: { tool: "view_image" } })).toBeNull();
    expect(tracePreviewOf({ type: "tool.failed", context: { run }, data: { tool: "view_image", arguments: '{"path":"a.png"}' } })).toBeNull();
  });

  it("невалидный JSON аргументов не роняет разбор", () => {
    const request = tracePreviewOf({
      type: "tool.completed",
      context: { run },
      data: { tool: "view_image", arguments: '{"path":"a.png"' },
    });
    expect(request).toBeNull();
  });
});

describe("tracePreviewKey", () => {
  it("ключ отличает картинки друг от друга и стабилен для одного запроса", () => {
    const first = tracePreviewOf({
      type: "tool.completed",
      context: { run: "r" },
      data: { tool: "view_image", arguments: '{"path":"a.png"}' },
    });
    const second = tracePreviewOf({
      type: "tool.completed",
      context: { run: "r" },
      data: { tool: "view_image", arguments: '{"path":"b.png"}' },
    });
    expect(first).not.toBeNull();
    expect(tracePreviewKey(first!)).not.toBe(tracePreviewKey(second!));
    expect(tracePreviewKey(first!)).toBe(tracePreviewKey(first!));
  });
});
