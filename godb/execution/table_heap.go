package execution

import (
	"bytes"
	"errors"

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
}

// NewTableHeap creates a TableHeap and performs a metadata scan to initialize stats.
func NewTableHeap(table *catalog.Table, bufferPool *storage.BufferPool, logManager storage.LogManager, lockManager *transaction.LockManager) (*TableHeap, error) {
	panic("unimplemented")
}

// StorageSchema returns the physical byte-layout descriptor of the tuples in this table.
func (tableHeap *TableHeap) StorageSchema() *storage.RawTupleDesc {
	return tableHeap.desc
}

// InsertTuple inserts a tuple into the TableHeap. It should find a free space, allocating if needed, and return the found slot.
func (tableHeap *TableHeap) InsertTuple(txn *transaction.TransactionContext, row storage.RawTuple) (common.RecordID, error) {
	panic("unimplemented")
}

var ErrTupleDeleted = errors.New("tuple has been deleted")
var ErrTupleNotFound = errors.New("tuple was not found")

// DeleteTuple marks a tuple as deleted in the TableHeap. If the tuple has been deleted, return ErrTupleDeleted
func (tableHeap *TableHeap) DeleteTuple(txn *transaction.TransactionContext, rid common.RecordID) error {
	page, err := tableHeap.bufferPool.GetPage(rid.PageID)

	if err != nil {
		return err
	}

	page.PageLatch.Lock()
	heapPage := page.AsHeapPage()

	if int(rid.Slot) < 0 || int(rid.Slot) >= heapPage.NumSlots() {
		page.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleNotFound	
	}

	if !heapPage.IsAllocated(rid) {
		page.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleNotFound
	}

	if heapPage.IsDeleted(rid) {
		// deleted tuple
		page.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleDeleted
	}

	heapPage.MarkDeleted(rid, true)
	page.PageLatch.Unlock()
	tableHeap.bufferPool.UnpinPage(page, true)
	return nil
}

// ReadTuple reads the physical bytes of a tuple into the provided buffer. If forUpdate is true, read should acquire
// exclusive lock instead of shared. If the tuple has been deleted, return ErrTupleDeleted

func (tableHeap *TableHeap) ReadTuple(txn *transaction.TransactionContext, rid common.RecordID, buffer []byte, forUpdate bool) error {
	page, err := tableHeap.bufferPool.GetPage(rid.PageID)
	if err != nil {
		return err
	}

	page.PageLatch.RLock()
	heapPage := page.AsHeapPage()

	if int(rid.Slot) < 0 || int(rid.Slot) >= heapPage.NumSlots() {
		page.PageLatch.RUnlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleNotFound	
	}

	if !heapPage.IsAllocated(rid) {
		page.PageLatch.RUnlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleNotFound
	}

	if heapPage.IsDeleted(rid) {
		// deleted tuple
		
		page.PageLatch.RUnlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleDeleted
	}

	//otherwise, live tuple
	tuple := heapPage.AccessTuple(rid)
	copy(buffer, tuple)

	page.PageLatch.RUnlock()
	tableHeap.bufferPool.UnpinPage(page, false)
	return nil
}

// UpdateTuple updates a tuple in-place with new binary data. If the tuple has been deleted, return ErrTupleDeleted.
func (tableHeap *TableHeap) UpdateTuple(txn *transaction.TransactionContext, rid common.RecordID, updatedTuple storage.RawTuple) error {
	page, err := tableHeap.bufferPool.GetPage(rid.PageID)
	if err != nil {
		return err
	}

	page.PageLatch.Lock()
	heapPage := page.AsHeapPage()

	if int(rid.Slot) < 0 || int(rid.Slot) >= heapPage.NumSlots() {
		page.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleNotFound	
	}
	
	if !heapPage.IsAllocated(rid) {
		// never used slot
		page.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleNotFound
	}
	if heapPage.IsDeleted(rid) {
		// deleted tuple
		page.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(page, false)
		return ErrTupleDeleted
	}

	tuple := heapPage.AccessTuple(rid)
	copy(tuple, updatedTuple)

	page.PageLatch.Unlock()
	tableHeap.bufferPool.UnpinPage(page, true)
	return nil
}

