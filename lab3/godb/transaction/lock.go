package transaction

import (
	"fmt"
	"sync"

	"mit.edu/dsg/godb/common"
)

// DBLockTag identifies a unique resource (Table or Tuple). It represents Tuple if it has a full RecordID, and
// represents a table if only the oid is set and the rest are set to -1
type DBLockTag struct {
	common.RecordID
}

// NewTableLockTag creates a DBLockTag representing a whole table.
func NewTableLockTag(oid common.ObjectID) DBLockTag {
	return DBLockTag{
		RecordID: common.RecordID{
			PageID: common.PageID{
				Oid:     oid,
				PageNum: -1,
			},
			Slot: -1,
		},
	}
}

// NewTupleLockTag creates a DBLockTag representing a specific tuple (row).
func NewTupleLockTag(rid common.RecordID) DBLockTag {
	return DBLockTag{
		RecordID: rid,
	}
}

func (t DBLockTag) String() string {
	if t.PageNum == -1 {
		return fmt.Sprintf("Table(%d)", t.Oid)
	}
	return fmt.Sprintf("Tuple(%d, %d, %d)", t.Oid, t.PageNum, t.Slot)
}

// DBLockMode represents the type of access a transaction is requesting.
// GoDB supports a standard Multi-Granularity Locking hierarchy.
type DBLockMode int

const (
	// LockModeS (Shared) allows reading a resource. Multiple transactions can hold S locks simultaneously.
	LockModeS DBLockMode = iota
	// LockModeX (Exclusive) allows modification. It is incompatible with all other modes.
	LockModeX
	// LockModeIS (Intent Shared) indicates the intention to read resources at a lower level (e.g., locking a table IS to read tuples).
	LockModeIS
	// LockModeIX (Intent Exclusive) indicates the intention to modify resources at a lower level (e.g., locking a table IX to modify tuples).
	LockModeIX
	// LockModeSIX (Shared Intent Exclusive) allows reading the resource (like S) AND the intention to modify lower-level resources (like IX).
	LockModeSIX
)

func (m DBLockMode) String() string {
	switch m {
	case LockModeS:
		return "LockModeS"
	case LockModeX:
		return "LockModeX"
	case LockModeIS:
		return "LockModeIS"
	case LockModeIX:
		return "LockModeIX"
	case LockModeSIX:
		return "LockModeSIX"
	}
	return "Unknown lock mode"
}

// Covers reports whether holding mode m already grants every permission of mode other,
// i.e. requesting other while holding m is a no-op.
func (m DBLockMode) Covers(other DBLockMode) bool {
	switch m {
	case LockModeX:
		return true
	case LockModeSIX:
		return other != LockModeX
	case LockModeS:
		return other == LockModeS || other == LockModeIS
	case LockModeIX:
		return other == LockModeIX || other == LockModeIS
	case LockModeIS:
		return other == LockModeIS
	}
	return false
}

type lockRequest struct{
	tid common.TransactionID
	mode DBLockMode
}

type lockState struct{
	holders 	map[common.TransactionID]DBLockMode
	waiters 	[]*lockRequest
	cond 		*sync.Cond
}

// LockManager manages the granting, releasing, and waiting of locks on database resources.
type LockManager struct {
	// Add fields here
	mu sync.Mutex
	locks map[DBLockTag]*lockState
}

// NewLockManager initializes a new LockManager.
func NewLockManager() *LockManager {
	return &LockManager{
		locks: make(map[DBLockTag]*lockState),
	}
}

func compatible(a, b DBLockMode) bool {
	if a == LockModeX || b == LockModeX {
		return false
	}

	if a == LockModeIS || b == LockModeIS {
		return true
	}

	if a == LockModeIX && b == LockModeIX {
		return true
	}

	if a == LockModeS && b == LockModeS {
		return true
	}

	return false
}

func combineModes(old, requested DBLockMode) DBLockMode {
	if old == requested {
		return old
	}

	if old == LockModeX || requested == LockModeX {
		return LockModeX
	}

	if old == LockModeSIX || requested == LockModeSIX {
		return LockModeSIX
	}

	if old == LockModeS || requested == LockModeS {
		if old == LockModeIX || requested == LockModeIX {
			return LockModeSIX
		}
		return LockModeS
	}

	if old == LockModeIX || requested == LockModeIX {
		return LockModeIX
	}

	return LockModeIS
}

