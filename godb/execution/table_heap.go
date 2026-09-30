package execution

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"mit.edu/dsg/godb/catalog"
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/storage"
	"mit.edu/dsg/godb/transaction"
)

// TableHeap represents a physical table stored as a heap file on disk.
// It handles the insertion, update, deletion, and reading of tuples, managing
// interactions with the BufferPool, LockManager, and LogManager.
type TableHeap struct {
	oid         common.ObjectID
	desc        *storage.RawTupleDesc
	bufferPool  *storage.BufferPool
	logManager  storage.LogManager
	lockManager *transaction.LockManager

	// lastPage is the highest initialized heap page number, or -1 if the file is empty.
	// It is only advanced (under growMu) after the new page has been initialized.
	lastPage atomic.Int32
	growMu   sync.Mutex
}

// NewTableHeap creates a TableHeap and performs a metadata scan to initialize stats.
func NewTableHeap(table *catalog.Table, bufferPool *storage.BufferPool, logManager storage.LogManager, lockManager *transaction.LockManager) (*TableHeap, error) {

	if table == nil ||
		bufferPool == nil ||
		logManager == nil ||
		lockManager == nil {
		return nil, errors.New(
			"NewTableHeap: nil argument")
	}

	if len(table.Columns) == 0 {
		return nil, errors.New(
			"NewTableHeap: table contains no columns")
	}

	types := make([]common.Type, 0, len(table.Columns))
	for _, col := range table.Columns {
		types = append(types, col.Type)
	}

	th := &TableHeap{
		oid:         table.Oid,
		desc:        storage.NewRawTupleDesc(types),
		bufferPool:  bufferPool,
		logManager:  logManager,
		lockManager: lockManager}

	// Find the end of any existing data.
	file, err := bufferPool.StorageManager().GetDBFile(table.Oid)
	if err != nil {
		return nil, fmt.Errorf("NewTableHeap: cannot open file: %w", err)
	}
	numPages, err := file.NumPages()
	if err != nil {
		return nil, fmt.Errorf("NewTableHeap: cannot get page count: %w", err)
	}
	th.lastPage.Store(int32(numPages - 1))

	return th, nil
}

// StorageSchema returns the physical byte-layout descriptor of the tuples in this table.
func (tableHeap *TableHeap) StorageSchema() *storage.RawTupleDesc {
	return tableHeap.desc
}

// InsertTuple inserts a tuple into the TableHeap. It should find a free space, allocating if needed, and return the found slot.
func (tableHeap *TableHeap) InsertTuple(txn *transaction.TransactionContext, row storage.RawTuple) (common.RecordID, error) {

	if len(row) != tableHeap.desc.BytesPerTuple() {
		return common.RecordID{}, fmt.Errorf("InsertTuple: tuple is %d bytes, expected %d", len(row), tableHeap.desc.BytesPerTuple())
	}

	// Append-only; only the last page is ever a candidate.
	for {
		last := tableHeap.lastPage.Load()
		if last >= 0 {
			rid, ok, err := tableHeap.tryInsert(last, row)
			if err != nil || ok {
				return rid, err
			}
		}
		if err := tableHeap.growHeap(last); err != nil {
			return common.RecordID{}, err
		}
	}
}

// tryInsert attempts to place row in the given page. ok is false (with no error) if the page is full.
func (tableHeap *TableHeap) tryInsert(pageNum int32, row storage.RawTuple) (rid common.RecordID, ok bool, err error) {

	pid := common.PageID{Oid: tableHeap.oid, PageNum: pageNum}
	frame, err := tableHeap.bufferPool.GetPage(pid)
	if err != nil {
		return rid, false, fmt.Errorf("InsertTuple: cannot get page %d: %w", pageNum, err)
	}

	frame.PageLatch.Lock()
	hp := frame.AsHeapPage()
	slot := hp.FindFreeSlot()
	if slot == -1 {
		frame.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(frame, false)
		return rid, false, nil
	}

	rid = common.RecordID{PageID: pid, Slot: int32(slot)}
	copy(hp.AccessTuple(rid), row)
	hp.MarkAllocated(rid, true)
	frame.PageLatch.Unlock()
	tableHeap.bufferPool.UnpinPage(frame, true)
	return rid, true, nil
}

