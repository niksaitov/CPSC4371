package execution

import (
	"bytes"

	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// UpdateExecutor implements the execution logic for updating tuples in a table.
// It iterates over the tuples provided by its child executor, which represent the full value of the current row
// and its RID. It uses the expressions defined in the plan to calculate the new values for every column in the new row.
// The executor updates the table heap in-place and ensures that all relevant indexes are updated
// if the key columns have changed. It produces a single tuple containing the count of updated rows.
type UpdateExecutor struct {
	modifyBase
	plan       *planner.UpdateNode
	th         *TableHeap
	indexes    []indexing.Index
	vals       []common.Value // New column values, evaluated against the old row.
	buf        []byte         // Serialized new row, reused for every update.
	oldKeyBufs [][]byte       // One old-key buffer per index.
	newKeyBufs [][]byte       // One new-key buffer per index.
}

// NewUpdateExecutor creates a new UpdateExecutor.
func NewUpdateExecutor(plan *planner.UpdateNode, child Executor, tableHeap *TableHeap, indexes []indexing.Index) *UpdateExecutor {
	return &UpdateExecutor{
		modifyBase: modifyBase{name: "Update", child: child},
		plan:       plan,
		th:         tableHeap,
		indexes:    indexes,
		vals:       make([]common.Value, len(plan.Expressions)),
		buf:        make([]byte, tableHeap.StorageSchema().BytesPerTuple()),
		oldKeyBufs: newKeyBufs(indexes),
		newKeyBufs: newKeyBufs(indexes),
	}
}

func (e *UpdateExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *UpdateExecutor) OutputSchema() []common.Type {
	return e.plan.OutputSchema()
}

// Next drains the child, updating every row in place and fixing up indexes whose key changed,
// then emits a single tuple holding the number of updated rows.
func (e *UpdateExecutor) Next() bool {
	return e.run(e.updateRow)
}

func (e *UpdateExecutor) updateRow(oldRow storage.Tuple) error {
	rid := oldRow.RID()

	// Apply the SET clause: Expressions holds one expression per column (unchanged columns
	// are plain column references). Evaluate all of them against the old row before writing
	// anything, so e.g. a column swap reads the original values. The new row goes into our
	// own buffer, since old string values may point into the child's buffer.
	for i, expr := range e.plan.Expressions {
		e.vals[i] = expr.Eval(oldRow)
	}
	newRow := storage.FromValues(e.vals...).WriteToBuffer(e.buf, e.th.StorageSchema())

	// In place: the RID must not change, and the scan below us never sees the row again.
	if err := e.th.UpdateTuple(e.ctx.txn, rid, e.buf); err != nil {
		return err
	}

	// Only indexes whose key bytes changed need their entry moved
	// (delete old key, insert new key, same RID).
	for i, idx := range e.indexes {
		md := idx.Metadata()
		oldKey := buildKey(md, oldRow, e.oldKeyBufs[i])
		newKey := buildKey(md, newRow, e.newKeyBufs[i])
		if bytes.Equal(oldKey.RawTuple, newKey.RawTuple) {
			continue // Key columns unchanged.
		}
		if err := idx.DeleteEntry(oldKey, rid, e.ctx.txn); err != nil {
			return err
		}
		if err := idx.InsertEntry(newKey, rid, e.ctx.txn); err != nil {
			return err
		}
	}
	return nil
}
