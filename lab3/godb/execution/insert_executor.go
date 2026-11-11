package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// InsertExecutor executes an INSERT query.
// It consumes tuples from its child (which could be a ValuesExecutor or a SELECT query),
// inserts them into the TableHeap, and updates all associated indexes.
//
// For this course, you may assume that the child does not read from the table you are inserting into
type InsertExecutor struct {
	modifyBase
	plan    *planner.InsertNode
	th      *TableHeap
	indexes []indexing.Index
	buf     []byte   // Serialized row, reused for every insert.
	keyBufs [][]byte // One key buffer per index, reused for every insert.
}

// NewInsertExecutor creates a new InsertExecutor.
func NewInsertExecutor(plan *planner.InsertNode, child Executor, tableHeap *TableHeap, indexes []indexing.Index) *InsertExecutor {
	return &InsertExecutor{
		modifyBase: modifyBase{name: "Insert", child: child},
		plan:       plan,
		th:         tableHeap,
		indexes:    indexes,
		buf:        make([]byte, tableHeap.StorageSchema().BytesPerTuple()),
		keyBufs:    newKeyBufs(indexes),
	}
}

func (e *InsertExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

// Next drains the child, inserting every row into the heap and all indexes,
// then emits a single tuple holding the number of inserted rows.
func (e *InsertExecutor) Next() bool {
	return e.run(e.insertRow)
}

func (e *InsertExecutor) insertRow(row storage.Tuple) error {
	// Child tuples may be virtual (e.g. from Values), so serialize before inserting.
	row = row.WriteToBuffer(e.buf, e.th.StorageSchema())
	rid, err := e.th.InsertTuple(e.ctx.txn, e.buf)
	if err != nil {
		return err
	}

	for i, idx := range e.indexes {
		key := buildKey(idx.Metadata(), row, e.keyBufs[i])
		if err := idx.InsertEntry(key, rid, e.ctx.txn); err != nil {
			return err
		}
	}
	return nil
}

// ====================================================================================================
// Shared helpers for the Insert, Delete and Update executors (formerly modify_base.go)
// ====================================================================================================

// modifyBase holds the lifecycle shared by the Insert, Delete and Update executors.
// Each of them drains its child, applies a per-row change to the table and its indexes,
// and then emits a single tuple holding the number of modified rows.
//
// Embedding executors get Init, Current, Close and Error for free, and implement Next
// by passing their per-row function to run, e.g. `return e.run(e.insertRow)`.
type modifyBase struct {
	name  string // Executor name, used in assert messages.
	child Executor
	ctx   *ExecutorContext
	open  bool // Init called and Close not yet called.
	err   error
	done  bool // Emitted count tuple?
	cur   storage.Tuple
}

func (b *modifyBase) Init(ctx *ExecutorContext) error {
	b.ctx = ctx
	b.err = nil
	b.done = false
	b.open = true // Set before child.Init so a failed Init can still be closed.

	// Executor contract: Init supports re-runs, so no need to close the child first.
	if err := b.child.Init(ctx); err != nil {
		b.err = err
		return err
	}
	return nil
}

// run drains the child, calling apply on every row, then emits the row count.
// On error it records the error and stops; undoing partial work is left to the txn layer.
func (b *modifyBase) run(apply func(row storage.Tuple) error) bool {
	common.Assert(b.open, "%s: Next called before Init or after Close", b.name)
	if b.err != nil || b.done {
		return false
	}
	b.done = true

	count := 0
	for b.child.Next() {
		if err := apply(b.child.Current()); err != nil {
			b.err = err
			return false
		}
		count++
	}

	// False from the child means either end of input or failure.
	if err := b.child.Error(); err != nil {
		b.err = err
		return false
	}

	b.cur = storage.FromValues(common.NewIntValue(int64(count)))
	return true
}

func (b *modifyBase) Current() storage.Tuple {
	common.Assert(b.open, "%s: Current called before Init or after Close", b.name)
	return b.cur
}

func (b *modifyBase) Error() error {
	return b.err
}

func (b *modifyBase) Close() error {
	common.Assert(b.open, "%s: Close called before Init or twice", b.name)
	b.open = false
	err := b.child.Close()
	if err != nil && b.err == nil {
		b.err = err
	}
	return err
}

// newKeyBufs allocates one key buffer per index, sized to that index's key.
func newKeyBufs(indexes []indexing.Index) [][]byte {
	bufs := make([][]byte, len(indexes))
	for i, idx := range indexes {
		bufs[i] = make([]byte, idx.Metadata().KeySize())
	}
	return bufs
}

// buildKey writes row's index key into buf and returns it as a Key.
// Key field k is table column md.ProjectionList[k], laid out per md.KeySchema.
// The Key aliases buf, so it is only valid until buf is reused.
func buildKey(md *indexing.IndexMetadata, row storage.Tuple, buf []byte) indexing.Key {
	for k, col := range md.ProjectionList {
		md.KeySchema.SetValue(buf, k, row.GetValue(col))
	}
	return md.AsKey(buf)
}
