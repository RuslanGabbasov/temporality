package agent

// Разбор аргумента command (activities.go stringArgs): модели регулярно шлют
// его строкой — готовой shell-строкой или JSON-кодированным массивом. Обе
// формы разворачиваются, иначе каждый такой вызов — InvalidToolArguments и
// потраченный ход (инцидент рана bgtask-7cc14e77).

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStringArgsAcceptsStringForms(t *testing.T) {
	// Каноническая форма — массив строк.
	got, err := stringArgs([]any{"bash", "-lc", "ls -la"})
	require.NoError(t, err)
	require.Equal(t, []string{"bash", "-lc", "ls -la"}, got)

	// Shell-строка (с &&, |, кавычками) — исполняется как bash -lc.
	got, err = stringArgs("git remote -v && echo '---' | head -5")
	require.NoError(t, err)
	require.Equal(t, []string{"bash", "-lc", "git remote -v && echo '---' | head -5"}, got)

	// Двойное кодирование: строка целиком — JSON-массив строк.
	got, err = stringArgs(`["bash", "-lc", "env | grep SECRET"]`)
	require.NoError(t, err)
	require.Equal(t, []string{"bash", "-lc", "env | grep SECRET"}, got)

	// Пустое значение — внятная ошибка.
	_, err = stringArgs("   ")
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty")

	// Другой тип и нестроковый элемент массива — ошибка с подсказкой формы.
	_, err = stringArgs(42)
	require.Error(t, err)
	require.Contains(t, err.Error(), "JSON array of strings")
	_, err = stringArgs([]any{"bash", 42})
	require.Error(t, err)
	require.Contains(t, err.Error(), "JSON array of strings")
}
