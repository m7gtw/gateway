package timeoutcheck

import (
	"go/ast"
	"go/types"
)

// A wrapper is a function that turns one of its time.Duration parameters
// into a bound unchanged: context.WithTimeout(parent, d), a deadline at
// time.Now().Add(d) (of a context or a connection), time.AfterFunc(d,
// cancel), or another wrapper's bound parameter (in any scanned package). A constant passed to it is a fixed bound one call away, so the
// call is a finding unless the wrapper is one of the Helpers. A function
// passing d to time.After is left out: that is as often a pause (a retry
// backoff) as a bound, and a pause is the sleep budget's business. Calls
// resolve to the function they name through the type information, by
// types.Func.FullName, which a package and its importers share.
func (l *loader) findWrappers() {
	type candidate struct {
		f      *file
		fn     *ast.FuncDecl
		key    string
		params map[types.Object]int
	}
	var candidates []candidate
	for _, p := range l.pkgs {
		for _, f := range p.files {
			for _, d := range f.ast.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				obj, ok := p.info.Defs[fn.Name].(*types.Func)
				if !ok {
					continue
				}
				params := map[types.Object]int{}
				sig := obj.Type().(*types.Signature)
				for i := 0; i < sig.Params().Len(); i++ {
					if v := sig.Params().At(i); isDuration(v.Type()) && !l.isMutated(v) && len(l.localDefs[v]) == 0 {
						params[v] = i
					}
				}
				if len(params) > 0 {
					candidates = append(candidates, candidate{f: f, fn: fn, key: obj.FullName(), params: params})
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, c := range candidates {
			if _, done := l.wrappers[c.key]; done {
				continue
			}
			if index, ok := l.boundParam(c.f, c.fn.Body, c.params); ok {
				l.wrappers[c.key] = index
				changed = true
			}
		}
	}
}

// boundParam finds a duration parameter body turns into a bound unchanged.
func (l *loader) boundParam(f *file, body *ast.BlockStmt, params map[types.Object]int) (int, bool) {
	info := f.pkg.info
	found, at := false, 0
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		bound := l.directBound(f, call)
		if bound == nil {
			if fn := calleeOf(info, call); fn != nil {
				if index, ok := l.wrappers[fn.FullName()]; ok && index < len(call.Args) {
					bound = call.Args[index]
				}
			}
		}
		if id, ok := ast.Unparen(bound).(*ast.Ident); ok && bound != nil {
			if index, ok := params[info.Uses[id]]; ok {
				found, at = true, index
			}
		}
		return !found
	})
	return at, found
}

// directBound is the duration a call of the standard library turns into a
// bound: the timeout of context.WithTimeout; d of a context's or a
// connection's deadline at time.Now().Add(d); d of time.AfterFunc(d, f)
// when f cancels. nil for any other call.
func (l *loader) directBound(f *file, call *ast.CallExpr) ast.Expr {
	info := f.pkg.info
	switch {
	case isFunc(info, call, "context", "WithTimeout", "WithTimeoutCause") && len(call.Args) >= 2:
		return call.Args[1]
	case isFunc(info, call, "context", "WithDeadline", "WithDeadlineCause") && len(call.Args) >= 2:
		return l.nowPlusArg(f, call.Args[1])
	case isConnDeadline(info, call):
		return l.nowPlusArg(f, call.Args[0])
	case isFunc(info, call, "time", "AfterFunc") && len(call.Args) == 2 && cancels(info, call.Args[1]):
		return call.Args[0]
	}
	return nil
}

func (l *loader) nowPlusArg(f *file, e ast.Expr) ast.Expr {
	if add, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		d, _ := l.nowPlus(f, add)
		return d
	}
	return nil
}

// isConnDeadline reports x.SetDeadline(t), SetReadDeadline(t) or
// SetWriteDeadline(t) taking a time.Time: a net.Conn, an
// http.ResponseController, any connection.
func isConnDeadline(info *types.Info, call *ast.CallExpr) bool {
	fn := calleeOf(info, call)
	if fn == nil || len(call.Args) != 1 || !isNamed(info.TypeOf(call.Args[0]), "time", "Time") {
		return false
	}
	switch fn.Name() {
	case "SetDeadline", "SetReadDeadline", "SetWriteDeadline":
		return fn.Type().(*types.Signature).Recv() != nil
	}
	return false
}

// cancels reports a time.AfterFunc callback that ends work: a
// context.CancelFunc or CancelCauseFunc, or a function literal that calls
// one. A callback that does anything else (closing a client after a drain)
// is a delayed action, not a bound.
func cancels(info *types.Info, e ast.Expr) bool {
	if isCancelFunc(info.TypeOf(e)) {
		return true
	}
	lit, ok := ast.Unparen(e).(*ast.FuncLit)
	if !ok {
		return false
	}
	found := false
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isCancelFunc(info.TypeOf(call.Fun)) {
			found = true
		}
		return !found
	})
	return found
}

func isCancelFunc(t types.Type) bool {
	return isNamed(t, "context", "CancelFunc") || isNamed(t, "context", "CancelCauseFunc")
}

// wrapperAt resolves the wrapper a call reaches: the function and its
// bound parameter.
func (l *loader) wrapperAt(f *file, call *ast.CallExpr) (*types.Func, int, bool) {
	fn := calleeOf(f.pkg.info, call)
	if fn == nil {
		return nil, 0, false
	}
	index, ok := l.wrappers[fn.FullName()]
	return fn, index, ok
}

// boundArg is the duration a call turns into a bound (directBound, or a
// wrapper's bound parameter); nil for any other call and for a helper.
func (l *loader) boundArg(f *file, call *ast.CallExpr) ast.Expr {
	if d := l.directBound(f, call); d != nil {
		return d
	}
	if fn, index, ok := l.wrapperAt(f, call); ok && index < len(call.Args) && !l.isHelper(fn) {
		return call.Args[index]
	}
	return nil
}

// findBoundSources marks the functions of the scanned packages whose
// result is, at some call, the duration of a bound: s.writeBudget(x) in
// context.WithTimeout(ctx, s.writeBudget(x)). A fixed duration such a
// function returns is a fixed bound one call away.
func (l *loader) findBoundSources() {
	for _, p := range l.pkgs {
		for _, f := range p.files {
			ast.Inspect(f.ast, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				arg := ast.Unparen(l.boundArg(f, call))
				sources := []def{{f: f, e: arg}}
				// d := s.budget(x); context.WithTimeout(ctx, d)
				if _, ok := arg.(*ast.Ident); ok {
					sources = l.identDefs(f, arg)
				}
				for _, d := range sources {
					if inner, ok := ast.Unparen(d.e).(*ast.CallExpr); ok {
						if fn := calleeOf(d.f.pkg.info, inner); fn != nil {
							l.boundSources[fn.FullName()] = true
						}
					}
				}
				return true
			})
		}
	}
}
