// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// closureUse is what the instructions of a function do with a closure value.
type closureUse struct {
	calls  []*ssa.Call  // direct calls of the closure value, in the function that made it
	defers []*ssa.Defer // direct defers of the closure value: it runs when the function exits
	other  bool         // another use that can run it: go, a call through a copy, a defer with arguments, an escape
}

// runs reports whether the closure can run: a closure that nothing calls, or lets escape, never
// does, so the context it captures never reaches its body.
func (u *closureUse) runs() bool { return len(u.calls) > 0 || len(u.defers) > 0 || u.other }

// maxClosureValues bounds the values closureUses follows from one closure (HISS-02).
const maxClosureValues = 64

// closureUses classifies the referrers of mc. A comparison (run == nil) and a debug reference do
// not run it; a phi or a type change passes it on, so its referrers count too; a call of the
// value itself is direct, as is a defer of it, which runs at the exit of the function; every other
// use (a call through a copy, go, a defer with arguments, an argument, a store, a return, a
// conversion to an interface) lets it run somewhere else.
func closureUses(mc *ssa.MakeClosure) closureUse {
	var use closureUse
	pending := []ssa.Value{mc}
	seen := map[ssa.Value]bool{mc: true}
	for step := 0; len(pending) > 0; step++ {
		if step >= maxClosureValues {
			use.other = true
			break
		}
		v := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			use.note(mc, v, ref)
			if alias, ok := ref.(ssa.Value); ok && isAlias(ref) && !seen[alias] {
				seen[alias] = true
				pending = append(pending, alias)
			}
		}
	}
	return use
}

// isAlias reports whether ref gives its operand on under another name: a phi or a type change.
func isAlias(ref ssa.Instruction) bool {
	switch ref.(type) {
	case *ssa.Phi, *ssa.ChangeType:
		return true
	}
	return false
}

// note records the effect of ref, an instruction that uses v, on the use of the closure mc.
func (u *closureUse) note(mc *ssa.MakeClosure, v ssa.Value, ref ssa.Instruction) {
	switch t := ref.(type) {
	case *ssa.BinOp, *ssa.DebugRef, *ssa.Phi, *ssa.ChangeType:
		return
	case ssa.CallInstruction:
		if u.noteCall(mc, v, t) {
			return
		}
	}
	u.other = true
}

// noteCall records ci as a direct call or defer of the closure mc and reports whether it is one:
// a call of the value itself that passes it nowhere.
func (u *closureUse) noteCall(mc *ssa.MakeClosure, v ssa.Value, ci ssa.CallInstruction) bool {
	common := ci.Common()
	if v != ssa.Value(mc) || common.IsInvoke() || common.Value != v || slices.Contains(common.Args, v) {
		return false
	}
	switch t := ci.(type) {
	case *ssa.Call:
		u.calls = append(u.calls, t)
		return true
	case *ssa.Defer:
		u.defers = append(u.defers, t)
		return true
	}
	return false
}

// reachedByMember reports whether a store of the start context into cell reaches the load at,
// with no overwriting store between. A variable of this function holds nothing before its first
// store, so a load needs a store that reaches it, also when no store overwrites; a captured
// variable with no overwriting store in the walk always counts.
func (w *walker) reachedByMember(cell ssa.Value, at ssa.Instruction) bool {
	if _, captured := cell.(*ssa.FreeVar); captured && len(w.kills) == 0 {
		return true
	}
	return w.storeBefore(cell, at)
}

// cellHolds reports whether v, bound into the closure mc, can hold the start context when the
// closure runs. v is no variable, or a captured one with no overwriting store in the walk, or:
// when the closure is only called or deferred directly, a store of the start context reaches one
// of those calls, or the exit of the function for a defer; otherwise (go, an escape) a store of
// it reaches mc or follows it.
func (w *walker) cellHolds(v ssa.Value, mc *ssa.MakeClosure, use closureUse) bool {
	if !isCell(v) {
		return true
	}
	if _, captured := v.(*ssa.FreeVar); captured && len(w.kills) == 0 {
		return true
	}
	if !use.other {
		return slices.ContainsFunc(use.calls, func(c *ssa.Call) bool { return w.storeBefore(v, c) }) || w.holdsAtExit(v, use)
	}
	return w.storeBefore(v, mc) || w.storeAfter(v, mc)
}

// holdsAtExit reports whether a store of the start context into cell reaches an exit of the
// function where a deferred closure of use runs: a deferred closure sees the variable as it is
// then, so a store between the defer and the exit wins.
func (w *walker) holdsAtExit(cell ssa.Value, use closureUse) bool {
	for _, d := range use.defers {
		blk := d.Block()
		if blk == nil {
			return true
		}
		for _, b := range blk.Parent().Blocks {
			for _, in := range b.Instrs {
				if rd, ok := in.(*ssa.RunDefers); ok && w.storeBefore(cell, rd) {
					return true
				}
			}
		}
	}
	return false
}

