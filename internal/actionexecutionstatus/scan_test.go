package actionexecutionstatus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writerPackageDir — the only directory allowed to write the status.
const writerPackageDir = "internal/actionexecutionstatus"

// TestStatusPatchRequiresVersionCheck — guard for the single writer: `X.Status().Patch` is allowed only
// inside the writer package, and inside it must go as a merge patch with an optimistic lock. Otherwise a stale
// copy returns the old field, and bypassing the "own" path diverges from the ownership matrix.
//
// The scan is over the AST, not the text: string literals that contain code fragments (fixtures,
// generators) are not status writers.
func TestStatusPatchRequiresVersionCheck(t *testing.T) {
	root := moduleRoot(t)

	var (
		scanned   int
		inWriter  int
		offenders []string
	)

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if entry.IsDir() {
			if skipRepoDir(entry.Name()) {
				return fs.SkipDir
			}

			return nil
		}

		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}

		scanned++

		fileOffenders, patches := statusPatchOffenders(t, path, rel)

		offenders = append(offenders, fileOffenders...)
		inWriter += patches

		return nil
	})
	require.NoError(t, err)
	require.Positive(t, scanned, "the scanner found no production file — the repository root lookup is broken")
	require.Positive(t, inWriter, "there is no status write in the writer package — the guard lost its target")

	assert.Empty(t, offenders,
		"the status write bypasses the single writer (only %s with an optimistic lock is allowed):\n%s",
		writerPackageDir, strings.Join(offenders, "\n"))
}

// moduleRoot — the directory with go.mod (the test runs from the package directory, not from the root).
func moduleRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	require.NoError(t, err)

	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}

		parent := filepath.Dir(dir)
		require.NotEqual(t, parent, dir, "no go.mod found above %s", dir)

		dir = parent
	}
}

// skipRepoDir — directories that do not contain the service production code.
func skipRepoDir(name string) bool {
	switch name {
	case ".git", "vendor", "node_modules", "dist", "coverage", "artifacts", "tools":
		return true
	default:
		return false
	}
}

// statusPatchOffenders returns violations in one file and the number of status writes found.
func statusPatchOffenders(t *testing.T, path, rel string) ([]string, int) {
	t.Helper()

	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	var (
		offenders []string
		patches   int
	)

	inWriterPackage := strings.HasPrefix(filepath.ToSlash(rel), writerPackageDir+"/")

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}

		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || !isStatusPatchCall(call) || len(call.Args) < 3 {
				return true
			}

			patches++

			position := fset.Position(call.Pos())
			where := rel + ":" + strconv.Itoa(position.Line) + " (" + fn.Name.Name + ")"

			if !inWriterPackage {
				offenders = append(offenders, where+": status write outside the writer package")

				return true
			}

			if patchArgUsesOptimisticLock(fn.Body, call.Args[2]) {
				return true
			}

			offenders = append(offenders, where+": patch = "+types.ExprString(call.Args[2])+
				" without an optimistic lock")

			return true
		})
	}

	return offenders, patches
}

// isStatusPatchCall — a call of the form `<anything>.Status().Patch(...)`.
func isStatusPatchCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Patch" {
		return false
	}

	status, ok := sel.X.(*ast.CallExpr)
	if !ok {
		return false
	}

	statusSel, ok := status.Fun.(*ast.SelectorExpr)

	return ok && statusSel.Sel.Name == "Status"
}

// patchArgUsesOptimisticLock — the patch is built with an optimistic lock: either as an inline expression,
// or as an assignment to the same identifier in this function.
func patchArgUsesOptimisticLock(body *ast.BlockStmt, arg ast.Expr) bool {
	if call, ok := arg.(*ast.CallExpr); ok {
		return isOptimisticLockMerge(call)
	}

	ident, ok := arg.(*ast.Ident)
	if !ok {
		return false
	}

	found := false

	ast.Inspect(body, func(node ast.Node) bool {
		if found {
			return false
		}

		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}

		for i, lhs := range assign.Lhs {
			lhsIdent, isIdent := lhs.(*ast.Ident)
			if !isIdent || lhsIdent.Name != ident.Name {
				continue
			}

			if call, isCall := assign.Rhs[i].(*ast.CallExpr); isCall && isOptimisticLockMerge(call) {
				found = true

				return false
			}
		}

		return true
	})

	return found
}

// isOptimisticLockMerge — a call like `client.MergeFromWithOptions(obj, ..., client.MergeFromWithOptimisticLock{})`.
func isOptimisticLockMerge(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "MergeFromWithOptions" {
		return false
	}

	for _, arg := range call.Args {
		lit, isLit := arg.(*ast.CompositeLit)
		if !isLit {
			continue
		}

		if typeSel, isSel := lit.Type.(*ast.SelectorExpr); isSel && typeSel.Sel.Name == "MergeFromWithOptimisticLock" {
			return true
		}
	}

	return false
}
