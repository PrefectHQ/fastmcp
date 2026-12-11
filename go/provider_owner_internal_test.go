package fastmcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// wrappingProviders returns the types in this package that serve tools
// (they have or embed a CallTool method) on behalf of another provider or server
// (they have a field of type Provider or *Server), and the types that
// have a toolOwner method.
func wrappingProviders(t *testing.T) (wrappers, owners []string) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	callers := map[string]bool{}
	holders := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Recv != nil && (n.Name.Name == "CallTool" || n.Name.Name == "toolOwner") {
					recv := strings.TrimPrefix(types(n.Recv.List[0].Type), "*")
					if n.Name.Name == "CallTool" {
						callers[recv] = true
					} else {
						owners = append(owners, recv)
					}
				}
			case *ast.TypeSpec:
				if s, ok := n.Type.(*ast.StructType); ok {
					for _, field := range s.Fields.List {
						ft := types(field.Type)
						if ft == "Provider" || ft == "*Server" {
							holders[n.Name.Name] = true
						}
						// An embedded Provider brings its CallTool along.
						if ft == "Provider" && field.Names == nil {
							callers[n.Name.Name] = true
						}
					}
				}
			}
			return true
		})
	}
	for name := range holders {
		if callers[name] {
			wrappers = append(wrappers, name)
		}
	}
	return wrappers, owners
}

// types returns the source text of a simple type expression.
func types(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return "*" + types(e.X)
	}
	return ""
}

// ToolProvider follows a tool through every provider that serves another's
// tools, so each one has to say which provider it serves a tool from. A
// wrapper without toolOwner hides the provider from extensions, such as
// the tasks extension asking whether the provider forbids tasks.
func TestEveryProviderThatServesOtherProvidersToolsSaysWhoseTheyAre(t *testing.T) {
	t.Parallel()
	wrappers, owners := wrappingProviders(t)

	for _, w := range wrappers {
		if !slices.Contains(owners, w) {
			t.Errorf("%s serves another provider's tools but has no toolOwner method", w)
		}
	}
	if len(wrappers) < 3 {
		t.Fatalf("found only %q, so the search is broken", wrappers)
	}
	// A provider's transforms rename its tools, so ToolProvider has to see
	// through them as it sees through a rename.
	if !slices.Contains(wrappers, "transformedProvider") {
		t.Errorf("found %q, without transformedProvider, so the search is broken", wrappers)
	}
}
