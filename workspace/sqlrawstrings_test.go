package workspace

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Raw string literals in this package are almost exclusively SQL handed to
// Postgres, which knows only -- and /* */ comments. A Go-style // line
// inside the literal compiles fine but is a syntax error on EVERY execution —
// one such comment in supervisorCaseUpsertSQL stalled the whole verdict→case
// sync for a week (the 2026-11-27 freeze: every family facet read
// «молчит с …» while verdicts kept publishing) because nothing ever executed
// the statement in a unit test. This lint catches the class at go test time.
func TestNoGoCommentsInRawStrings(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)

	fset := token.NewFileSet()
	for _, name := range files {
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		parsed, err := parser.ParseFile(fset, name, src, 0)
		require.NoError(t, err)
		for _, decl := range parsed.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range genDecl.Specs {
				for _, lit := range rawStringLiterals(spec) {
					for i, line := range strings.Split(strings.Trim(lit.Value, "`"), "\n") {
						require.NotRegexp(t, `^\s*//`,
							line, "%s: Go-style comment inside a raw string literal (line %d of the literal) — Postgres rejects //", name, i+1)
					}
				}
			}
		}
	}
}

// rawStringLiterals collects backtick string literals from one declaration:
// const blocks, single consts and var declarations.
func rawStringLiterals(spec ast.Spec) []*ast.BasicLit {
	var literals []*ast.BasicLit
	ast.Inspect(spec, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && len(lit.Value) > 0 && lit.Value[0] == '`' {
			literals = append(literals, lit)
		}
		return true
	})
	return literals
}
