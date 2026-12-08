package cluster_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClusterClientConstructors(t *testing.T) {
	root := filepath.Join("..", "..")
	constructors := map[string][]string{
		"k8s.io/client-go/rest":       {"HTTPClientFor", "RESTClientFor", "InClusterConfig"},
		"k8s.io/client-go/kubernetes": {"NewForConfig"},
		"k8s.io/client-go/dynamic":    {"NewForConfig"},
		"k8s.io/client-go/discovery":  {"NewDiscoveryClient", "NewDiscoveryClientForConfig", "NewDiscoveryClientForConfigAndClient", "NewDiscoveryClientForConfigOrDie"},
		"net/http":                    {"DefaultClient"},
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == filepath.Join(root, "internal", "cluster") || (path != root && strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		positions := token.NewFileSet()
		// Read explicitly so the walk cannot follow a source symlink out of the module.
		if entry.Type()&os.ModeSymlink != 0 {
			t.Errorf("%s: source symlinks cannot be checked for unguarded client constructors", path)
			return nil
		}
		file, err := parser.ParseFile(positions, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		restricted := map[string]bool{}
		for _, spec := range file.Imports {
			imported := strings.Trim(spec.Path.Value, "`\"")
			if len(constructors[imported]) == 0 {
				continue
			}
			_, alias, _ := strings.Cut(imported, "/")
			alias = filepath.Base(alias)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			if alias == "." {
				t.Errorf("%s: dot import prevents checking for unguarded client constructors", positions.Position(spec.Pos()))
			}
			for _, name := range constructors[imported] {
				restricted[alias+"."+name] = true
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok {
				if pkg, ok := selector.X.(*ast.Ident); ok && restricted[pkg.Name+"."+selector.Sel.Name] {
					t.Errorf("%s: build Kubernetes clients through internal/cluster", positions.Position(selector.Pos()))
				}
			}
			return true
		})
		return nil
	})
	require.NoError(t, err)
}
