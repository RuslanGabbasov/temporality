/**
 * Error Model (docs/web-desktop-parity.md §5, §8.4): типизированные коды
 * (stale_request, unauthorized, …) из всех серверных конвертов + локализуемые
 * сообщения RU/EN.
 */

import { describe, expect, it } from "vitest";

import {
  ERROR_CODE_LABELS,
  clientErrorFromException,
  describeError,
  errorLabel,
  isStaleRequest,
  parseErrorBody,
  parseErrorResponse,
} from "./errors";

describe("parseErrorBody", () => {
  it("конверт с code и state (устаревший запрос HITL)", () => {
    const error = parseErrorBody(409, JSON.stringify({
      error: "stale_request: the request is already decided",
      code: "stale_request",
      state: "decided",
      request_id: "ask-1",
    }));
    expect(error.code).toBe("stale_request");
    expect(error.state).toBe("decided");
    expect(error.message).toBe("the request is already decided");
    expect(error.status).toBe(409);
    expect(isStaleRequest(error)).toBe(true);
  });

  it("код-префикс из desktopAPIError без отдельного поля code", () => {
    const error = parseErrorResponse(422, JSON.stringify({ error: "payload_mismatch: payload_hash does not match" }));
    expect(error.code).toBe("payload_mismatch");
    expect(error.message).toBe("payload_hash does not match");
  });

  it("конверт {code,message} (desktopAPIError целиком)", () => {
    const error = parseErrorBody(403, { code: "unauthorized", message: "request has no user identity" });
    expect(error.code).toBe("unauthorized");
    expect(error.message).toBe("request has no user identity");
    expect(error.retryable).toBe(false);
  });

  it("простой конверт {error} без кода — код из HTTP-статуса", () => {
    expect(parseErrorBody(404, JSON.stringify({ error: "workspace: not found" })).code).toBe("not_found");
    expect(parseErrorBody(409, JSON.stringify({ error: "the request is already decided" })).code).toBe("conflict");
    expect(parseErrorBody(500, JSON.stringify({ error: "boom" })).code).toBe("server_error");
    // 410 Gone — устаревшая команда, даже без кода в теле.
    expect(parseErrorBody(410, JSON.stringify({ error: "gone" })).code).toBe("stale_request");
    expect(parseErrorBody(422, JSON.stringify({ error: "bad form values" })).code).toBe("validation");
    expect(parseErrorBody(401, "").code).toBe("unauthorized");
  });

  it("неизвестный код сохраняется в rawCode, словарь остаётся закрытым", () => {
    const error = parseErrorBody(409, JSON.stringify({ error: "quantum_race: state flipped", code: "quantum_race" }));
    expect(error.code).toBe("conflict");
    expect(error.rawCode).toBe("quantum_race");
  });

  it("пустое и невалидное тело не рушат разбор", () => {
    expect(parseErrorBody(500, "").code).toBe("server_error");
    expect(parseErrorBody(500, "{not json").code).toBe("server_error");
    expect(parseErrorBody(400, "plain text failure").message).toBe("plain text failure");
    expect(parseErrorBody(400, "validation: bad input").code).toBe("validation");
  });
});

describe("clientErrorFromException", () => {
  it("сетевой сбой и таймаут отделены от ошибок операции (§5.3)", () => {
    expect(clientErrorFromException(new TypeError("Failed to fetch")).code).toBe("network_error");
    const timeout = clientErrorFromException(new DOMException("aborted", "AbortError"));
    expect(timeout.code).toBe("timeout");
    expect(timeout.retryable).toBe(true);
  });
});

describe("локализация", () => {
  it("каждый код словаря имеет лейблы RU/EN", () => {
    for (const code of Object.keys(ERROR_CODE_LABELS)) {
      expect(ERROR_CODE_LABELS[code as keyof typeof ERROR_CODE_LABELS].ru.length, code).toBeGreaterThan(0);
      expect(ERROR_CODE_LABELS[code as keyof typeof ERROR_CODE_LABELS].en.length, code).toBeGreaterThan(0);
    }
  });

  it("describeError даёт заголовок по коду + деталь сервера", () => {
    const error = parseErrorBody(409, JSON.stringify({ error: "stale_request: the request is already decided", code: "stale_request" }));
    expect(errorLabel("stale_request", "ru")).toBe("Запрос устарел и больше не действует");
    expect(describeError(error, "ru")).toContain("Запрос устарел");
    expect(describeError(error, "ru")).toContain("the request is already decided");
    expect(describeError(error, "en")).toContain("stale");
    expect(errorLabel("whatever", "en")).toBe("Unknown error");
  });
});
