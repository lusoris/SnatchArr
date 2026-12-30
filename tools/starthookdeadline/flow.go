// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// fixedDeadline names the context constructors that set a fixed deadline.
var fixedDeadline = map[string]bool{
	"WithTimeout":       true,
	"WithDeadline":      true,
	"WithTimeoutCause":  true,
	"WithDeadlineCause": true,
}

// derived maps import path and function name to the result position that holds a child of the
// first argument: a child of a start context is a start context. context.WithoutCancel is absent.
var derived = map[string]map[string]int{
	contextPath:  {"WithCancel": 0, "WithCancelCause": 0, "WithValue": 0},
	errgroupPath: {"WithContext": 1},
	signalPath:   {"NotifyContext": 0},
}

// maxWalkSteps bounds the values one walk visits (HISS-02).
const maxWalkSteps = 1 << 22

// caps holds the analysis limits of one program and the first one that an analysis ran into. A
// zero limit is the default (maxWalkSteps, maxSummaryRounds); tests lower them. An analysis that
// stops at a limit has not seen everything, so the scan reports hit as an error and never as a
// clean result.
type caps struct {
	steps  int
	rounds int
	hit    error
}

// stepCap is the number of values one walk may visit.
func (p *program) stepCap() int {
	if p.caps.steps > 0 {
		return p.caps.steps
	}
	return maxWalkSteps
}

// roundCap is the number of rounds the result summaries may take.
func (p *program) roundCap() int {
	if p.caps.rounds > 0 {
		return p.caps.rounds
	}
	return maxSummaryRounds
}

// exceeded records that an analysis stopped at its limit; the first record is kept.
func (p *program) exceeded(what string, limit int) {
	if p.caps.hit == nil {
		p.caps.hit = fmt.Errorf("start hook analysis incomplete: %s exceeds its limit of %d", what, limit)
	}
}

// passing is one call that receives a start context: parameter arg of callee, written as argument
// position at pos.
type passing struct {
	pos      token.Pos
	arg      int
	position int
	callee   *ssa.Function
	recv     recvTag              // the receiver of the interface call this passing stands for
	known    map[int]*types.Named // callee parameters whose value is known at the call
}

// flowResult is what one walk found: a fixed deadline on a start context, and the calls that
// receive one, in source order.
type flowResult struct {
	deadline bool
	passings []passing
	returns  []int // result positions of the walked function that hold a start context
}

// walker follows the SSA values that hold a start context. SSA joins the branches and loops of
// the source with phi nodes, so no source-order walk is needed. A value joins the set when it is
// the start parameter, a child of a member, a phi with a member among its edges, a captured copy
// of a member, or a load from a local variable that a member was stored to. A call that takes a
// member as an argument is a passing, or is followed into the callee when that is a function
// literal or a wrapper.
type walker struct {
	prog    *program
	members map[ssa.Value]bool
	queue   []ssa.Value
	site    map[ssa.Value]token.Pos
	argPos  map[ssa.Value]int
	kills   map[*ssa.Store]bool                     // stores of a value that is not a start context into a member cell
	root    *ssa.Function                           // the function the walk started in
	tags    map[ssa.Value]recvTag                   // wrapper parameters reached from a tagged interface call
	calls   map[*ssa.Function][]ssa.CallInstruction // calls this walk followed into an inlined function
	inRets  map[*ssa.Function][]int                 // result positions of an inlined function that hold a member
	res     flowResult
}

// follow walks from start, a parameter or captured variable holding the start context. A first
// walk treats every store into a local variable as a store of the start context; it finds the
// stores of other values into the variables that held it, and a second walk lets those stores
// overwrite the variable, so that a load sees the start context only when a store of it reaches
// the load.
func (p *program) follow(start ssa.Value) flowResult {
	first := p.walk(start, nil)
	kills := first.nonMemberStores()
	if len(kills) == 0 {
		return first.res
	}
	return p.walk(start, kills).res
}

// nonMemberStores lists the stores into member variables of a value that is no member.
func (w *walker) nonMemberStores() map[*ssa.Store]bool {
	kills := map[*ssa.Store]bool{}
	for v := range w.members {
		if !isCell(v) {
			continue
		}
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			if st, ok := ref.(*ssa.Store); ok && st.Addr == v && !w.members[st.Val] {
				kills[st] = true
			}
		}
	}
	return kills
}

