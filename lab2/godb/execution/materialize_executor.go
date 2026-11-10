package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// MaterializeExecutor acts as a pipeline barrier.
// It consumes all tuples from its child during the first execution and stores them.
// Subsequent calls to Init/Next iterate over the stored tuples.
type MaterializeExecutor struct {
	plan  *planner.MaterializeNode
	child Executor
	idx   int // Next stored tuple to return in this run.

	// The snapshot of the child's output. Filled once, then kept across Init (and Close) calls.
	desc   *storage.RawTupleDesc
	buf    []byte            // Serialized tuples, desc.BytesPerTuple() bytes each.
	rids   []common.RecordID // RID of each stored tuple; len(rids) is the tuple count.
	filled bool              // The child has been fully drained into buf.

	cur  storage.Tuple
	err  error
	open bool // Init called and Close not yet called.
}

// NewMaterializeExecutor creates a new MaterializeExecutor.
func NewMaterializeExecutor(plan *planner.MaterializeNode, child Executor) *MaterializeExecutor {
	return &MaterializeExecutor{
		plan:  plan,
		child: child,
		desc:  storage.NewRawTupleDesc(plan.OutputSchema()),
	}
}

func (e *MaterializeExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

// Init drains the child on the first successful run; later runs only rewind and replay the snapshot.
func (e *MaterializeExecutor) Init(ctx *ExecutorContext) error {
	e.err = nil
	e.open = true
	e.idx = 0
	if !e.filled {
		e.err = e.fill(ctx)
	}
	return e.err
}

// fill runs the child once, copying every tuple into buf, and then closes the child.
// On error the snapshot is discarded and the next Init tries again.
func (e *MaterializeExecutor) fill(ctx *ExecutorContext) error {
	e.buf = e.buf[:0]
	e.rids = e.rids[:0]

	err := e.child.Init(ctx)
	if err == nil {
		sz := e.desc.BytesPerTuple()
		for e.child.Next() {
			// Copy, don't keep, the tuple: the child reuses its buffer on every Next.
			start := len(e.buf)
			e.buf = append(e.buf, make([]byte, sz)...)
			tup := e.child.Current()
			tup.WriteToBuffer(e.buf[start:], e.desc)
			e.rids = append(e.rids, tup.RID())
		}
		err = e.child.Error()
	}

	// The child is never run again, so release its resources (e.g. page pins) now, not at Close.
	if closeErr := e.child.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		e.filled = true
	}
	return err
}

func (e *MaterializeExecutor) Next() bool {
	common.Assert(e.open, "Materialize: Next called before Init or after Close")
	if e.err != nil || e.idx >= len(e.rids) {
		return false
	}

	// Build the view at read time: appends to buf may have moved it since the tuple was stored.
	sz := e.desc.BytesPerTuple()
	e.cur = storage.FromRawTuple(e.buf[e.idx*sz:(e.idx+1)*sz], e.desc, e.rids[e.idx])
	e.idx++
	return true
}

func (e *MaterializeExecutor) Current() storage.Tuple {
	common.Assert(e.open, "Materialize: Current called before Init or after Close")
	return e.cur
}

func (e *MaterializeExecutor) Error() error {
	return e.err
}

// Close ends this run. The child was already closed by fill, and the snapshot is kept so a
// later Init can replay it without re-running the child.
func (e *MaterializeExecutor) Close() error {
	common.Assert(e.open, "Materialize: Close called before Init or twice")
	e.open = false
	return nil
}
