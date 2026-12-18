// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// closureUsed reports whether anything uses the closure value: a closure no instruction refers to
// is never called, so the context it captures never reaches its body.
func closureUsed(mc *ssa.MakeClosure) bool {
	refs := mc.Referrers()
	return refs != nil && len(*refs) > 0
}

// reachedByMember reports whether a store of the start context into cell reaches the load at,
// with no overwriting store between. Without overwriting stores in the walk every load counts.
func (w *walker) reachedByMember(cell ssa.Value, at ssa.Instruction) bool {
	if len(w.kills) == 0 {
		return true
	}
	return w.storeBefore(cell, at)
}

// cellHolds reports whether v, bound into the closure mc, can hold the start context when the
// closure runs: v is no variable, or a store of the start context reaches mc, or one follows it.
func (w *walker) cellHolds(v ssa.Value, mc *ssa.MakeClosure) bool {
	if len(w.kills) == 0 || !isCell(v) {
		return true
	}
	return w.storeBefore(v, mc) || w.storeAfter(v, mc)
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
	for range maxSummaryRounds {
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
