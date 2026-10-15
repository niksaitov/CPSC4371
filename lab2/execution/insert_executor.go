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
	// Fill me in!
	plan    *planner.InsertNode
	child   Executor
	th      *TableHeap
	indexes []indexing.Index
	ctx     *ExecutorContext
	open    bool // Init called and Close not yet called.
	err     error
	buf     []byte   // Serialized row, reused for every insert.
	keyBufs [][]byte // One key buffer per index, reused for every insert.
	done    bool     // Emitted count tuple?
	cur     storage.Tuple
}

func NewInsertExecutor(plan *planner.InsertNode, child Executor, tableHeap *TableHeap, indexes []indexing.Index) *InsertExecutor {
	e := &InsertExecutor{
		plan:    plan,
		child:   child,
		th:      tableHeap,
		indexes: indexes,
	}
	e.buf = make([]byte, tableHeap.StorageSchema().BytesPerTuple())
	e.keyBufs = make([][]byte, len(indexes))
	for i, idx := range indexes {
		e.keyBufs[i] = make([]byte, idx.Metadata().KeySize())
	}
	return e
}

func (e *InsertExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *InsertExecutor) Init(ctx *ExecutorContext) error {

	e.ctx = ctx
	e.err = nil
	e.done = false
	e.open = true // set before child.Init so a failed Init can still be closed

	// The child's own Init handles re-runs, so no need to close it first.
	if err := e.child.Init(ctx); err != nil {
		e.err = err
		return err
	}
	return nil
}

// Next drains the child, inserting every row into the heap and all indexes, 
// then emits a single tuple holding the number of inserted rows. 
// On error it records the error and stops; undoing partial work is left to the txn layer.
func (e *InsertExecutor) Next() bool {
	common.Assert(e.open, "Insert: Next called before Init or after Close")
	if e.err != nil || e.done {
		return false
	}
	e.done = true

	schema := e.th.StorageSchema()
	count := 0
	for e.child.Next() {
		row := e.child.Current().WriteToBuffer(e.buf, schema)
		rid, err := e.th.InsertTuple(e.ctx.txn, e.buf)
		if err != nil {
			e.err = err
			return false
		}

		for i, idx := range e.indexes {
			md := idx.Metadata()
			for k, col := range md.ProjectionList {
				md.KeySchema.SetValue(e.keyBufs[i], k, row.GetValue(col))
			}
			if err := idx.InsertEntry(md.AsKey(e.keyBufs[i]), rid, e.ctx.txn); err != nil {
				e.err = err
				return false
			}
		}
		count++
	}

	// False from the child means either end of input or failure.
	if err := e.child.Error(); err != nil {
		e.err = err
		return false
	}

	e.cur = storage.FromValues(common.NewIntValue(int64(count)))
	return true
}

func (e *InsertExecutor) Current() storage.Tuple {
	common.Assert(e.open, "Insert: Current called before Init or after Close")
	return e.cur
}

func (e *InsertExecutor) Close() error {
	common.Assert(e.open, "Insert: Close called before Init or twice")
	e.open = false
	err := e.child.Close()
	if err != nil && e.err == nil {
		e.err = err
	}
	return err
}

func (e *InsertExecutor) Error() error {
	return e.err
}
