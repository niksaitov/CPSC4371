package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// IndexScanExecutor executes a range scan over an index.
// It iterates through the B+Tree (or other index type) starting from a specific key
// and traversing in a specific direction (Forward or Backward).
type IndexScanExecutor struct {
	plan *planner.IndexScanNode
	idx  indexing.Index
	th   *TableHeap
	ctx  *ExecutorContext
	iter indexing.ScanIterator
	buf  []byte // Tuple buffer ReadTuple copies into, reused for every tuple.
	cur  storage.Tuple
	err  error
	open bool // Init called and Close not yet called.
}

// NewIndexScanExecutor creates a new IndexScanExecutor.
func NewIndexScanExecutor(plan *planner.IndexScanNode, index indexing.Index, tableHeap *TableHeap) *IndexScanExecutor {
	return &IndexScanExecutor{
		plan: plan,
		idx:  index,
		th:   tableHeap,
		buf:  make([]byte, tableHeap.StorageSchema().BytesPerTuple()),
	}
}

func (e *IndexScanExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *IndexScanExecutor) Init(ctx *ExecutorContext) error {
	e.ctx = ctx
	e.err = nil
	e.open = true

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
	common.Assert(e.open, "IndexScan: Next called before Init or after Close")
	if e.err != nil {
		return false
	}
	if !e.iter.Next() {
		e.err = e.iter.Error() // Nil at the normal end of the scan.
		return false
	}

	rid := e.iter.Value()
	if err := e.th.ReadTuple(e.ctx.txn, rid, e.buf, e.plan.ForUpdate); err != nil {
		e.err = err
		return false
	}
	e.cur = storage.FromRawTuple(e.buf, e.th.StorageSchema(), rid)
	return true
}

func (e *IndexScanExecutor) Current() storage.Tuple {
	common.Assert(e.open, "IndexScan: Current called before Init or after Close")
	return e.cur
}

func (e *IndexScanExecutor) Error() error {
	return e.err
}

func (e *IndexScanExecutor) Close() error {
	common.Assert(e.open, "IndexScan: Close called before Init or twice")
	e.open = false
	if e.iter == nil { // Init failed before an iterator was opened.
		return nil
	}
	err := e.iter.Close()
	e.iter = nil
	if err != nil && e.err == nil {
		e.err = err
	}
	return err
}
