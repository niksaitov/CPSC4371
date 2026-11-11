package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// LimitExecutor limits the number of tuples returned by the child executor.
type LimitExecutor struct {
	plan    *planner.LimitNode
	child   Executor
	emitted int  // Tuples returned so far in this run.
	open    bool // Init called and Close not yet called.
}

// NewLimitExecutor creates a new LimitExecutor.
func NewLimitExecutor(plan *planner.LimitNode, child Executor) *LimitExecutor {
	return &LimitExecutor{
		plan:  plan,
		child: child,
	}
}

func (e *LimitExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *LimitExecutor) Init(ctx *ExecutorContext) error {
	e.emitted = 0
	e.open = true
	return e.child.Init(ctx)
}

func (e *LimitExecutor) Next() bool {
	common.Assert(e.open, "Limit: Next called before Init or after Close")
	// Check the limit first so we never pull a tuple we would discard.
	if e.emitted >= e.plan.Limit || !e.child.Next() {
		return false
	}
	e.emitted++
	return true
}

func (e *LimitExecutor) Current() storage.Tuple {
	return e.child.Current()
}

func (e *LimitExecutor) Error() error {
	return e.child.Error()
}

func (e *LimitExecutor) Close() error {
	common.Assert(e.open, "Limit: Close called before Init or twice")
	e.open = false
	return e.child.Close()
}
