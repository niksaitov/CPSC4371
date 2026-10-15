package execution

import (
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// IndexScanExecutor executes a range scan over an index.
// It iterates through the B+Tree (or other index type) starting from a specific key
// and traversing in a specific direction (Forward or Backward).
type IndexScanExecutor struct {
	// Fill me in!
	plan *planner.IndexScanNode
	idx  indexing.Index
	th   *TableHeap
	iter indexing.ScanIterator
	ctx  *ExecutorContext
	buf  []byte
	cur	 storage.Tuple
	err  error
}

func NewIndexScanExecutor(plan *planner.IndexScanNode, index indexing.Index, tableHeap *TableHeap) *IndexScanExecutor {
	return &IndexScanExecutor{
		plan: plan,
		idx:  index,
		th:   tableHeap,
		buf:  make([]byte, tableHeap.desc.BytesPerTuple()),
	}
}

func (e *IndexScanExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *IndexScanExecutor) Init(ctx *ExecutorContext) error {

	e.ctx = ctx
	e.err = nil

	if e.iter != nil {
		err := e.iter.Close()
		e.iter = nil
		if err != nil {
			e.err = err
			return err
		}
	}

	iter, err := e.idx.Scan(e.plan.StartKey, e.plan.Direction, ctx.txn)
	if err != nil {
		e.err = err
		return err
	}
	e.iter = iter
	return nil
}

func (e *IndexScanExecutor) Next() bool {
	// No live iterator: Init not called, failed, or already closed.
	if e.err != nil || e.iter == nil {
		return false
	}
	if !e.iter.Next() {
		e.err = e.iter.Error() // nil at normal end of scan
		return false
	}

	rid := e.iter.Value()
	if err := e.th.ReadTuple(e.ctx.txn, rid, e.buf, e.plan.ForUpdate); err != nil {
		e.err = err
		return false
	}
	e.cur = storage.FromRawTuple(e.buf, e.th.desc, rid)
	return true
}

func (e *IndexScanExecutor) Current() storage.Tuple {
	return e.cur
}

func (e *IndexScanExecutor) Close() error {
	if e.iter == nil {
		return nil
	}
	err := e.iter.Close()
	e.iter = nil
	if err != nil && e.err == nil {
		e.err = err
	}
	return err
}

func (e *IndexScanExecutor) Error() error {
	return e.err
}
