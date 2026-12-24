/**
 * Семантика перехода «к артефакту»: живая доставка слушателям + отложенная
 * копия для экрана, смонтированного после события (оболочка переключает
 * раздел асинхронно, поэтому без буфера выбор артефакта терялся).
 */

import { describe, expect, it, vi } from "vitest";

import { consumeArtifactJump, onArtifactJump, requestArtifactJump } from "./navigation";

describe("artifact navigation", () => {
  it("уведомляет слушателей и откладывает переход", () => {
    const listener = vi.fn();
    const unsubscribe = onArtifactJump(listener);
    requestArtifactJump({ artifactId: "art-1" });

    expect(listener).toHaveBeenCalledWith({ artifactId: "art-1" });
    expect(consumeArtifactJump()).toEqual({ artifactId: "art-1" });
    unsubscribe();
  });

  it("consume забирает отложенный переход однократно", () => {
    requestArtifactJump({ artifactId: "art-2" });
    expect(consumeArtifactJump()).toEqual({ artifactId: "art-2" });
    expect(consumeArtifactJump()).toBeUndefined();
  });

  it("без слушателей переход всё равно откладывается", () => {
    requestArtifactJump({ artifactId: "art-3" });
    expect(consumeArtifactJump()).toEqual({ artifactId: "art-3" });
  });

  it("отписка прекращает живую доставку, но не буфер", () => {
    const listener = vi.fn();
    const unsubscribe = onArtifactJump(listener);
    unsubscribe();
    requestArtifactJump({ artifactId: "art-4" });
    expect(listener).not.toHaveBeenCalled();
    expect(consumeArtifactJump()).toEqual({ artifactId: "art-4" });
  });

  it("повторный переход затирает предыдущий отложенный", () => {
    requestArtifactJump({ artifactId: "art-5a" });
    requestArtifactJump({ artifactId: "art-5b" });
    expect(consumeArtifactJump()).toEqual({ artifactId: "art-5b" });
  });
});
