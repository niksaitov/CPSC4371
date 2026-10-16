package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// ProjectionExecutor evaluates a list of expressions on the input tuples
// and produces a new tuple containing the results of those expressions.
type ProjectionExecutor struct {
	// Fill me in!
	plan  *planner.ProjectionNode
	child Executor
	vals  []common.Value
	cur   storage.Tuple
	open  bool // Init called and Close not yet called
}

// NewProjectionExecutor creates a new ProjectionExecutor.
func NewProjectionExecutor(plan *planner.ProjectionNode, child Executor) *ProjectionExecutor {
	return &ProjectionExecutor{
		plan:  plan,
		child: child,
		vals:  make([]common.Value, len(plan.Expressions)),
	}
}

func (e *ProjectionExecutor) PlanNode() planner.PlanNode {
	// ProjectionNode implements PlanNode, safe
	return e.plan
}

func (e *ProjectionExecutor) Init(ctx *ExecutorContext) error {
	e.open = true
	return e.child.Init(ctx)
}

func (e *ProjectionExecutor) Next() bool {
	common.Assert(e.open, "Projection: Next called before Init or after Close")
	if !e.child.Next() {
		return false
	}

	// evaluate once per tuple, reusing vals (only valid until the next Next call)
	tup := e.child.Current()
	for i, expr := range e.plan.Expressions {
		e.vals[i] = expr.Eval(tup)
	}
	e.cur = storage.FromValues(e.vals...)
	return true
}

func (e *ProjectionExecutor) Current() storage.Tuple {
	common.Assert(e.open, "Projection: Current called before Init or after Close")
	return e.cur
}

func (e *ProjectionExecutor) Error() error {
	return e.child.Error()
}

func (e *ProjectionExecutor) Close() error {
	common.Assert(e.open, "Projection: Close called before Init or twice")
	e.open = false
	return e.child.Close()
}
