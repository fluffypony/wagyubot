package outside

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// ways are the names in other packages that open a connection or look up a host.
var ways = map[string]*regexp.Regexp{
	"net":                          regexp.MustCompile(`^(Dial|Lookup|Resolve|DefaultResolver)`),
	"net/http":                     regexp.MustCompile(`^(Get|Head|Post|PostForm|Client|DefaultClient|Transport|DefaultTransport)$`),
	"net/rpc":                      regexp.MustCompile(`^Dial`),
	"net/smtp":                     regexp.MustCompile(``),
	"crypto/tls":                   regexp.MustCompile(`^(Dial|Client$)`),
	"github.com/coder/websocket":   regexp.MustCompile(`^Dial$`),
	"golang.org/x/net/proxy":       regexp.MustCompile(``),
	"golang.org/x/net/websocket":   regexp.MustCompile(``),
	"golang.org/x/net/http2":       regexp.MustCompile(``),
	"github.com/quic-go/quic-go":   regexp.MustCompile(``),
	"golang.org/x/crypto/ssh":      regexp.MustCompile(``),
	"google.golang.org/grpc":       regexp.MustCompile(``),
	"github.com/gorilla/websocket": regexp.MustCompile(``),
}

// Every connection to the internet starts in this package, so that it asks no host that
// nobody named. A new way around it fails here. internal/client asks only the bot on this
// computer, and internal/fakehl stands in for the exchange in tests.
func TestTheOnlyWayToTheInternet(t *testing.T) {
	root, files := filepath.Join("..", ".."), 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		at, _ := filepath.Rel(root, path)
		at = filepath.ToSlash(at)
		switch {
		case err != nil:
			return err
		case d.IsDir() && (at == "internal/outside" || at == "internal/client" || at == "internal/fakehl" ||
			at != "." && strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "testdata"):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go"):
			return nil
		}
		files++
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		names := map[string]string{}
		for _, i := range f.Imports {
			from, _ := strconv.Unquote(i.Path.Value)
			name := from[strings.LastIndex(from, "/")+1:]
			if i.Name != nil {
				name = i.Name.Name
			}
			if ways[from] != nil {
				names[name] = from
			}
			if name == "." {
				t.Errorf("%s: a dot import hides where a name comes from", at)
			}
		}
		fine := map[ast.Node]bool{} // pointers to a client that somebody else made, and calls through this package
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.StarExpr:
				fine[n.X] = true
			case *ast.CallExpr:
				ast.Inspect(n, func(in ast.Node) bool {
					if s, ok := in.(*ast.SelectorExpr); ok {
						if x, ok := s.X.(*ast.Ident); ok && x.Name == "outside" {
							fine[n.Fun] = true
						}
					}
					return true
				})
			case *ast.SelectorExpr:
				x, ok := n.X.(*ast.Ident)
				if ok && !fine[n] && names[x.Name] != "" && ways[names[x.Name]].MatchString(n.Sel.Name) {
					t.Errorf("%s: %s.%s: ask through internal/outside, which names the hosts", set.Position(n.Pos()), x.Name, n.Sel.Name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil || files < 100 {
		t.Fatal(files, err)
	}
}
