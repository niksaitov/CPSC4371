package execution

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"encoding/binary"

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
	// Allow lockManager to be nil for basic executor tests.
	// LATER TODO: check if lockManager is allowed to be null in later labs.
	if table == nil ||
		bufferPool == nil ||
		logManager == nil {
		return nil, errors.New("NewTableHeap: nil argument")
	}

	if len(table.Columns) == 0 {
		return nil, errors.New("NewTableHeap: table contains no columns")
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
		lockManager: lockManager,
	}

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
// Unconditionally acquires a table IX lock.
func (tableHeap *TableHeap) InsertTuple(txn *transaction.TransactionContext, row storage.RawTuple) (common.RecordID, error) {
	if txn != nil {
		tableTag := transaction.NewTableLockTag(tableHeap.oid)
		err := txn.AcquireLock(tableTag, transaction.LockModeIX)
		if err != nil {
			return common.RecordID{}, err
		}
	}

	if len(row) != tableHeap.desc.BytesPerTuple() {
		return common.RecordID{}, fmt.Errorf("InsertTuple: tuple is %d bytes, expected %d", len(row), tableHeap.desc.BytesPerTuple())
	}

	// Append-only; only the last page is a candidate.
	for {
		last := tableHeap.lastPage.Load()
		if last >= 0 {
			rid, ok, err := tableHeap.tryInsert(last, row, txn)
			if err != nil || ok {
				return rid, err
			}
		}
		err := tableHeap.growHeap(last)
		if err != nil {
			return common.RecordID{}, err
		}
	}
}

