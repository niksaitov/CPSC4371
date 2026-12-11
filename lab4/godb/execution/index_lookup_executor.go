package execution

import (
	"errors"

	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// IndexLookupExecutor implements a Point Lookup using an index. Unlike a full Index Scan, which iterates over a
// range of keys, this executor efficiently retrieves only the tuples that match a specific equality key
// (e.g., "SELECT * FROM users WHERE id = 5").
type IndexLookupExecutor struct {
	plan   *planner.IndexLookupNode
	idx    indexing.Index
	th     *TableHeap
	ctx    *ExecutorContext
	rids   []common.RecordID // Matching RIDs, fetched in Init.
	pos    int               // Index of the next RID to read.
	buf    []byte            // Tuple buffer ReadTuple copies into, reused for every tuple.
	keyBuf []byte            // Scratch buffer for rebuilding the tuple's index key.
	cur    storage.Tuple
	err    error
	open   bool // Init called and Close not yet called.
}

// NewIndexLookupExecutor creates a new IndexLookupExecutor.
func NewIndexLookupExecutor(plan *planner.IndexLookupNode, index indexing.Index, tableHeap *TableHeap) *IndexLookupExecutor {
	return &IndexLookupExecutor{
		plan:   plan,
		idx:    index,
		th:     tableHeap,
		buf:    make([]byte, tableHeap.StorageSchema().BytesPerTuple()),
		keyBuf: make([]byte, index.Metadata().KeySize()),
	}
}

func (e *IndexLookupExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *IndexLookupExecutor) Init(ctx *ExecutorContext) error {
	e.ctx = ctx
	e.err = nil
	e.pos = 0
	e.open = true

	// Reuse the RID buffer across Init calls.
	e.rids, e.err = e.idx.ScanKey(e.plan.EqualityKey, e.rids[:0], ctx.txn)
	return e.err
}

func (e *IndexLookupExecutor) Next() bool {
	common.Assert(e.open, "IndexLookup: Next called before Init or after Close")
	if e.err != nil || e.pos >= len(e.rids) {
		return false
	}

	for e.pos < len(e.rids) {
		rid := e.rids[e.pos]
		e.pos++

		err := e.th.ReadTuple(e.ctx.txn, rid, e.buf, e.plan.ForUpdate)

		// Ignore logical deletions. Index entry removal is deferred until commit.
		if errors.Is(err, ErrTupleDeleted) {
			continue
		}

		// If got here, err != ErrTupleDeleted.
		if err != nil {
			e.err = err
			return false
		}

		e.cur = storage.FromRawTuple(e.buf, e.th.StorageSchema(), rid)
		key := buildKey(e.idx.Metadata(), e.cur, e.keyBuf)

		// Stale entry. Key updated.
		if !key.Equals(e.plan.EqualityKey) {
			continue
		}
		return true
	}

	return false
}

func (e *IndexLookupExecutor) Current() storage.Tuple {
	common.Assert(e.open, "IndexLookup: Current called before Init or after Close")
	return e.cur
}

func (e *IndexLookupExecutor) Error() error {
	return e.err
}

func (e *IndexLookupExecutor) Close() error {
	common.Assert(e.open, "IndexLookup: Close called before Init or twice")
	e.open = false
	// No iterator to release; drop the fetched RIDs.
	e.rids = e.rids[:0]
	e.pos = 0
	return nil
}
