package transaction

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/puzpuzpuz/xsync/v3"
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/storage"
)

// activeTxnEntry tracks a running transaction and its starting point in the log.
type activeTxnEntry struct {
	txn      *TransactionContext
	startLsn storage.LSN
}

// TransactionManager is the central component managing the lifecycle of transactions.
// It coordinates with the LockManager for concurrency control and the LogManager for
// Write-Ahead Logging (WAL) and recovery.
type TransactionManager struct {
	// activeTxns maps TransactionIDs to their runtime context and metadata
	activeTxns *xsync.MapOf[common.TransactionID, activeTxnEntry]

	logManager  storage.LogManager
	bufferPool  *storage.BufferPool
	lockManager *LockManager

	nextTxnID atomic.Uint64
	// Pool to recycle transaction contexts
	txnPool sync.Pool

	// snapshotMu guards the ATT snapshot invariant.
	// Commits/Aborts hold RLock across [Append(CommitRecord/AbortRecord) … Delete(tid)].
	// GetActiveTransactionsSnapshot holds Lock for the entire Range() call.
	// This ensures no transaction can have its Commit record at LSN < checkpointLSN
	// while still appearing in the snapshot (un-deleted from activeTxns).
	snapshotMu sync.RWMutex
}

// NewTransactionManager initializes the transaction manager.
func NewTransactionManager(logManager storage.LogManager, bufferPool *storage.BufferPool, lockManager *LockManager) *TransactionManager {
	tm := &TransactionManager{activeTxns: xsync.NewMapOf[common.TransactionID, activeTxnEntry](), logManager: logManager, bufferPool: bufferPool, lockManager: lockManager}

	tm.txnPool.New = func() interface{} {
		return NewTestTransactionContext(lockManager, 0)
	}

	return tm
}

// Begin starts a new transaction and returns the initialized context.

func (tm *TransactionManager) Begin() (
	*TransactionContext,
	error,
) {
	// Generate a unique transaction ID.
	tid := common.TransactionID(tm.nextTxnID.Add(1))

	// Get a recycled or new transaction context.
	txn := tm.txnPool.Get().(*TransactionContext)
	txn.Reset(tid)

	tm.snapshotMu.RLock()
	defer tm.snapshotMu.RUnlock()

	// Write BEGIN to the log.
	record := txn.NewBeginTransactionRecord()

	lsn, err := tm.logManager.Append(record)
	if err != nil {
		txn.Reset(0)
		tm.txnPool.Put(txn)
		return nil, err
	}

	// Remember that this transaction is active.
	tm.activeTxns.Store(tid, activeTxnEntry{
		txn:      txn,
		startLsn: lsn,
	})

	return txn, nil
}

// Commit completes a transaction and makes its effects durable and visible.
//
// TODO(ordering-race): change signature to `(common.LSN, error)` and return
// the commit record's LSN (already captured as `lsn` from logManager.Append
// below). Callers can then resolve per-key WAL ordering after commit using
// the X-lock chain: for two committers on the same key, commit-LSN order
// matches release order matches per-key WAL order. The recovery E2E tests
// (recovery_e2e_test.go) currently have a latent ordering race in their
// live `expected`-map updates because they cannot observe this LSN — see
// the TODO(ordering-race) comments there. Holding back because the change
// touches ~139 call sites, including student-facing code, and these tests
// are already shipped in the autograder.
func (tm *TransactionManager) Commit(txn *TransactionContext) error {
	tid := txn.ID()

	tm.snapshotMu.RLock()
	defer tm.snapshotMu.RUnlock()

	// Write the commit record.
	record := txn.NewCommitRecord()
	lsn, err := tm.logManager.Append(record)
	if err != nil {
		return err
	}

	// The commit must be durable before releasing locks.
	err = tm.logManager.WaitUntilFlushed(lsn)
	if err != nil {
		return err
	}

	// Execute In-Memory changes (Indexes) after flushed. Think about how this should interleave with the commit logic.
	for _, task := range txn.commitActions {
		task.Target.Invoke(task.Type, task.Key, task.RID)
	}

	// Remove the transaction from the active set.
	tm.activeTxns.Delete(tid)

	// Release all locks.
	txn.ReleaseAllLocks()

	// Reuse transaction context later.
	txn.Reset(0)
	tm.txnPool.Put(txn)

	return nil
}

// Note from Nikita: when undoing an insert, mark the slot deleted, do NOT free it.
// TableHeap.tryInsert (execution/table_heap.go) takes a tuple X lock while holding the page latch,
// which is only deadlock-free if free slots are never locked. See the note there.

