package execution

import (
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// SeqScanExecutor implements a sequential scan over a table.
type SeqScanExecutor struct {
	// Fill me in!
	th   *TableHeap
	iter TableHeapIterator
	plan *planner.SeqScanNode
	buf  []byte
	cur  storage.Tuple
	err  error
}

// NewSeqScanExecutor creates a new SeqScanExecutor.
func NewSeqScanExecutor(plan *planner.SeqScanNode, tableHeap *TableHeap) *SeqScanExecutor {

	return &SeqScanExecutor{
		th:   tableHeap,
		plan: plan,
		buf:  make([]byte, tableHeap.StorageSchema().BytesPerTuple()),
	}
}

func (e *SeqScanExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *SeqScanExecutor) Init(context *ExecutorContext) error {

	e.err = nil

	if !e.iter.IsNil() {
		err := e.iter.Close()
		e.iter = TableHeapIterator{}
		if err != nil {
			e.err = err
			return err
		}
	}

	iter, err := e.th.Iterator(context.txn, e.plan.Mode, e.buf)
	if err != nil {
		e.err = err
		return err
	}
	e.iter = iter
	return nil
}

func (e *SeqScanExecutor) Next() bool {
	// No live iterator: Init not called, failed, or already closed.
	if e.err != nil || e.iter.IsNil() {
		return false
	}
	if !e.iter.Next() {
		e.err = e.iter.Error() // nil at normal end of scan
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
	return e.cur
}

func (e *SeqScanExecutor) Error() error {
	return e.err
}

func (e *SeqScanExecutor) Close() error {
	if e.iter.IsNil() {
		return nil
	}
	err := e.iter.Close()
	e.iter = TableHeapIterator{}
	if err != nil && e.err == nil {
		e.err = err
	}
	return err
}
