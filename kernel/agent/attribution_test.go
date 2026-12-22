package agent

// Проброска инициатора задачи (docs/user-attributes.md): модель видит id
// пользователя, на которого работает, и получает его сведения тулом
// user_info — без угадывания и лишних вопросов человеку.

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInterlocutorBlockCarriesUser(t *testing.T) {
	// Корневой ран: имя, роль, id инициатора и подсказка про user_info.
	block := interlocutorBlock(RunInput{
		ActorID: "user-42", ActorName: "Ruslan Gabbasov", ActorRole: "admin",
	})
	require.Contains(t, block, "Ruslan Gabbasov (admin)")
	require.Contains(t, block, "user user-42")
	require.Contains(t, block, "user_info")
	require.Contains(t, block, "attributes")

	// Дочерний ран (делегирование): заказчик работы — тот же инициатор.
	child := interlocutorBlock(RunInput{
		ActorID: "user-42", ActorName: "Ruslan Gabbasov", ParentRunID: "run-1/delegate/01",
	})
	require.Contains(t, child, "## Work requester")
	require.Contains(t, child, "user user-42")
	require.Contains(t, child, "user_info")

	// Имя не разрешилось (триггер/агент) — блока нет: неверная идентичность
	// хуже отсутствующей.
	require.Empty(t, interlocutorBlock(RunInput{ActorID: "trigger-1"}))

	// Без актора (триггер) блока нет.
	require.Empty(t, interlocutorBlock(RunInput{}))
}

func TestInitiatorNote(t *testing.T) {
	// Ответы plan/delegate напоминают о заказчике и туле сведений.
	note := initiatorNote(RunInput{ActorID: "user-42"})
	require.Contains(t, note, "user-42")
	require.Contains(t, note, "user_info")

	// Ран без пользовательского инициатора — без напоминания.
	require.Empty(t, initiatorNote(RunInput{}))
}