// VacuumPage attempts to clean up deleted slots on a specific page.
// If slots are deleted AND no transaction holds a lock on them, they are marked as free.
// This is used to reclaim space in the background.
func (tableHeap *TableHeap) VacuumPage(pageID common.PageID) error {
	panic("unimplemented")
}

// Iterator creates a new TableHeapIterator to scan the table. It acquires the supplied lock on the table (S, X, or SIX),
// and uses the supplied byte slice to fetch tuples in the returned iterator (for zero-allocation scanning).
func (tableHeap *TableHeap) Iterator(txn *transaction.TransactionContext, mode transaction.DBLockMode, buffer []byte) (TableHeapIterator, error) {
	return TableHeapIterator{
		tableHeap: tableHeap,
		buffer: buffer,
		rid: common.RecordID{
			PageID: common.PageID{Oid: tableHeap.oid, PageNum: 0},
			Slot: -1,
		},
	}, nil
}

// TableHeapIterator iterates over all valid (allocated and non-deleted) tuples in the heap.
type TableHeapIterator struct {
	// Fill me in!
	tableHeap 		*TableHeap
	currentPage 	*storage.PageFrame
	rid 			common.RecordID
	buffer 			[]byte
	err				error
}

// IsNil returns true if the TableHeapIterator is the default, uninitialized value
func (it *TableHeapIterator) IsNil() bool {
	return it.tableHeap == nil
}

// Next advances the iterator to the next valid tuple.
// It manages page pins automatically (unpinning the old page when moving to a new one).
func (it *TableHeapIterator) Next() bool {
	if it.err != nil {
		return false
	}

	for {

		//fiorst pin a page
		if it.currentPage == nil {

			//if this case runs, it has scanned through all pages
			if int64(it.rid.PageID.PageNum) > int64(it.tableHeap.lastPage.Load()) {
				return false // past last page
			}

			page, err := it.tableHeap.bufferPool.GetPage(it.rid.PageID)
			if err != nil {
				it.err = err
				return false
			}

			it.currentPage = page
		}

		// page latch and begin iterating
		it.currentPage.PageLatch.RLock()
		heapPage := it.currentPage.AsHeapPage()

		for {
			it.rid.Slot++

			// if this case runs, the iterator ran past the end of the page
			if int(it.rid.Slot) >= heapPage.NumSlots() {
				it.currentPage.PageLatch.RUnlock()
				it.tableHeap.bufferPool.UnpinPage(it.currentPage, false)
				it.currentPage = nil
				it.rid.PageID.PageNum++
				it.rid.Slot = -1
				break
			}

			//live tuple case
			if heapPage.IsAllocated(it.rid) && !heapPage.IsDeleted(it.rid) {
				copy(it.buffer, heapPage.AccessTuple(it.rid))
				it.currentPage.PageLatch.RUnlock()
				return true
			}
		}
	}
}

// CurrentTuple returns the raw bytes of the tuple at the current cursor position.
// The bytes are valid only until Next() is called again.
func (it *TableHeapIterator) CurrentTuple() storage.RawTuple {
	return it.buffer
}

// CurrentRID returns the RecordID of the current tuple.
func (it *TableHeapIterator) CurrentRID() common.RecordID {
	return it.rid
}

// CurrentRID returns the first error encountered during iteration, if any.
func (it *TableHeapIterator) Error() error {
	return it.err
}

// Close releases any resources associated with the TableHeapIterator
func (it *TableHeapIterator) Close() error {
	if it.currentPage != nil {
		it.tableHeap.bufferPool.UnpinPage(it.currentPage, false)
		it.currentPage = nil
	}
	return nil
}
