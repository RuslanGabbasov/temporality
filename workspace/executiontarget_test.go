package workspace

// Нормализация корневого пути рабочей области (§2.2, §8.2): относительный
// путь без ведущего слэша никогда не совпадёт с путями операций — граница
// политики молча не работала бы.

import "testing"

func TestNormalizeWorkspaceRootPath(t *testing.T) {
	cases := map[string]string{
		"":            "",
		"/srv/app":    "/srv/app",
		"/srv/app/":   "/srv/app/",
		"home/vm-op/": "/home/vm-op/",
		"home/vm-op":  "/home/vm-op",
		"  home/x  ":  "/home/x",
		`C:\app`:      `C:\app`,
		`\\share\app`: `\\share\app`,
		"~/projects":  "~/projects",
	}
	for in, want := range cases {
		if got := normalizeWorkspaceRootPath(in); got != want {
			t.Errorf("normalizeWorkspaceRootPath(%q) = %q, want %q", in, got, want)
		}
	}
}