// Abort stops a transaction and ensures its effects are rolled back
func (tm *TransactionManager) Abort(txn *TransactionContext) error {
	fmt.Printf("Aborting transaction %d\n", txn.ID())

	// Step 1: Undo heap changes in reverse order.
	// Save the count because undoRecord adds new CLR records.
	count := txn.logRecords.len()

	for i := count - 1; i >= 0; i-- {
		record := txn.logRecords.get(i)

		err := tm.undoRecord(txn, record)
		if err != nil {
			return err
		}
	}

	// Rollback In-Memory changes (Indexes)
	// YOU SHOULD NOT NEED TO MODIFY THIS LOGIC
	for i := len(txn.abortActions) - 1; i >= 0; i-- {
		cleanupTask := txn.abortActions[i]
		cleanupTask.Target.Invoke(cleanupTask.Type, cleanupTask.Key, cleanupTask.RID)
	}

	fmt.Printf("Aborting transaction %d\n", txn.ID())
	// Add your implementation here

	// Step 3: Append the Abort record.
	tm.snapshotMu.RLock()
	defer tm.snapshotMu.RUnlock()

	record := txn.NewAbortRecord()
	_, err := tm.logManager.Append(record)
	if err != nil {
		return err
	}

	// Step 4: Remove the transaction from the active map.
	tm.activeTxns.Delete(txn.ID())

	// Step 5: Release all locks.
	txn.ReleaseAllLocks()

	// Step 6: Reset and reuse the context.
	txn.Reset(0)
	tm.txnPool.Put(txn)

	return nil
}

// RestartTransactionForRecovery is used during database recovery (ARIES Redo phase).
// It reconstructs a TransactionContext for a transaction that was active at the time of the crash.
//
// Hint: You do not need to worry about this function until lab 4
func (tm *TransactionManager) RestartTransactionForRecovery(txnId common.TransactionID) *TransactionContext {
	txn := tm.txnPool.Get().(*TransactionContext)
	txn.Reset(txnId)

	tm.activeTxns.Store(txnId, activeTxnEntry{
		txn:      txn,
		startLsn: 0,
	})

	return txn
}

// ATTEntry represents a snapshot of an active transaction for the Active Transaction Table (ATT).
type ATTEntry struct {
	ID       common.TransactionID
	StartLSN storage.LSN
}

// GetActiveTransactionsSnapshot returns a snapshot of currently active transaction IDs and their start LSNs.
//
// Hint: You do not need to worry about this function until lab 4
func (tm *TransactionManager) GetActiveTransactionsSnapshot() []ATTEntry {
	tm.snapshotMu.Lock()
	defer tm.snapshotMu.Unlock()

	entries := make([]ATTEntry, 0)

	tm.activeTxns.Range(func(id common.TransactionID, entry activeTxnEntry) bool {
		entries = append(entries, ATTEntry{
			ID:       id,
			StartLSN: entry.startLsn,
		})

		return true
	})

	return entries
}

func (tm *TransactionManager) undoRecord(
	txn *TransactionContext,
	record storage.LogRecord,
) error {
	recordType := record.RecordType()

	// Only these three record types need undo.
	if recordType != storage.LogInsert &&
		recordType != storage.LogDelete &&
		recordType != storage.LogUpdate {
		return nil
	}

	rid := record.RID()

	// Get the page that was modified.
	frame, err := tm.bufferPool.GetPage(rid.PageID)
	if err != nil {
		return err
	}

	frame.PageLatch.Lock()

	// Create the matching compensation record.
	var clr storage.LogRecord

	switch recordType {
	case storage.LogInsert:
		clr = txn.NewInsertCLR(record)

	case storage.LogDelete:
		clr = txn.NewDeleteCLR(record)

	case storage.LogUpdate:
		clr = txn.NewUpdateCLR(record)
	}

	// Log the undo BEFORE changing the data.
	lsn, err := tm.logManager.Append(clr)
	if err != nil {
		frame.PageLatch.Unlock()
		tm.bufferPool.UnpinPage(frame, false)
		return err
	}

	// Update the page's LSN.
	frame.MonotonicallyUpdateLSN(lsn)

	hp := frame.AsHeapPage()

	// Apply the inverse of the original operation.
	switch recordType {
	case storage.LogInsert:
		hp.MarkDeleted(rid, true)

	case storage.LogDelete:
		hp.MarkDeleted(rid, false)

	case storage.LogUpdate:
		copy(hp.AccessTuple(rid), record.BeforeImage())
	}

	frame.PageLatch.Unlock()

	// We changed the page, so mark it dirty.
	tm.bufferPool.UnpinPage(frame, true)

	return nil
}

func (tm *TransactionManager) SetNextTxnID(
	maxID common.TransactionID,
) {
	if uint64(maxID) > tm.nextTxnID.Load() {
		tm.nextTxnID.Store(uint64(maxID))
	}
}