// walk is one walk from start with the given overwriting stores.
func (p *program) walk(start ssa.Value, kills map[*ssa.Store]bool) *walker {
	w := &walker{prog: p, members: map[ssa.Value]bool{}, site: map[ssa.Value]token.Pos{}, argPos: map[ssa.Value]int{}, kills: kills, root: rootOf(start), tags: map[ssa.Value]recvTag{}, calls: map[*ssa.Function][]ssa.CallInstruction{}, inRets: map[*ssa.Function][]int{}}
	w.add(start)
	limit := p.stepCap()
	step := 0
	for ; len(w.queue) > 0 && step < limit; step++ {
		v := w.queue[0]
		w.queue = w.queue[1:]
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			w.visit(v, ref)
		}
	}
	if len(w.queue) > 0 {
		p.exceeded("a flow walk", limit)
	}
	slices.SortStableFunc(w.res.passings, func(a, b passing) int { return cmp.Compare(a.pos, b.pos) })
	slices.Sort(w.res.returns)
	w.res.returns = slices.Compact(w.res.returns)
	return w
}

// add puts v into the set once.
func (w *walker) add(v ssa.Value) {
	if v != nil && !w.members[v] {
		w.members[v] = true
		w.queue = append(w.queue, v)
	}
}

// visit applies the effect of one instruction that uses member v.
func (w *walker) visit(v ssa.Value, ref ssa.Instruction) {
	switch t := ref.(type) {
	case *ssa.Phi, *ssa.ChangeInterface, *ssa.ChangeType:
		if val, ok := t.(ssa.Value); ok {
			w.add(val)
		}
	case *ssa.TypeAssert:
		w.asserted(t)
	case *ssa.MakeClosure:
		w.capture(v, t)
	case *ssa.Store, *ssa.UnOp:
		w.cell(v, ref)
	case *ssa.Return:
		w.returned(v, t)
	case ssa.CallInstruction:
		w.call(v, t)
	}
}

// asserted follows a type assertion of a member to a type that holds a context: the asserted
// value is a member; a comma-ok assertion gives it as the first element of a tuple.
func (w *walker) asserted(ta *ssa.TypeAssert) {
	if !carriesContext(ta.AssertedType) {
		return
	}
	if !ta.CommaOk {
		w.add(ta)
		return
	}
	refs := ta.Referrers()
	if refs == nil {
		return
	}
	for _, r := range *refs {
		if ex, ok := r.(*ssa.Extract); ok && ex.Index == 0 {
			w.add(ex)
		}
	}
}

// returned records the result positions of ret that hold member v. A return of the walked function
// is a result of the walk. A return of a literal or wrapper that the walk followed into is a
// result of every call that was followed into it, whichever of the two (return, call) the walk
// reaches first; any other return belongs to a function the walk does not run.
func (w *walker) returned(v ssa.Value, ret *ssa.Return) {
	fn := ret.Parent()
	for i, r := range ret.Results {
		if r != v {
			continue
		}
		if fn == w.root {
			w.res.returns = append(w.res.returns, i)
			continue
		}
		if fn == nil || slices.Contains(w.inRets[fn], i) {
			continue
		}
		w.inRets[fn] = append(w.inRets[fn], i)
		for _, ci := range w.calls[fn] {
			w.child(ci, i)
		}
	}
}

// cell follows a member through a local variable: a store of the member makes the variable a
// member, and a load from a member variable yields a member.
func (w *walker) cell(v ssa.Value, ref ssa.Instruction) {
	switch t := ref.(type) {
	case *ssa.Store:
		if t.Val == v && isCell(t.Addr) {
			w.add(t.Addr)
		}
	case *ssa.UnOp:
		if t.Op == token.MUL && t.X == v && w.reachedByMember(v, t) {
			w.add(t)
		}
	}
}

// isCell reports whether addr is a local variable, or a captured one, that can hold a context.
func isCell(addr ssa.Value) bool {
	switch addr.(type) {
	case *ssa.Alloc, *ssa.FreeVar:
		return true
	}
	return false
}

// capture adds the free variable of a closure that a member is bound to. A closure nothing calls
// or lets escape never runs, and a variable that no store of the start context reaches when the
// closure runs holds something else then (cellHolds).
func (w *walker) capture(v ssa.Value, mc *ssa.MakeClosure) {
	fn, ok := mc.Fn.(*ssa.Function)
	if !ok {
		return
	}
	use := closureUses(mc)
	if !use.runs() || !w.cellHolds(v, mc, use) {
		return
	}
	for i, b := range mc.Bindings {
		if b == v && i < len(fn.FreeVars) {
			w.add(fn.FreeVars[i])
		}
	}
}

// call records what a call does with member v: a fixed deadline, a child of v, or a passing.
func (w *walker) call(v ssa.Value, ci ssa.CallInstruction) {
	common := ci.Common()
	if common.IsInvoke() {
		for j, a := range common.Args {
			if a == v {
				w.passInvoke(ci, v, j)
			}
		}
		return
	}
	callee := common.StaticCallee()
	if callee == nil {
		return
	}
	for j, a := range common.Args {
		if a == v {
			w.passStatic(ci, v, callee, j)
		}
	}
}

