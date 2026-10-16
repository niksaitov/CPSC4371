package execution

import (
	"container/heap"
	"sort"

	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// TopNExecutor optimizes "ORDER BY ... LIMIT N" queries.
//
// This should allow an optimized implementation that avoids sorting ALL tuples (O(M log M)).
type TopNExecutor struct {
	// Fill me in!
	plan	*planner.TopNNode
	child 	Executor
	desc 	*storage.RawTupleDesc
	results []storage.Tuple
	pos 	int
	built	bool
}

func NewTopNExecutor(plan *planner.TopNNode, child Executor) *TopNExecutor {
	return &TopNExecutor{
		plan: plan,
		child: child,
		desc: storage.NewRawTupleDesc(plan.OutputSchema()),
	}
}

func (e *TopNExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *TopNExecutor) Init(ctx *ExecutorContext) error {
	e.results = nil
	e.pos = 0
	e.built = false
	return e.child.Init(ctx)
}

func (e *TopNExecutor) Next() bool {
	// On the first call, read every tuple from the child but only keep the best N.
	// The top of the heap (h.tuples[0]) is the worst tuple we're keeping.
	if !e.built {
		h := &topNHeap{orderBy: e.plan.OrderBy}
		for e.plan.Limit > 0 && e.child.Next() {
			tuple := e.child.Current()
			if h.Len() < e.plan.Limit {
				// heap isn't full yet, so keep it (copy, since the child reuses its buffer)
				heap.Push(h, tuple.DeepCopy(e.desc))
			} else if compareTuples(e.plan.OrderBy, tuple, h.tuples[0]) < 0 {
				// better than the worst one we're keeping, so replace it
				h.tuples[0] = tuple.DeepCopy(e.desc)
				heap.Fix(h, 0)
			}
		}
		if e.child.Error() != nil {
			return false
		}
 
		// the heap isn't fully sorted, so sort the survivors
		e.results = h.tuples
		sort.Slice(e.results, func(i, j int) bool {
			return compareTuples(e.plan.OrderBy, e.results[i], e.results[j]) < 0
		})
		e.built = true
	}
 
	// Then return them one at a time.
	if e.pos >= len(e.results) {
		return false
	}
	e.pos++
	return true
}

func (e *TopNExecutor) Current() storage.Tuple {
	return e.results[e.pos-1]
}

func (e *TopNExecutor) Error() error {
	return e.child.Error()
}

func (e *TopNExecutor) Close() error {
	e.results = nil
	return e.child.Close()
}

type topNHeap struct {
	tuples []storage.Tuple
	orderBy []planner.OrderByClause
}

func (h *topNHeap) Len() int { return len(h.tuples)}

func (h *topNHeap) Less(i, j int) bool {
	return compareTuples(h.orderBy, h.tuples[i], h.tuples[j]) > 0 
}

func (h *topNHeap) Swap(i, j int) { h.tuples[i], h.tuples[j] = h.tuples[j], h.tuples[i] }
 
func (h *topNHeap) Push(x any) { h.tuples = append(h.tuples, x.(storage.Tuple)) }
 
func (h *topNHeap) Pop() any {
	last := h.tuples[len(h.tuples)-1]
	h.tuples = h.tuples[:len(h.tuples)-1]
	return last
}
