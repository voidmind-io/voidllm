package admin_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const apierrorImportPath = "github.com/voidmind-io/voidllm/internal/apierror"

// guardStaticAllowlist names functions ("<dir>.<Func>") that take a fiber.Ctx
// and return an error but are only ever the tail return of a handler or are
// error handlers, never a check whose result a caller inspects.
var guardStaticAllowlist = map[string]bool{
	"admin.setMCPServerActive":     true,
	"admin.sendMCPServer":          true,
	"admin.sendMCPServers":         true,
	"admin.sendAlertsUnlicensed":   true,
	"admin.deletePIIPolicy":        true,
	"app.bodyLimitErrorHandler":    true,
	"proxy.handleBufferedResponse": true,
}

// TestNoHelperReturnsAPIErrorDirectly guards against the bug class where a
// validation helper reports "response written" as nil. apierror functions
// return nil after writing the response, so a caller's `if err != nil` check
// passes and the handler carries on. Helpers must return errResponseWritten
// (see responseWritten) instead.
//
// Every non-test file under internal/ is scanned. A function is checked when
// it returns only error and takes a fiber.Ctx, except methods whose only
// parameter is the context: those are route handlers `(h *Handler) Name(c
// fiber.Ctx) error`. Known limitation: a single-parameter method that is
// called by other functions instead of being registered as a route is exempt
// too, so such a method must not be written as a check helper.
//
// Within a checked function the test flags
//   - `return apierror.X(...)`,
//   - `return v` where v was assigned from an apierror call, and
//   - an apierror call whose result is discarded followed by `return nil` in
//     the same statement list.
//
// The apierror import is matched by import path, so aliases do not hide it.
func TestNoHelperReturnsAPIErrorDirectly(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || filepath.Base(p) == "apierror" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		name := apierrorLocalName(f)
		if name == "" {
			return nil
		}
		dir := filepath.Base(filepath.Dir(p))
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !returnsOnlyError(fd) || !hasFiberCtxParam(fd) {
				continue
			}
			if fd.Recv != nil && paramCount(fd) == 1 {
				continue
			}
			if guardStaticAllowlist[dir+"."+fd.Name.Name] {
				continue
			}
			for _, msg := range checkGuardFunc(fset, fd, name) {
				t.Error(msg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal: %v", err)
	}
}

// apierrorLocalName returns the identifier the file uses for the apierror
// package, or "" when the file does not import it.
func apierrorLocalName(f *ast.File) string {
	for _, imp := range f.Imports {
		ip, err := strconv.Unquote(imp.Path.Value)
		if err != nil || ip != apierrorImportPath {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return path.Base(ip)
	}
	return ""
}

func isAPIErrorCall(e ast.Expr, pkg string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func isReturnNil(s ast.Stmt) bool {
	r, ok := s.(*ast.ReturnStmt)
	if !ok || len(r.Results) != 1 {
		return false
	}
	id, ok := r.Results[0].(*ast.Ident)
	return ok && id.Name == "nil"
}

func checkGuardFunc(fset *token.FileSet, fd *ast.FuncDecl, pkg string) []string {
	var out []string
	report := func(pos token.Pos, what string) {
		out = append(out, fset.Position(pos).String()+": "+fd.Name.Name+" "+what+
			"; return errResponseWritten via responseWritten(...) instead")
	}

	// Identifiers assigned from an apierror call in a statement list. If-init
	// assignments are not collected: `if err := apierror.X(...); err != nil {
	// return err }` is the correct way to surface a failed write.
	tainted := map[string]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		var list []ast.Stmt
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BlockStmt:
			list = x.List
		case *ast.CaseClause:
			list = x.Body
		}
		for _, s := range list {
			as, ok := s.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 || !isAPIErrorCall(as.Rhs[0], pkg) {
				continue
			}
			if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
				tainted[id.Name] = true
			}
		}
		return true
	})

	var stack []ast.Node
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(x.Results) != 1 {
				return true
			}
			if isAPIErrorCall(x.Results[0], pkg) {
				report(x.Pos(), "returns the result of an apierror call directly")
			}
			if id, ok := x.Results[0].(*ast.Ident); ok && tainted[id.Name] && !guardedByNilCheck(stack, id.Name) {
				report(x.Pos(), "returns "+id.Name+", which holds an apierror result")
			}
		case *ast.BlockStmt:
			out = append(out, checkStmtList(fset, fd, pkg, x.List)...)
		case *ast.CaseClause:
			out = append(out, checkStmtList(fset, fd, pkg, x.Body)...)
		}
		return true
	})
	return out
}

// guardedByNilCheck reports whether the innermost statement on the stack sits
// in the body of an `if name != nil` branch, where returning name surfaces a
// failed write rather than reporting a successful one.
func guardedByNilCheck(stack []ast.Node, name string) bool {
	for _, n := range stack {
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			continue
		}
		be, ok := ifs.Cond.(*ast.BinaryExpr)
		if !ok || be.Op != token.NEQ {
			continue
		}
		x, okx := be.X.(*ast.Ident)
		y, oky := be.Y.(*ast.Ident)
		if okx && oky && x.Name == name && y.Name == "nil" {
			return true
		}
	}
	return false
}

// checkStmtList flags an apierror call whose result is discarded when a later
// statement of the same list is `return nil`.
func checkStmtList(fset *token.FileSet, fd *ast.FuncDecl, pkg string, list []ast.Stmt) []string {
	var out []string
	for i, s := range list {
		discarded := false
		switch st := s.(type) {
		case *ast.ExprStmt:
			discarded = isAPIErrorCall(st.X, pkg)
		case *ast.AssignStmt:
			if len(st.Lhs) == 1 && len(st.Rhs) == 1 && isAPIErrorCall(st.Rhs[0], pkg) {
				id, ok := st.Lhs[0].(*ast.Ident)
				discarded = ok && id.Name == "_"
			}
		}
		if !discarded {
			continue
		}
		for _, later := range list[i+1:] {
			if isReturnNil(later) {
				out = append(out, fset.Position(s.Pos()).String()+": "+fd.Name.Name+
					" writes an error response and then returns nil; return errResponseWritten via responseWritten(...) instead")
				break
			}
		}
	}
	return out
}

func paramCount(fd *ast.FuncDecl) int {
	n := 0
	for _, p := range fd.Type.Params.List {
		n += max(1, len(p.Names))
	}
	return n
}

func returnsOnlyError(fd *ast.FuncDecl) bool {
	r := fd.Type.Results
	if r == nil || len(r.List) != 1 {
		return false
	}
	id, ok := r.List[0].Type.(*ast.Ident)
	return ok && id.Name == "error"
}

func hasFiberCtxParam(fd *ast.FuncDecl) bool {
	for _, p := range fd.Type.Params.List {
		if s, ok := p.Type.(*ast.SelectorExpr); ok && s.Sel.Name == "Ctx" {
			return true
		}
	}
	return false
}
