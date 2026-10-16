package execution

import (
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// DeleteExecutor executes a DELETE query.
// It iterates over the child (which produces the tuples to be deleted with all rows read),
// removes them from the TableHeap, and cleans up all associated Index entries.
type DeleteExecutor struct {
	modifyBase
	plan    *planner.DeleteNode
	th      *TableHeap
	indexes []indexing.Index
	keyBufs [][]byte // One key buffer per index, reused for every delete.
}

// NewDeleteExecutor creates a new DeleteExecutor.
func NewDeleteExecutor(plan *planner.DeleteNode, child Executor, tableHeap *TableHeap, indexes []indexing.Index) *DeleteExecutor {
	return &DeleteExecutor{
		modifyBase: modifyBase{name: "Delete", child: child},
		plan:       plan,
		th:         tableHeap,
		indexes:    indexes,
		keyBufs:    newKeyBufs(indexes),
	}
}

func (e *DeleteExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

// Next drains the child, deleting every row from the heap and all indexes,
// then emits a single tuple holding the number of deleted rows.
func (e *DeleteExecutor) Next() bool {
	return e.run(e.deleteRow)
}

func (e *DeleteExecutor) deleteRow(row storage.Tuple) error {
	rid := row.RID()
	if err := e.th.DeleteTuple(e.ctx.txn, rid); err != nil {
		return err
	}

	// row's values live in the child's buffer, which DeleteTuple doesn't touch.
	for i, idx := range e.indexes {
		key := buildKey(idx.Metadata(), row, e.keyBufs[i])
		if err := idx.DeleteEntry(key, rid, e.ctx.txn); err != nil {
			return err
		}
	}
	return nil
}
