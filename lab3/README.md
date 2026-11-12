# Lab 3 Write-up

## Division of Work

My partner and I divided the lab between us. I implemented the transaction context, the `TableHeap` locking and
logging hooks, the write-ahead logging in the buffer pool, and the index executors. My partner implemented the
remaining components.

Edward: I worked on the lock manager and transaction manager, which handled concurrency control and the overall transaction lifecycle. This included implementing different lock modes, lock upgrades, deadlock handling, and the logic for beginning, committing, and aborting transactions.

## Time Spent

I spent approximately 8–10 hours on my portion of the lab.

Edward: I spent approximately 9-10 hours on my portion as well.

## Design Decisions

### Submission layout

The contents of `modify_base.go` were moved into `insert_executor.go`, since Gradescope only accepts files that exist
in the starter code.

### Locking during insert

`InsertTuple` acquires the tuple's X lock while holding the page latch, because the record ID is only known once a free
slot has been found. This cannot cause a lock–latch deadlock provided that free slots are never locked. Two rules
maintain that invariant:

* **Vacuum:** `VacuumPage` reclaims only slots with no lock held.
* **Abort:** undoing an insert marks the slot as deleted rather than freeing it.

### Failed WAL appends

If appending a log record fails, the record is removed from the transaction's local log buffer and the page is left
unmodified, so a later abort does not attempt to undo a change that was never applied.

### Lock manager

For the lock manager, I used a map to keep track of which transactions held locks on each resource, instead of creating locks for every tuple ahead of time. I also used condition variables so transactions could wait for conflicting locks to be released rather than constantly checking.

One thing I had to consider was lock upgrades. For example, combining S and IX gives SIX, since the transaction needs both permissions. I separated this combination logic from the compatibility checks, which made it easier to reason about upgrades.

### Transaction lifecycle

For the transaction manager, the biggest design decision was the order of operations. During commit, I made sure the commit record was flushed before applying the deferred index changes and releasing locks. Otherwise, another transaction could see changes before they were safely committed. I also used the  sync.Pool to reuse transaction contexts instead of creating a new one every time. When a transaction finishes, its locks are released and its context is reset before being returned to the pool.

### Aborting transactions

For aborts, I used the transaction's log records to undo changes in reverse order.

## Challenges

Most bugs failed loudly and were straightforward to diagnose, and the deadlocks we encountered were easy to resolve.
The main difficulty was reasoning about when locks should be acquired, and how the frame mutex, page latches, and
transaction locks interact.

Edward: The hardest part for me was understanding how all the locking rules fit together, especially upgrades and when a transaction should wait or return err. Making sure the functions worked correctly together was more difficult. The transaction manager was also a little confusing at first because some of the index logic was already provided, and I had to figure out where the WAL and rollback operations belonged.

## Feedback

The lab was reasonably challenging and time-consuming.

I thought the lab was a good continuation of Lab 2, since we got to build on the database we had already implemented. Some more guidance on how the transaction manager and existing index logic were supposed to fit together would've been helpful. 