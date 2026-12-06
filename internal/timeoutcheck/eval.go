package timeoutcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

// value is what the type information shows about an expression: whether
// a value fixed in the source can reach it (a constant expression, a
// variable some value of which that reaches the use is fixed, or
// arithmetic on those) and whether it is a time.Duration. Anything else (a
// call, a field, a parameter never assigned) is not fixed.
type value struct {
	constant, duration bool
	texts              []string // the fixed strings that can reach it, when known
}

// maxTexts bounds the strings one expression carries (a concatenation of
// variables with several values each).
const maxTexts = 16

const maxDepth = 24

func (l *loader) eval(f *file, e ast.Expr) value {
	return l.evalDepth(f, e, 0)
}

func isDuration(t types.Type) bool { return isNamed(t, "time", "Duration") }

func (l *loader) evalDepth(f *file, e ast.Expr, depth int) value {
	if depth > maxDepth || e == nil {
		return value{}
	}
	info := f.pkg.info
	if tv, ok := info.Types[e]; ok && tv.Value != nil {
		out := value{constant: true, duration: isDuration(tv.Type)}
		if tv.Value.Kind() == constant.String {
			out.texts = []string{constant.StringVal(tv.Value)}
		}
		return out
	}
	typed := isDuration(info.TypeOf(e))
	switch v := e.(type) {
	case *ast.ParenExpr:
		return l.evalDepth(f, v.X, depth+1)
	case *ast.UnaryExpr:
		if v.Op == token.SUB || v.Op == token.ADD {
			x := l.evalDepth(f, v.X, depth+1)
			return value{constant: x.constant, duration: x.constant && (x.duration || typed)}
		}
	case *ast.BinaryExpr:
		x, y := l.evalDepth(f, v.X, depth+1), l.evalDepth(f, v.Y, depth+1)
		if !x.constant || !y.constant {
			return value{}
		}
		out := value{constant: true, duration: x.duration || y.duration || typed}
		if v.Op == token.ADD {
			for _, a := range x.texts {
				for _, b := range y.texts {
					if len(out.texts) < maxTexts {
						out.texts = append(out.texts, a+b)
					}
				}
			}
		}
		return out
	case *ast.Ident:
		return l.fixedVar(f, v, depth)
	case *ast.SelectorExpr:
		if info.Selections[v] == nil { // a qualified identifier, not a field
			return l.fixedVar(f, v.Sel, depth)
		}
	case *ast.CallExpr:
		fun := info.Types[v.Fun]
		switch {
		case fun.IsType() && len(v.Args) == 1:
			x := l.evalDepth(f, v.Args[0], depth+1)
			return value{constant: x.constant, duration: x.constant && (x.duration || typed)}
		case fun.IsBuiltin():
			id, ok := ast.Unparen(v.Fun).(*ast.Ident)
			if !ok || id.Name != "max" && id.Name != "min" || len(v.Args) == 0 {
				return value{}
			}
			out := value{constant: true, duration: typed}
			for _, arg := range v.Args {
				x := l.evalDepth(f, arg, depth+1)
				if !x.constant {
					return value{}
				}
				out.duration = out.duration || x.duration
			}
			return out
		}
	}
	return value{}
}

// fixedVar evaluates the variable use names through every value that
// can reach the use: it is fixed when any of them is.
func (l *loader) fixedVar(f *file, use *ast.Ident, depth int) value {
	obj := f.pkg.info.Uses[use]
	if obj == nil || l.visiting[use] {
		return value{}
	}
	l.visiting[use] = true
	defer delete(l.visiting, use)
	var out value
	for _, d := range l.reaching(f, use, obj) {
		if d.e == nil {
			continue
		}
		x := l.evalDepth(d.f, d.e, depth+1)
		if !x.constant {
			continue
		}
		out.constant = true
		out.duration = out.duration || x.duration || isDuration(obj.Type())
		for _, t := range x.texts {
			if len(out.texts) < maxTexts {
				out.texts = append(out.texts, t)
			}
		}
	}
	return out
}

// identDefs are the values that can reach the use of a local or
// package-level variable e names, or nil.
func (l *loader) identDefs(f *file, e ast.Expr) []def {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	obj := f.pkg.info.Uses[id]
	if obj == nil {
		return nil
	}
	return l.reaching(f, id, obj)
}

// calleeOf is the function or method a call names, or nil (a call through
// a function value, a conversion, a builtin).
func calleeOf(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch v := fun.(type) {
	case *ast.IndexExpr:
		fun = v.X
	case *ast.IndexListExpr:
		fun = v.X
	}
	var id *ast.Ident
	switch v := fun.(type) {
	case *ast.Ident:
		id = v
	case *ast.SelectorExpr:
		id = v.Sel
	default:
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	return fn
}

// isFunc reports a call of the package-level function pkg.name.
func isFunc(info *types.Info, call *ast.CallExpr, pkgPath string, names ...string) bool {
	fn := calleeOf(info, call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != pkgPath || fn.Type().(*types.Signature).Recv() != nil {
		return false
	}
	for _, name := range names {
		if fn.Name() == name {
			return true
		}
	}
	return false
}

// importedPath is the import path a package name denotes, or "".
func importedPath(info *types.Info, e ast.Expr) string {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return ""
	}
	if name, ok := info.Uses[id].(*types.PkgName); ok {
		return name.Imported().Path()
	}
	return ""
}

// fixedDeadline reports a deadline the source fixes: time.Now().Add(c) for
// a fixed c, directly or through a variable some value of which that
// reaches the use is one.
func (l *loader) fixedDeadline(f *file, e ast.Expr) bool {
	return l.fixedDeadlineDepth(f, e, 0)
}

func (l *loader) fixedDeadlineDepth(f *file, e ast.Expr, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch v := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		arg, ok := l.nowPlus(f, v)
		return ok && l.eval(f, arg).constant
	case *ast.Ident:
		if l.visiting[v] {
			return false
		}
		l.visiting[v] = true
		defer delete(l.visiting, v)
		for _, d := range l.identDefs(f, v) {
			if d.e != nil && l.fixedDeadlineDepth(d.f, d.e, depth+1) {
				return true
			}
		}
	}
	return false
}

// nowPlus matches time.Now().Add(d) and returns d.
func (l *loader) nowPlus(f *file, call *ast.CallExpr) (ast.Expr, bool) {
	fn := calleeOf(f.pkg.info, call)
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if fn == nil || !ok || fn.FullName() != "(time.Time).Add" || len(call.Args) != 1 {
		return nil, false
	}
	now, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	if !ok || !isFunc(f.pkg.info, now, "time", "Now") {
		return nil, false
	}
	return call.Args[0], true
}