// storeBefore walks the control flow backwards from at, one pass per block, to the nearest stores
// into cell. It reports whether one of them is no overwriting store. A variable of this function
// holds nothing at the entry; a captured one holds what the closure was bound to.
func (w *walker) storeBefore(cell ssa.Value, at ssa.Instruction) bool {
	blk := at.Block()
	if blk == nil {
		return true
	}
	_, captured := cell.(*ssa.FreeVar)
	seen := map[*ssa.BasicBlock]bool{}
	var pending []*ssa.BasicBlock
	cur, end := blk, indexOf(blk, at)
	for range len(blk.Parent().Blocks)*2 + 1 {
		hit, open := w.scanBack(cell, cur, end)
		if hit || (open && captured && len(cur.Preds) == 0) {
			return true
		}
		if open {
			pending = append(pending, cur.Preds...)
		}
		if cur = popUnseen(&pending, seen); cur == nil {
			return false
		}
		end = len(cur.Instrs)
	}
	return false
}

// popUnseen takes the blocks off the end of pending until one is not in seen, marks it seen and
// returns it; nil when pending runs out.
func popUnseen(pending *[]*ssa.BasicBlock, seen map[*ssa.BasicBlock]bool) *ssa.BasicBlock {
	for len(*pending) > 0 {
		next := (*pending)[len(*pending)-1]
		*pending = (*pending)[:len(*pending)-1]
		if !seen[next] {
			seen[next] = true
			return next
		}
	}
	return nil
}

// scanBack looks at the instructions of blk before position end, last first. hit: the nearest
// store into cell is no overwriting one. open: no store was found, so the blocks before blk decide.
func (w *walker) scanBack(cell ssa.Value, blk *ssa.BasicBlock, end int) (hit, open bool) {
	for i := end - 1; i >= 0; i-- {
		if st, ok := blk.Instrs[i].(*ssa.Store); ok && st.Addr == cell {
			return !w.kills[st], false
		}
	}
	return false, true
}

// storeAfter reports whether a store into cell that is no overwriting one can run after mc: in
// the rest of its block or in a block it leads to.
func (w *walker) storeAfter(cell ssa.Value, mc *ssa.MakeClosure) bool {
	blk := mc.Block()
	if blk == nil {
		return false
	}
	if w.hasMemberStore(cell, blk, indexOf(blk, mc)+1) {
		return true
	}
	pending := slices.Clone(blk.Succs)
	seen := map[*ssa.BasicBlock]bool{}
	for range len(blk.Parent().Blocks)*2 + 1 {
		cur := popUnseen(&pending, seen)
		if cur == nil {
			return false
		}
		if w.hasMemberStore(cell, cur, 0) {
			return true
		}
		pending = append(pending, cur.Succs...)
	}
	return false
}

// hasMemberStore reports whether blk holds, from position from on, a store into cell that is no
// overwriting one.
func (w *walker) hasMemberStore(cell ssa.Value, blk *ssa.BasicBlock, from int) bool {
	for i := from; i < len(blk.Instrs); i++ {
		if st, ok := blk.Instrs[i].(*ssa.Store); ok && st.Addr == cell && !w.kills[st] {
			return true
		}
	}
	return false
}

// indexOf is the position of instr in blk, the block's length when it is not there.
func indexOf(blk *ssa.BasicBlock, instr ssa.Instruction) int {
	for i, in := range blk.Instrs {
		if in == instr {
			return i
		}
	}
	return len(blk.Instrs)
}

// maxSummaryRounds bounds the rounds of the result summaries (HISS-02).
const maxSummaryRounds = 16

// summarize records, for every function with a context result, which results derive from which
// context parameter, to a fixed point: a helper returning a child of its argument passes the start
// context on to its caller. A result that is a fresh context (Background) is in no summary.
func (p *program) summarize(ctx context.Context) error {
	p.rets = map[*ssa.Function]map[int][]int{}
	var cands []*ssa.Function
	for fn := range p.idx {
		if hasContextResult(fn) {
			cands = append(cands, fn)
		}
	}
	rounds := p.roundCap()
	for range rounds + 1 {
		changed := false
		for _, fn := range cands {
			if err := ctx.Err(); err != nil {
				return err
			}
			changed = p.summarizeFunc(fn) || changed
		}
		if !changed {
			return nil
		}
	}
	p.exceeded("the result summaries", rounds)
	return nil
}

// summarizeFunc refreshes the summary of fn and reports whether it grew.
func (p *program) summarizeFunc(fn *ssa.Function) bool {
	changed := false
	for i, param := range fn.Params {
		if !carriesContext(param.Type()) || param.Name() == "" || param.Name() == "_" {
			continue
		}
		res := p.follow(param)
		if len(res.returns) > len(p.rets[fn][i]) {
			if p.rets[fn] == nil {
				p.rets[fn] = map[int][]int{}
			}
			p.rets[fn][i] = res.returns
			changed = true
		}
	}
	return changed
}

// hasContextResult reports whether fn returns a context.
func hasContextResult(fn *ssa.Function) bool {
	res := fn.Signature.Results()
	for i := range res.Len() {
		if carriesContext(res.At(i).Type()) {
			return true
		}
	}
	return false
}
