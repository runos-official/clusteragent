package logsafe

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// contentName matches the names of variables and fields that carry the text of
// a command, a document or an answer. A log line gives their size instead.
var contentName = regexp.MustCompile(`(?i)(stdout|stderr|output|body|password|token|contents|payload|b64|base64|secret|value|command|args|query|header|formdata|postdata)s?$`)

// safeCalls give a size or a text without content.
var safeCalls = map[string]bool{"len": true, "cap": true, "Error": true, "APIError": true, "webRequestLogLine": true, "webURLHostPath": true}

// knownArguments were read and are not content. Add one only after you know
// every value that it can have.
var knownArguments = map[string]string{
	"buildkitclient/client.go:command":           "comes from argsForLog",
	"agentstream/agent.go:ClusterAgentTLSSecret": "the name of a Secret",
	"datastore/database.go:credSecret":           "the name of a Secret",
}

// TestNoLogLineCarriesContent reads every log call of the agent. A new line that
// logs a command, a document or an answer fails here before it can run.
func TestNoLogLineCarriesContent(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root not found at %s: %v", root, err)
	}
	calls := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		n, problems := checkLogCalls(fset, file, filepath.ToSlash(rel))
		calls += n
		for _, p := range problems {
			t.Error(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls < 200 {
		t.Errorf("only %d log calls found, so the test does not read the agent", calls)
	}
}

// checkLogCalls returns the number of log calls in file and what is wrong.
func checkLogCalls(fset *token.FileSet, file *ast.File, rel string) (calls int, problems []string) {
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := fun.X.(*ast.Ident)
		if !ok || (pkg.Name != "log" && pkg.Name != "fmt") ||
			!(strings.HasPrefix(fun.Sel.Name, "Print") || strings.HasPrefix(fun.Sel.Name, "Fatal") || strings.HasPrefix(fun.Sel.Name, "Panic")) {
			return true
		}
		calls++
		for _, arg := range call.Args {
			for _, name := range contentIn(arg) {
				if knownArguments[rel+":"+name] == "" {
					problems = append(problems, rel+":"+strconv.Itoa(fset.Position(arg.Pos()).Line)+": "+name+
						" can carry content; log its size, or its reason with logsafe")
				}
			}
		}
		return true
	})
	return calls, problems
}

// contentIn names the variables and fields in expr that carry content.
func contentIn(expr ast.Expr) (names []string) {
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			parts := n.Args
			switch fun := n.Fun.(type) {
			case *ast.Ident:
				if safeCalls[fun.Name] {
					return false
				}
			case *ast.SelectorExpr:
				if safeCalls[fun.Sel.Name] {
					return false
				}
				parts = append([]ast.Expr{fun.X}, parts...) // stdout.String()
			}
			for _, part := range parts {
				names = append(names, contentIn(part)...)
			}
			return false
		case *ast.SliceExpr:
			// The first characters of an id tell two of them apart.
			if high, ok := n.High.(*ast.BasicLit); ok && n.Low == nil && len(high.Value) == 1 {
				return false
			}
		case *ast.SelectorExpr:
			// Only the field counts: secret.Name is a name.
			if contentName.MatchString(n.Sel.Name) {
				names = append(names, n.Sel.Name)
			}
			if _, plain := n.X.(*ast.Ident); plain {
				return false
			}
		case *ast.Ident:
			if contentName.MatchString(n.Name) {
				names = append(names, n.Name)
			}
		}
		return true
	})
	return names
}

// The check itself finds each forbidden form.
func TestCheckLogCallsFindsEachForm(t *testing.T) {
	const src = `package x
func f() {
	log.Printf("%s", stdout.String())
	log.Printf("%s", string(body))
	log.Println(req.Query)
	fmt.Printf("%v", args)
	log.Printf("%d %s %s %s", len(body), token[:8], secret.Name, logsafe.Error(err))
}`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if calls, problems := checkLogCalls(fset, file, "x/x.go"); calls != 5 || len(problems) != 4 {
		t.Errorf("%d calls, problems:\n%s\nwant 5 calls and 4 problems", calls, strings.Join(problems, "\n"))
	}
}