// passStatic handles a member as argument j of a call to a known function.
func (w *walker) passStatic(ci ssa.CallInstruction, v ssa.Value, callee *ssa.Function, j int) {
	callee = originOf(callee)
	if obj, ok := callee.Object().(*types.Func); ok && obj.Pkg() != nil && !isWrapper(callee) && j == 0 {
		path, name := obj.Pkg().Path(), obj.Name()
		if path == contextPath && fixedDeadline[name] {
			w.res.deadline = true
			return
		}
		if k, isChild := derived[path][name]; isChild {
			w.child(ci, k)
			return
		}
	}
	if w.inline(ci, v, callee, j, w.tags[v]) {
		return
	}
	position := j + 1
	if callee.Signature.Recv() != nil {
		position = j
	}
	w.passed(ci, v, j, position, callee, w.tags[v])
	w.viaSummary(ci, callee, j)
}

// viaSummary follows the results of callee that derive from its parameter j into the caller.
func (w *walker) viaSummary(ci ssa.CallInstruction, callee *ssa.Function, j int) {
	for _, k := range w.prog.rets[originOf(callee)][j] {
		w.child(ci, k)
	}
}

// passInvoke handles a member as argument j of an interface method call: every module type that
// implements the interface receives it as parameter j+1 of its method. When the receiver is a
// parameter of the walked function, each of those passings carries the receiver's position and
// types, so that a caller that knows the receiver can drop the others.
func (w *walker) passInvoke(ci ssa.CallInstruction, v ssa.Value, j int) {
	param, isParam := w.recvParam(ci.Common())
	for _, im := range w.prog.implementers(ci.Common()) {
		tag := recvTag{}
		if isParam {
			tag = recvTag{param: param, types: im.recvs}
		}
		if w.inline(ci, v, im.fn, j+1, tag) {
			continue
		}
		w.passed(ci, v, j+1, j+1, im.fn, tag)
		w.viaSummary(ci, im.fn, j+1)
	}
}

// passed records one passing at the call's position, or at the call a wrapper was reached from.
func (w *walker) passed(ci ssa.CallInstruction, v ssa.Value, arg, position int, callee *ssa.Function, tag recvTag) {
	pos := ci.Pos()
	if !pos.IsValid() {
		pos = w.site[v]
	}
	if written, ok := w.argPos[v]; ok {
		position = written
	}
	w.res.passings = append(w.res.passings, passing{pos: pos, arg: arg, position: position, callee: callee, recv: tag, known: knownArgs(ci.Common())})
}

// inline follows parameter j of a function literal or wrapper callee in this walk, since neither
// is an entry of the index: a literal is part of the function that holds it, a wrapper forwards
// its parameters to the method it stands for. It reports whether callee was followed.
func (w *walker) inline(ci ssa.CallInstruction, v ssa.Value, callee *ssa.Function, j int, tag recvTag) bool {
	if !isWrapper(callee) && isNamedFunc(callee) {
		return false
	}
	if !slices.Contains(w.calls[callee], ci) {
		w.calls[callee] = append(w.calls[callee], ci)
		for _, i := range w.inRets[callee] {
			w.child(ci, i)
		}
	}
	if j < len(callee.Params) {
		param := callee.Params[j]
		if strings.HasPrefix(callee.Synthetic, "thunk for") {
			w.argPos[param] = j + 1 // a method expression: the receiver counts as argument 1
		}
		if _, seen := w.site[param]; !seen {
			if pos := ci.Pos(); pos.IsValid() {
				w.site[param] = pos
			} else {
				w.site[param] = w.site[v]
			}
		}
		w.tags[param] = tag
		w.add(param)
	}
	return true
}

// originOf returns the generic function fn was instantiated from, or fn itself.
func originOf(fn *ssa.Function) *ssa.Function {
	if o := fn.Origin(); o != nil {
		return o
	}
	return fn
}

// isWrapper reports whether fn is a method wrapper, bound-method closure or method-expression
// thunk that SSA synthesizes: it forwards its parameters to the method it stands for.
func isWrapper(fn *ssa.Function) bool {
	s := fn.Synthetic
	return strings.HasPrefix(s, "wrapper for") || strings.HasPrefix(s, "bound method wrapper") || strings.HasPrefix(s, "thunk for")
}

// isNamedFunc reports whether fn is a declared function or method, not a function literal.
func isNamedFunc(fn *ssa.Function) bool {
	_, ok := fn.Object().(*types.Func)
	return ok && fn.Parent() == nil
}

// child adds the result of a derived-context call that holds the child at result position k.
func (w *walker) child(ci ssa.CallInstruction, k int) {
	call, ok := ci.(*ssa.Call)
	if !ok {
		return
	}
	if _, isTuple := call.Type().(*types.Tuple); !isTuple {
		if k == 0 {
			w.add(call)
		}
		return
	}
	refs := call.Referrers()
	if refs == nil {
		return
	}
	for _, r := range *refs {
		if ex, isExtract := r.(*ssa.Extract); isExtract && ex.Index == k {
			w.add(ex)
		}
	}
}
