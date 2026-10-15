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

	if !e.iter.IsNil() {
		e.iter.Close()
		e.iter = TableHeapIterator{}
	}

	iter, err := e.th.Iterator(context.txn, e.plan.Mode, e.buf)
	if err != nil {
		return err
	}
	e.iter = iter
	return nil
}

func (e *SeqScanExecutor) Next() bool {
	ok := e.iter.Next()
	if !ok {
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
	return e.iter.Error()
}

func (e *SeqScanExecutor) Close() error {
	err := e.iter.Close()
	e.iter = TableHeapIterator{}
	return err
}
