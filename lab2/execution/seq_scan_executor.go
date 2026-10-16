package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// SeqScanExecutor implements a sequential scan over a table.
type SeqScanExecutor struct {
	plan *planner.SeqScanNode
	th   *TableHeap
	iter TableHeapIterator
	buf  []byte // Tuple buffer the iterator copies into, reused for every tuple.
	cur  storage.Tuple
	err  error
	open bool // Init called and Close not yet called.
}

// NewSeqScanExecutor creates a new SeqScanExecutor.
func NewSeqScanExecutor(plan *planner.SeqScanNode, tableHeap *TableHeap) *SeqScanExecutor {
	return &SeqScanExecutor{
		plan: plan,
		th:   tableHeap,
		buf:  make([]byte, tableHeap.StorageSchema().BytesPerTuple()),
	}
}

func (e *SeqScanExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *SeqScanExecutor) Init(ctx *ExecutorContext) error {
	e.err = nil
	e.open = true

	if !e.iter.IsNil() {
		err := e.iter.Close()
		e.iter = TableHeapIterator{}
		if err != nil {
			e.err = err
			return err
		}
	}

	iter, err := e.th.Iterator(ctx.txn, e.plan.Mode, e.buf)
	if err != nil {
		e.err = err
		return err
	}
	e.iter = iter
	return nil
}

func (e *SeqScanExecutor) Next() bool {
	common.Assert(e.open, "SeqScan: Next called before Init or after Close")
	if e.err != nil {
		return false
	}
	if !e.iter.Next() {
		e.err = e.iter.Error() // Nil at the normal end of the scan.
		return false
	}

	e.cur = storage.FromRawTuple(
		e.iter.CurrentTuple(),
		e.th.StorageSchema(),
		e.iter.CurrentRID(),
	)
	return true
}

func (e *SeqScanExecutor) Current() storage.Tuple {
	common.Assert(e.open, "SeqScan: Current called before Init or after Close")
	return e.cur
}

func (e *SeqScanExecutor) Error() error {
	return e.err
}

func (e *SeqScanExecutor) Close() error {
	common.Assert(e.open, "SeqScan: Close called before Init or twice")
	e.open = false
	if e.iter.IsNil() { // Init failed before an iterator was opened.
		return nil
	}
	err := e.iter.Close()
	e.iter = TableHeapIterator{}
	if err != nil && e.err == nil {
		e.err = err
	}
	return err
}
