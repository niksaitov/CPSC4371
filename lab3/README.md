# Lab 3 Write-up

## Division of Work

My partner and I divided the lab between us. I implemented the transaction context, the `TableHeap` locking and
logging hooks, the write-ahead logging in the buffer pool, and the index executors. My partner implemented the
remaining components.

## Time Spent

I spent approximately 8–10 hours on my portion of the lab.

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

## Challenges

Most bugs failed loudly and were straightforward to diagnose, and the deadlocks we encountered were easy to resolve.
The main difficulty was reasoning about when locks should be acquired, and how the frame mutex, page latches, and
transaction locks interact.

## Feedback

The lab was reasonably challenging and time-consuming.
