package agent

// Атрибуция коммитов на уровне харнеса (docs/git-attribution.md):
// git-идентичность инициатора задачи механически доходит до дочерних ранов
// (prompt) и до run_command (GIT_AUTHOR_/GIT_COMMITTER_ env) — мимо
// дисциплины агента.

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGitAttributionEnv(t *testing.T) {
	// Без идентичности env не добавляется.
	require.Empty(t, gitAttributionEnv(ToolRequest{}))

	// Идентичность инициатора — в обеих ролях git.
	env := gitAttributionEnv(ToolRequest{GitName: "Ruslan", GitEmail: "ruslan@directum.ru"})
	require.Contains(t, env, "GIT_AUTHOR_NAME=Ruslan")
	require.Contains(t, env, "GIT_AUTHOR_EMAIL=ruslan@directum.ru")
	require.Contains(t, env, "GIT_COMMITTER_NAME=Ruslan")
	require.Contains(t, env, "GIT_COMMITTER_EMAIL=ruslan@directum.ru")
}

func TestWithAttributionAppendsBlock(t *testing.T) {
	// Дочерний ран получает блок атрибуции механически (ResolveAgent).
	prompt := withAttribution("Сделай задачу", "Ruslan", "ruslan@directum.ru")
	require.Contains(t, prompt, "Сделай задачу")
	require.Contains(t, prompt, "Атрибуция задачи")
	require.Contains(t, prompt, "Ruslan <ruslan@directum.ru>")
	require.Contains(t, prompt, "GIT_AUTHOR_NAME")

	// Без идентичности prompt не меняется.
	require.Equal(t, "p", withAttribution("p", "", ""))
}

func TestAttributionNote(t *testing.T) {
	require.Empty(t, attributionNote(RunInput{}))
	note := attributionNote(RunInput{GitName: "Ruslan", GitEmail: "ruslan@directum.ru"})
	require.Contains(t, note, "Ruslan <ruslan@directum.ru>")
	require.Contains(t, note, "git author/committer")
}
