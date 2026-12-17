/**
 * Панель «Учётные данные» (§9): метаданные без значений, ввод значения —
 * один раз, write-only. Рендер в строки — по образцу TargetsScreen.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import { setLocale } from "../../i18n";
import { CredentialsPanel, SecretCreateFields } from "./CredentialsPanel";

describe("SecretCreateFields (§9.1)", () => {
  it("значение вводится один раз и с предупреждением write-only", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(SecretCreateFields, {
        name: "",
        description: "",
        value: "",
        onChange: () => {},
      }),
    );
    expect(html).toContain("Значение (ключ или пароль)");
    expect(html).toContain("больше не отображается");
    // Многострочный ввод — PEM-ключи содержат переводы строк.
    expect(html).toContain("<textarea");
    expect(html).not.toContain('type="password"');
  });
});

describe("CredentialsPanel (§9)", () => {
  it("первый рендер: заголовок, назначение и создание записи", () => {
    setLocale("ru");
    const html = renderToString(createElement(CredentialsPanel));
    expect(html).toContain("Учётные данные");
    expect(html).toContain("Credential Broker");
    expect(html).toContain("Добавить");
  });
});
