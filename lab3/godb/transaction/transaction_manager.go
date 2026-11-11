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
	panic("unimplemented")
}

// Begin starts a new transaction and returns the initialized context.
func (tm *TransactionManager) Begin() (*TransactionContext, error) {
	return nil, nil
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

	// Execute In-Memory changes (Indexes) after flushed. Think about how this should interleave with the commit logic.
	for _, task := range txn.commitActions {
		task.Target.Invoke(task.Type, task.Key, task.RID)
	}
	return nil
}

// Note from Nikita: when undoing an insert, mark the slot deleted, do NOT free it.
// TableHeap.tryInsert (execution/table_heap.go) takes a tuple X lock while holding the page latch,
// which is only deadlock-free if free slots are never locked. See the note there.

// Abort stops a transaction and ensures its effects are rolled back
func (tm *TransactionManager) Abort(txn *TransactionContext) error {
	// Rollback In-Memory changes (Indexes)
	// YOU SHOULD NOT NEED TO MODIFY THIS LOGIC
	for i := len(txn.abortActions) - 1; i >= 0; i-- {
		cleanupTask := txn.abortActions[i]
		cleanupTask.Target.Invoke(cleanupTask.Type, cleanupTask.Key, cleanupTask.RID)
	}

	fmt.Printf("Aborting transaction %d\n", txn.ID())
	// Add your implementation here
	return nil
}

// RestartTransactionForRecovery is used during database recovery (ARIES Redo phase).
// It reconstructs a TransactionContext for a transaction that was active at the time of the crash.
//
// Hint: You do not need to worry about this function until lab 4
func (tm *TransactionManager) RestartTransactionForRecovery(txnId common.TransactionID) *TransactionContext {
	panic("unimplemented")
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
	panic("unimplemented")
}
