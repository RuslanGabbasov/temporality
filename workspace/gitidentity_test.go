package workspace

// Git-идентичность пользователя (docs/git-attribution.md): атрибуты
// git.name/git.email с фолбэком на name/email профиля.

import "testing"

func TestUserGitIdentity(t *testing.T) {
	// Атрибуты перекрывают имя/email профиля.
	u := User{
		Name: "Ruslan Gabbasov", Email: "ruslan@example.com",
		Attributes: map[string]string{"git.name": "Ruslan Gabbasov (work)", "git.email": "ruslan@directum.ru"},
	}
	name, email := u.GitIdentity()
	if name != "Ruslan Gabbasov (work)" || email != "ruslan@directum.ru" {
		t.Fatalf("git identity: got %q <%s>", name, email)
	}

	// Без атрибутов — фолбэк на профиль.
	u = User{Name: "Анна", Email: "anna@example.com"}
	name, email = u.GitIdentity()
	if name != "Анна" || email != "anna@example.com" {
		t.Fatalf("fallback identity: got %q <%s>", name, email)
	}

	// Атрибут с пробелом не считается заданным.
	u = User{Name: "Анна", Email: "anna@example.com", Attributes: map[string]string{"git.name": "  "}}
	name, _ = u.GitIdentity()
	if name != "Анна" {
		t.Fatalf("blank attribute must fall back: got %q", name)
	}
}