// growHeap appends and initializes one page, unless another thread already did so.
func (tableHeap *TableHeap) growHeap(seen int32) error {
	tableHeap.growMu.Lock()
	defer tableHeap.growMu.Unlock()

	if tableHeap.lastPage.Load() > seen {
		return nil
	}

	file, err := tableHeap.bufferPool.StorageManager().GetDBFile(tableHeap.oid)
	if err != nil {
		return fmt.Errorf("InsertTuple: cannot open file: %w", err)
	}
	pageNum, err := file.AllocatePage(1)
	if err != nil {
		return fmt.Errorf("InsertTuple: cannot allocate page: %w", err)
	}

	frame, err := tableHeap.bufferPool.GetPage(common.PageID{Oid: tableHeap.oid, PageNum: int32(pageNum)})
	if err != nil {
		return fmt.Errorf("InsertTuple: cannot get new page: %w", err)
	}
	frame.PageLatch.Lock()
	storage.InitializeHeapPage(tableHeap.desc, frame)
	frame.PageLatch.Unlock()
	tableHeap.bufferPool.UnpinPage(frame, true)

	tableHeap.lastPage.Store(int32(pageNum))
	return nil
}

var ErrTupleDeleted = errors.New("tuple has been deleted")

// DeleteTuple marks a tuple as deleted in the TableHeap. If the tuple has been deleted, return ErrTupleDeleted
func (tableHeap *TableHeap) DeleteTuple(txn *transaction.TransactionContext, rid common.RecordID) error {
	panic("unimplemented")
}

// ReadTuple reads the physical bytes of a tuple into the provided buffer. If forUpdate is true, read should acquire
// exclusive lock instead of shared. If the tuple has been deleted, return ErrTupleDeleted
func (tableHeap *TableHeap) ReadTuple(txn *transaction.TransactionContext, rid common.RecordID, buffer []byte, forUpdate bool) error {
	panic("unimplemented")
}

// UpdateTuple updates a tuple in-place with new binary data. If the tuple has been deleted, return ErrTupleDeleted.
func (tableHeap *TableHeap) UpdateTuple(txn *transaction.TransactionContext, rid common.RecordID, updatedTuple storage.RawTuple) error {
	panic("unimplemented")
}

// VacuumPage attempts to clean up deleted slots on a specific page.
// If slots are deleted AND no transaction holds a lock on them, they are marked as free.
// This is used to reclaim space in the background.
func (tableHeap *TableHeap) VacuumPage(pageID common.PageID) error {
	frame, err := tableHeap.bufferPool.GetPage(pageID)
	if err != nil {
		return fmt.Errorf("VacuumPage: cannot get page %v: %w", pageID, err)
	}

	frame.PageLatch.Lock()
	hp := frame.AsHeapPage()
	freed := false
	for slot := 0; slot < hp.NumSlots(); slot++ {
		rid := common.RecordID{PageID: pageID, Slot: int32(slot)}
		if !(hp.IsAllocated(rid) && hp.IsDeleted(rid)) {
			continue
		}
		hp.MarkAllocated(rid, false)
		freed = true
	}
	frame.PageLatch.Unlock()
	tableHeap.bufferPool.UnpinPage(frame, freed)
	return nil
}

// Iterator creates a new TableHeapIterator to scan the table. It acquires the supplied lock on the table (S, X, or SIX),
// and uses the supplied byte slice to fetch tuples in the returned iterator (for zero-allocation scanning).
func (tableHeap *TableHeap) Iterator(txn *transaction.TransactionContext, mode transaction.DBLockMode, buffer []byte) (TableHeapIterator, error) {
	panic("unimplemented")
}

// TableHeapIterator iterates over all valid (allocated and non-deleted) tuples in the heap.
type TableHeapIterator struct {
	// Fill me in!
}

// IsNil returns true if the TableHeapIterator is the default, uninitialized value
func (it *TableHeapIterator) IsNil() bool {
	panic("unimplemented")
}

// Next advances the iterator to the next valid tuple.
// It manages page pins automatically (unpinning the old page when moving to a new one).
func (it *TableHeapIterator) Next() bool {
	panic("unimplemented")
}

// CurrentTuple returns the raw bytes of the tuple at the current cursor position.
// The bytes are valid only until Next() is called again.
func (it *TableHeapIterator) CurrentTuple() storage.RawTuple {
	panic("unimplemented")
}

// CurrentRID returns the RecordID of the current tuple.
func (it *TableHeapIterator) CurrentRID() common.RecordID {
	panic("unimplemented")
}

// CurrentRID returns the first error encountered during iteration, if any.
func (it *TableHeapIterator) Error() error {
	panic("unimplemented")
}

// Close releases any resources associated with the TableHeapIterator
func (it *TableHeapIterator) Close() error {
	panic("unimplemented")
}
