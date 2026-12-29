package doctest_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// publicPackages are the module's importable packages, as directories under
// the module root.
var publicPackages = []string{
	".", "client", "skills", "fastmcptest",
	"auth", "auth/authtest", "auth/ssrf",
	"store", "store/storetest", "store/file", "store/encrypted", "store/redis",
	"oauth", "oauth/providers",
	"middleware",
	"otel",
	"openapi",
	"events",
	"tasks",
	"transform",
}

// exported returns the exported identifiers that the package's non-test
// files declare, named as an Example names them (Type_Method for a
// method), each with whether it has a doc comment.
func exported(t *testing.T, dir string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, f := range parseDir(t, dir, false) {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				name := d.Name.Name
				if d.Recv != nil {
					name = receiverName(d.Recv.List[0].Type) + "_" + name
				}
				if isExported(name) && isExported(d.Name.Name) {
					names[name] = d.Doc != nil
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					documented := d.Doc != nil
					var idents []*ast.Ident
					switch s := spec.(type) {
					case *ast.TypeSpec:
						idents = []*ast.Ident{s.Name}
						documented = documented || s.Doc != nil
					case *ast.ValueSpec:
						idents = s.Names
						documented = documented || s.Doc != nil
					}
					for _, id := range idents {
						if id.IsExported() {
							names[id.Name] = documented
						}
					}
				}
			}
		}
	}
	return names
}

// receiverName returns the type name of a method receiver such as *T or
// G[T].
func receiverName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return receiverName(e.X)
	case *ast.IndexExpr:
		return receiverName(e.X)
	case *ast.IndexListExpr:
		return receiverName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return ""
}

func isExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

// examples returns the names of the Example functions in the package's
// test files.
func examples(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	for _, f := range parseDir(t, dir, true) {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Example") {
				names = append(names, fn.Name.Name)
			}
		}
	}
	return names
}

// hasExample reports whether one of the examples documents name: it is
// Example<name>, or Example<name>_<suffix> with a suffix that starts with
// a lower-case letter, as go doc pairs them.
func hasExample(examples []string, name string) bool {
	for _, e := range examples {
		rest, ok := strings.CutPrefix(e, "Example"+name)
		if ok && (rest == "" || strings.HasPrefix(rest, "_") && !isExported(rest[1:])) {
			return true
		}
	}
	return false
}

func parseDir(t *testing.T, dir string, tests bool) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") != tests {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

// TestExportedIdentifiersAreDocumented checks that every exported
// identifier has a doc comment and at least one Example, so pkg.go.dev
// shows how to use each one, and go test runs that code.
func TestExportedIdentifiersAreDocumented(t *testing.T) {
	t.Parallel()
	for _, dir := range publicPackages {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()
			exs := examples(t, dir)
			for name, documented := range exported(t, dir) {
				if !documented {
					t.Errorf("%s has no doc comment", name)
				}
				if !hasExample(exs, name) {
					t.Errorf("%s has no Example%s function", name, name)
				}
			}
		})
	}
}

func TestHasExample(t *testing.T) {
	t.Parallel()
	exs := []string{"ExampleNew", "ExampleServer_Run", "ExampleAddTool_structured", "ExampleError_Unwrap"}
	cases := []struct {
		name string
		ok   bool
	}{
		{"New", true},
		{"Server_Run", true},
		{"AddTool", true},
		{"Error_Unwrap", true},
		{"Error", false},
		{"Server", false},
		{"Run", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := hasExample(exs, c.name); got != c.ok {
				t.Errorf("hasExample = %v, want %v", got, c.ok)
			}
		})
	}
}
