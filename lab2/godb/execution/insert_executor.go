package execution

import (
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
