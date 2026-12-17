package main

// Атомарная проверка полномочий перед фактическим созданием tool request
// (docs/uee-execution-control-fixes.md §4): между авторизацией операции и
// запуском пользователь может отозвать мандат — операция не должна начаться
// по устаревшему разрешению. Механизм — fenced-вставка: строка мандата
// блокируется FOR UPDATE, отзыв (UPDATE той же строки) сериализуется с
// созданием; приоритет всегда у команды управления (§4.2). Реестры без
// fenced-поверхности (in-memory фейки) работают как раньше.

import (
	"context"

	"github.com/temporality-project/temporality/workspace"
)

// executionToolRequestFence — fenced-создание tool request (реализация —
// *workspace.Store.CreateToolRequestUnderMandate).
type executionToolRequestFence interface {
	CreateToolRequestUnderMandate(ctx context.Context, req workspace.DesktopToolRequest, mandateID string) (bool, string, error)
}

// desktopFenceInsertToolRequest создаёт tool request под действующим
// мандатом. ok=false, reason != "" — операция отклонена (мандат/Run/среда
// изменились с момента авторизации); ok=false, reason == "" — идемпотентный
// повтор уже существующего запроса.
func desktopFenceInsertToolRequest(ctx context.Context, runtime desktopRuntimeStore, row workspace.DesktopToolRequest, mandateID string) (bool, string, error) {
	if mandateID != "" {
		if fence, ok := runtime.(executionToolRequestFence); ok {
			return fence.CreateToolRequestUnderMandate(ctx, row, mandateID)
		}
	}
	ok, err := runtime.InsertToolRequest(ctx, row)
	return ok, "", err
}