func removeWaiter(state *lockState, req *lockRequest) {
	for i, waiter := range state.waiters {
		if waiter == req {
			state.waiters = append(
				state.waiters[:i],
				state.waiters[i+1:]...,
			)
			return
		}
	}
}


func canGrant(state *lockState, tid common.TransactionID, mode DBLockMode, req *lockRequest,) (bool, bool) {
    blocked := false
    mustAbort := false

    // Check existing holders.
    for holderID, holderMode := range state.holders {
        if holderID == tid {
            continue
        }

        if !compatible(mode, holderMode) {
            blocked = true

            if tid > holderID {
                mustAbort = true
            }
        }
    }

    // Check earlier waiters for fairness.
    for _, waiter := range state.waiters {
        if waiter == req {
            break
        }

        if waiter.tid == tid {
            continue
        }

        if !compatible(mode, waiter.mode) {
            blocked = true

            if tid > waiter.tid {
                mustAbort = true
            }
        }
    }

    return !blocked, mustAbort
}

func (lm *LockManager) cleanup(tag DBLockTag, state *lockState,) {
	
	if len(state.holders) == 0 && len(state.waiters) == 0 {
		delete(lm.locks, tag)
	}
}

// Note from Nikita: calling Lock(..., strongLock, ...) while holding a weaker lock
// should upgrade to stronger lock.
// For lock hirearchy, check Covers (line 77)
// S and IX are incomparable.

// Lock acquires a lock on a specific resource (Table or Tuple) with the requested mode. If the lock cannot be acquired
// immediately, the transaction blocks until it is granted or aborted. It returns nil if the lock is successfully
// acquired, or GoDBError(DeadlockError) in case of a (potential or detected) deadlock.

func (lm *LockManager) Lock(tid common.TransactionID, tag DBLockTag, mode DBLockMode,) error {
    lm.mu.Lock()
    defer lm.mu.Unlock()

    // Find or create the lock state.
    state, exists := lm.locks[tag]
    if !exists {
        state = &lockState{
            holders: make(map[common.TransactionID]DBLockMode),
        }
        state.cond = sync.NewCond(&lm.mu)
        lm.locks[tag] = state
    }

    // Combine with an existing lock if upgrading.
    if oldMode, held := state.holders[tid]; held {
        mode = combineModes(oldMode, mode)

        if mode == oldMode {
            return nil
        }
    }

    var req *lockRequest

    for {
        granted, mustAbort := canGrant(state, tid, mode, req)

        if granted {
            state.holders[tid] = mode

            if req != nil {
                removeWaiter(state, req)
                state.cond.Broadcast()
            }

            return nil
        }

        if mustAbort {
            if req != nil {
                removeWaiter(state, req)
                state.cond.Broadcast()
            }

            lm.cleanup(tag, state)

            return common.GoDBError{
                Code: common.DeadlockError,
                ErrString: "wait-die: transaction must abort",
            }
        }

        // Register as a waiter only once.
        if req == nil {
            req = &lockRequest{
                tid:  tid,
                mode: mode,
            }
            state.waiters = append(state.waiters, req)
        }

        // Sleep until a lock holder or waiter changes.
        state.cond.Wait()
    }
}

// Unlock releases the lock held by the transaction on the specified resource. If the requesting transaction does not
// hold the specified lock, it should return GoDBError(LockNotFoundError)
func (lm *LockManager) Unlock(tid common.TransactionID, tag DBLockTag) error {
    lm.mu.Lock()
    defer lm.mu.Unlock()

    state, exists := lm.locks[tag]

    if !exists {
        return common.GoDBError{
            Code: common.LockNotFoundError,
            ErrString: "resource has no lock",
        }
    }

    if _, held := state.holders[tid]; !held {
        return common.GoDBError{
            Code: common.LockNotFoundError,
            ErrString: "transaction does not hold lock",
        }
    }

    delete(state.holders, tid)

    // wake everyone so they can check again.
    state.cond.Broadcast()

    lm.cleanup(tag, state)

    return nil
}

// LockHeld checks if any transaction currently holds a lock on the given resource.

func (lm *LockManager) LockHeld(tag DBLockTag) bool {
    lm.mu.Lock()
    defer lm.mu.Unlock()

    state, exists := lm.locks[tag]
    if !exists {
        return false
    }

    return len(state.holders) > 0
}
