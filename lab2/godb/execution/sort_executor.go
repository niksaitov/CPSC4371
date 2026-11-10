package execution

import (
	"sort"

	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)


// SortExecutor sorts the input tuples based on the provided ordering expressions.
// It is a blocking operator but uses lazy evaluation (sorts on first Next).
type SortExecutor struct {
	// Fill me in!
	plan *planner.SortNode
	child Executor
	desc *storage.RawTupleDesc	//layout of chikld's tuples for copying

	tuples []storage.Tuple 	//all child tuples
	pos int 	//tuples returned so far
	sorted bool 	// true if drained and sorted 
}

func NewSortExecutor(plan *planner.SortNode, child Executor) *SortExecutor {
	return &SortExecutor{
		plan: plan,
		child: child, 
		desc: storage.NewRawTupleDesc(plan.OutputSchema()),
	}
}

func (e *SortExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *SortExecutor) Init(ctx *ExecutorContext) error {
	e.tuples = nil
	e.pos = 0
	e.sorted = false

	return e.child.Init(ctx)
}

func (e *SortExecutor) Next() bool {
	if !e.sorted {		//read child into memory
		for e.child.Next() {
			e.tuples = append(e.tuples, e.child.Current().DeepCopy(e.desc))
		}
		if e.child.Error() != nil {
			return false
		}
		sort.SliceStable(e.tuples, func(i, j int) bool {
			return compareTuples(e.plan.OrderBy, e.tuples[i], e.tuples[j]) < 0 
		})
		e.sorted = true

	}
	
	if e.pos >= len(e.tuples) {
		return false
	}
	e.pos++
	return true
}

func (e *SortExecutor) Current() storage.Tuple {
	return e.tuples[e.pos-1]
}

func (e *SortExecutor) Error() error {
	return e.child.Error()
}

func (e *SortExecutor) Close() error {
	e.tuples = nil
	return e.child.Close()
}

// compares two tuples using ORDER BY clauses
// returns negative number if a comes first
// 			positive number if b comes first
//			0 if they tie on every clause

// NULL is the smallest value
// TopN dependent on this

func compareTuples (orderBy []planner.OrderByClause, a, b storage.Tuple) int {
	for _, clause := range orderBy {
		c := clause.Expr.Eval(a).Compare(clause.Expr.Eval(b))

		if c == 0 {
			continue
		}
		if clause.Direction == planner.SortOrderDescending {
			return -c
		}
		return c
	}
	return 0
}