// tryInsert attempts to place row in the given page. ok is false (with no error) if the page is full.
// Acquires a tuple X lock if a slot for a new row is found.
// Creates a new log entry after the lock is a acquired.
func (tableHeap *TableHeap) tryInsert(pageNum int32, row storage.RawTuple, txn *transaction.TransactionContext) (rid common.RecordID, ok bool, err error) {
	pid := common.PageID{Oid: tableHeap.oid, PageNum: pageNum}
	frame, err := tableHeap.bufferPool.GetPage(pid)
	if err != nil {
		return rid, false, fmt.Errorf("InsertTuple: cannot get page %d: %w", pageNum, err)
	}

	frame.PageLatch.Lock()

	if binary.LittleEndian.Uint16(frame.Bytes[10:12]) == 0 {
		storage.InitializeHeapPage(tableHeap.desc, frame)
	}

	hp := frame.AsHeapPage()
	slot := hp.FindFreeSlot()
	
	if slot == -1 {
		frame.PageLatch.Unlock()
		tableHeap.bufferPool.UnpinPage(frame, false)
		return rid, false, nil
	}

	rid = common.RecordID{PageID: pid, Slot: int32(slot)}

	if txn != nil {
		tupleTag := transaction.NewTupleLockTag(rid)
		// Note from Nikita: Normally, acquiring a lock while holding a latch
		// is a bad idea since it may block and cause an undetectable lock-latch deadlock.
		// This is safe if acquiring the lock never blocks, which happens if:
		// 	1) Vacuum page only frees when LockHeld is false.
		// 	2) Undoing an insert in Abort marks the slot deleted not freed,
		// 	   so no one can grab it before Abort finishes.
		err = txn.AcquireLock(tupleTag, transaction.LockModeX)
		if err != nil {
			frame.PageLatch.Unlock()
			tableHeap.bufferPool.UnpinPage(frame, false)
			return rid, false, err
		}

		record := txn.NewInsertRecord(rid, row)
		lsn, err := tableHeap.logManager.Append(record)
		if err != nil {
			txn.DiscardLastLogRecord()
			frame.PageLatch.Unlock()
			tableHeap.bufferPool.UnpinPage(frame, false)
			return rid, false, err
		}
		frame.MonotonicallyUpdateLSN(lsn)
	}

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
var ErrTupleNotFound = errors.New("tuple was not found")

// checkPage returns ErrTupleNotFound if pid cannot name an initialized page of this table.
func (tableHeap *TableHeap) checkPage(pid common.PageID) error {
	if pid.Oid != tableHeap.oid || pid.PageNum < 0 || pid.PageNum > tableHeap.lastPage.Load() {
		return ErrTupleNotFound
	}
	return nil
}

// accessLive pins and latches rid's page (exclusively if write), and verifies rid names a live tuple:
// ErrTupleNotFound if the slot is out of range or unallocated, ErrTupleDeleted if it is logically deleted.
// On success the caller must call release(dirty), which unlatches and unpins the page, and may use frame until then.
// On error nothing is held.
func (tableHeap *TableHeap) accessLive(rid common.RecordID, write bool) (frame *storage.PageFrame, release func(dirty bool), err error) {
	err = tableHeap.checkPage(rid.PageID)
	if err != nil {
		return nil, nil, err
	}
	frame, err = tableHeap.bufferPool.GetPage(rid.PageID)
	if err != nil {
		return nil, nil, err
	}

	release = func(dirty bool) {
		if write {
			frame.PageLatch.Unlock()
		} else {
			frame.PageLatch.RUnlock()
		}
		tableHeap.bufferPool.UnpinPage(frame, dirty)
	}
	if write {
    	frame.PageLatch.Lock()
	} else {
    	frame.PageLatch.RLock()
	}

	// An allocated disk page may not have been initialized yet.
	if binary.LittleEndian.Uint16(frame.Bytes[10:12]) == 0 {
    	release(false)
    	return nil, nil, ErrTupleNotFound
	}

	hp := frame.AsHeapPage()

	switch {
	case rid.Slot < 0 || int(rid.Slot) >= hp.NumSlots() || !hp.IsAllocated(rid):
		err = ErrTupleNotFound
	case hp.IsDeleted(rid):
		err = ErrTupleDeleted
	}
	if err != nil {
		release(false)
		return nil, nil, err
	}
	return frame, release, nil
}

// lockTuple acquires tableMode on this table, then tupleMode on rid, on behalf of txn.
// It must be called before latching rid's page. A nil txn is takes no locks.
func (tableHeap *TableHeap) lockTuple(txn *transaction.TransactionContext, rid common.RecordID, tableMode, tupleMode transaction.DBLockMode) error {
	if txn == nil {
		return nil
	}

	tableTag := transaction.NewTableLockTag(tableHeap.oid)
	err := txn.AcquireLock(tableTag, tableMode)
	if err != nil {
		return err
	}

	tupleTag := transaction.NewTupleLockTag(rid)
	return txn.AcquireLock(tupleTag, tupleMode)
}

// DeleteTuple marks a tuple as deleted in the TableHeap. If the tuple has been deleted, return ErrTupleDeleted.
// Unconditonally acquires a table IX lock and tuple X lock.
func (tableHeap *TableHeap) DeleteTuple(txn *transaction.TransactionContext, rid common.RecordID) error {
	err := tableHeap.lockTuple(txn, rid, transaction.LockModeIX, transaction.LockModeX)
	if err != nil {
		return err
	}

	frame, release, err := tableHeap.accessLive(rid, true)
	if err != nil {
		return err
	}

	if txn != nil {
		record := txn.NewDeleteRecord(rid)
		lsn, err := tableHeap.logManager.Append(record)
		if err != nil {
			txn.DiscardLastLogRecord()
			release(false)
			return err
		}
		frame.MonotonicallyUpdateLSN(lsn)
	}

	frame.AsHeapPage().MarkDeleted(rid, true)
	release(true)
	return nil
}

// ReadTuple reads the physical bytes of a tuple into the provided buffer. If forUpdate is true, read should acquire
// exclusive lock instead of shared. If the tuple has been deleted, return ErrTupleDeleted.
// Unconditonally acquires a table IS lock and tuple S lock.
// If for update, unconditonally acquires a table IX lock and tuple X lock instead.
func (tableHeap *TableHeap) ReadTuple(txn *transaction.TransactionContext, rid common.RecordID, buffer []byte, forUpdate bool) error {
	tableMode, tupleMode := transaction.LockModeIS, transaction.LockModeS
	if forUpdate {
		tableMode, tupleMode = transaction.LockModeIX, transaction.LockModeX
	}
	err := tableHeap.lockTuple(txn, rid, tableMode, tupleMode)
	if err != nil {
		return err
	}

	if len(buffer) < tableHeap.desc.BytesPerTuple() {
		return fmt.Errorf("ReadTuple: buffer is %d bytes, need %d", len(buffer), tableHeap.desc.BytesPerTuple())
	}

	frame, release, err := tableHeap.accessLive(rid, false)
	if err != nil {
		return err
	}
	copy(buffer, frame.AsHeapPage().AccessTuple(rid))
	release(false)
	return nil
}

// UpdateTuple updates a tuple in-place with new binary data. If the tuple has been deleted, return ErrTupleDeleted.
// Unconditonally acquires a table IX lock and tuple X lock.
func (tableHeap *TableHeap) UpdateTuple(txn *transaction.TransactionContext, rid common.RecordID, updatedTuple storage.RawTuple) error {
	err := tableHeap.lockTuple(txn, rid, transaction.LockModeIX, transaction.LockModeX)
	if err != nil {
		return err
	}

	if len(updatedTuple) != tableHeap.desc.BytesPerTuple() {
		return fmt.Errorf("UpdateTuple: tuple is %d bytes, expected %d", len(updatedTuple), tableHeap.desc.BytesPerTuple())
	}

	frame, release, err := tableHeap.accessLive(rid, true)
	if err != nil {
		return err
	}

	hp := frame.AsHeapPage()
	oldTuple := hp.AccessTuple(rid)

	if txn != nil {
		record := txn.NewUpdateRecord(rid, oldTuple, updatedTuple)
		lsn, err := tableHeap.logManager.Append(record)
		if err != nil {
			txn.DiscardLastLogRecord()
			release(false)
			return err
		}
		frame.MonotonicallyUpdateLSN(lsn)
	}

	copy(hp.AccessTuple(rid), updatedTuple)
	release(true)
	return nil
}

// VacuumPage attempts to clean up deleted slots on a specific page.
// If slots are deleted AND no transaction holds a lock on them, they are marked as free.
// This is used to reclaim space in the background.
func (tableHeap *TableHeap) VacuumPage(pageID common.PageID) error {
	err := tableHeap.checkPage(pageID)
	if err != nil {
		return fmt.Errorf("VacuumPage: page %v: %w", pageID, err)
	}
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
		// Skip this check if no LockManager provided.
		// If there is a LockManager, check that no one holds the lock on this slot.
		if tableHeap.lockManager != nil {
			slotTag := transaction.NewTupleLockTag(rid)
			if tableHeap.lockManager.LockHeld(slotTag) {
				continue
			}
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
	if txn != nil {
		tableTag := transaction.NewTableLockTag(tableHeap.oid)
		err := txn.AcquireLock(tableTag, mode)
		if err != nil {
			return TableHeapIterator{}, err
		}
	}

	return TableHeapIterator{
		tableHeap: tableHeap,
		buffer:    buffer,
		rid: common.RecordID{
			PageID: common.PageID{Oid: tableHeap.oid, PageNum: 0},
			Slot:   -1,
		},
	}, nil
}

// TableHeapIterator iterates over all valid (allocated and non-deleted) tuples in the heap.
type TableHeapIterator struct {
	tableHeap   *TableHeap
	currentPage *storage.PageFrame
	rid         common.RecordID
	buffer      []byte
	err         error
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
		// First pin a page.
		if it.currentPage == nil {
			// Past the last page: the scan is done.
			if int64(it.rid.PageID.PageNum) > int64(it.tableHeap.lastPage.Load()) {
				return false
			}

			page, err := it.tableHeap.bufferPool.GetPage(it.rid.PageID)
			if err != nil {
				it.err = err
				return false
			}

			it.currentPage = page
		}

		// Latch the page and scan its slots.
		it.currentPage.PageLatch.RLock()

		if binary.LittleEndian.Uint16(it.currentPage.Bytes[10:12]) == 0 {
			it.currentPage.PageLatch.RUnlock()
			it.tableHeap.bufferPool.UnpinPage(it.currentPage, false)

			it.currentPage = nil
			it.rid.PageID.PageNum++
			it.rid.Slot = -1

			continue
		}

		heapPage := it.currentPage.AsHeapPage()

		for {
			it.rid.Slot++

			// Ran past the end of the page: unpin it and move to the next one.
			if int(it.rid.Slot) >= heapPage.NumSlots() {
				it.currentPage.PageLatch.RUnlock()
				it.tableHeap.bufferPool.UnpinPage(it.currentPage, false)
				it.currentPage = nil
				it.rid.PageID.PageNum++
				it.rid.Slot = -1
				break
			}

			// Found a live tuple.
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
