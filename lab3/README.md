# Lab 3 Write-up

## Division of Work

We divided the lab by component:

* **Nikita:** the transaction context, the `TableHeap` locking and logging hooks, write-ahead logging in the buffer
  pool, and the index executors.
* **Edward:** the lock manager and the transaction manager, covering concurrency control and the transaction
  lifecycle: lock modes, lock upgrades, deadlock handling, and beginning, committing, and aborting transactions.

## Time Spent

Each of us spent approximately 8–10 hours on our portion of the lab.

## Design Decisions

### Lock manager

The lock manager keeps a map from each resource to the transactions holding or awaiting a lock on it, rather than
allocating a lock for every tuple ahead of time, so memory is only used for resources that are actually locked.
Transactions waiting on a conflicting lock block on condition variables instead of polling.

Lock upgrades required care. Some modes do not cover each other; for example, a transaction holding S that requests IX
needs both permissions, so it is upgraded to SIX. This combination logic is kept separate from the compatibility checks,
which made upgrades easier to reason about.

### Transaction lifecycle

The main decision in the transaction manager was the order of operations. On commit, the commit record is flushed to
the log before the deferred index changes are applied and locks are released; otherwise, another transaction could
observe changes before they were durably committed. Transaction contexts are recycled through a `sync.Pool`: when a
transaction finishes, its locks are released and its context is reset before being returned to the pool.

On abort, the transaction's private log records are traversed in reverse order and each change is undone, with a
compensation log record written before each undo.

### Locking during insert

`InsertTuple` acquires the tuple's X lock while holding the page latch, because the record ID is only known once a free
slot has been found. This cannot cause a lock–latch deadlock provided that free slots are never locked. Two rules
maintain that invariant:

* **Vacuum:** `VacuumPage` reclaims only slots with no lock held.
* **Abort:** undoing an insert marks the slot as deleted rather than freeing it.

### Failed WAL appends

If appending a log record fails, the record is removed from the transaction's local log buffer and the page is left
unmodified, so a later abort does not attempt to undo a change that was never applied.

### Submission layout

The contents of `modify_base.go` were moved into `insert_executor.go`, since Gradescope only accepts files that exist
in the starter code.

## Challenges

The main difficulty for both of us was understanding how the locking rules fit together:

* **Lock manager:** handling upgrades correctly, and deciding when a transaction should wait and when it should return
  an error.
* **Execution and storage:** deciding when locks should be acquired, and how the frame mutex, page latches, and
  transaction locks interact.
* **Transaction manager:** some of the index logic was already provided, so it took time to determine where the WAL and
  rollback operations belonged relative to it.

Most bugs failed loudly and were straightforward to diagnose, and the deadlocks we encountered were easy to resolve.
Making the components work correctly together was harder than implementing each one in isolation.

## Feedback

The lab was reasonably challenging and time-consuming, and a good continuation of Lab 2, since it built on the
database we had already implemented. More guidance on how the transaction manager and the existing index logic are
meant to fit together would have been helpful.
