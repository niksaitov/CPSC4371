# Lab 1 Write-up

## Division of Work

I implemented the heap page (Part 1), rewrote `FindFirstZero` in the bitmap (Part 0), and implemented
`NewTableHeap`, `InsertTuple` and `VacuumPage` in the table heap (Part 3). My partner implemented the rest of the
bitmap, the buffer pool (Part 2), and the remaining table heap methods and the iterator. We did not attempt the extra
credit.

## Time spent

It took us about 15 hr combined to complete this lab.

## Design Decisions

### Compiler intrinsics in `FindFirstZero`

`FindFirstZero` sits on the insert path, so instead of testing one bit at a time, I invert each 64-bit word and use
`bits.TrailingZeros64`, which compiles to a single instruction, to find the first zero in the word. The search runs
from the start hint to the end of the bitmap and then wraps around to the beginning.

### What to cache in `HeapPage`

`AsHeapPage` reads the header once and caches the fields that never change after initialization: row size, number
of slots, the two bitmap views and the offset of the first tuple. `NumUsed` is not cached, since it changes on every
insert and delete, so it is always read from the page bytes. Two smaller choices follow from this:

* `FindFreeSlot` passes `NumUsed` as the start hint, on the assumption that the first `NumUsed` slots are usually the
  occupied ones.
* `AccessTuple` returns a 3-index slice capped at the row size, so appending to a tuple cannot overwrite the next one.

### Concurrent inserts

Inserts are append-only. The table heap keeps the last initialized page number in an atomic `lastPage`, and an insert
only latches that page. When the page is full, the insert takes `growMu`, checks again whether another thread has
already added a page, and if not, allocates and initializes a new one. `lastPage` is advanced only after the new page
is initialized, so other threads never see a page that is not ready yet. Only adding pages is serialized; inserts into
an existing page run in parallel.

## Challenges

The biggest challenge was debugging concurrency, mostly in the buffer pool. The failures were non-deterministic and
often disappeared when we added logging, so we had to reason about interleavings and run the tests in a loop to
reproduce them. Finding my way around the codebase also took a significant amount of time.

## Feedback

The eviction liveness tests behaved differently on our machines than on Gradescope: code that passed reliably for us
failed there. It would help if the local test setup matched the grading environment more closely, or, failing that,
if the handout warned that the Gradescope machines have small amounts of memory and said exactly how much.
