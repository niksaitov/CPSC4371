# Lab 4 Write-Up: Logging and Recovery

## Edward: Checkpointing and ARIES Recovery

I worked on the checkpoint manager, ARIES recovery manager, and the integration with our previous buffer pool and transaction manager implementations.

### ARIES

ARIES has three phases:

- **Analysis:** Reconstructs the dirty page table (DPT) and active transaction table (ATT) to determine what needs to be recovered.
- **Redo:** Replays logged operations that have not already been persisted to disk.
- **Undo:** Rolls back transactions that did not finish before the crash.

We redo uncommitted transactions because we want to reconstruct the exact state of the database before the crash. We then undo incomplete transactions to ensure that only committed changes remain.

CLRs are necessary because the database could crash again during recovery. They keep track of operations that have already been undone so that we do not undo them twice.

### GoDB vs. Standard ARIES

Standard ARIES uses prevLSN pointers to traverse each transaction's log records backwards. GoDB instead reconstructs each active transaction's in-memory log buffer during Redo and reuses the Abort function we implemented in Lab 3.

This simplifies the implementation and avoids another log scan during Undo. The trade-off is that we need more memory to store the log records of active transactions.

### Design Decisions

For checkpoint encoding, I used little-endian binary encoding. I stored the number of ATT entries, followed by each transaction ID and start LSN. I then stored the number of DPT entries, followed by each page ID and recovery LSN.

I used the existing mutexes and page latches to synchronize the snapshots. I also tracked the earliest modification to each dirty page separately from its most recent page LSN.

For recovery, I reused as much of our previous lab code as possible, especially the Abort function, transaction log buffer, and heap page operations.

### Challenges

The hardest part was understanding how checkpointing interacts with concurrent transactions. I had to make sure transactions were not accidentally missed or added back into the ATT during recovery.

Another challenge was handling pages that were allocated but not initialized on disk before a crash. This caused a panic during WAL stress testing and required looking back at our previous storage implementation.

## Nikita: Durable Logging and Background Flushing

Nikita worked on log record checksums, the double-buffer log manager, the log file iterator, and the background flusher.

### Design Decisions

- **Checksums:** CRC32 checksums are used to detect corrupted or partially written log records.
- **Double buffering:** One buffer accepts incoming log records while the other is flushed to disk. Swapping the buffers allows transactions to continue appending records during disk writes.
- **Group commit:** Multiple transactions can share a single disk synchronization instead of performing one for every commit.
- **Async error handling:** Errors from background disk writes need to be communicated back to waiting transactions so that they do not wait indefinitely or incorrectly assume their records are durable.
- **Background flushing:** Periodically flushes dirty pages to disk to reduce the amount of work needed during recovery.

### Challenges

The main challenges with this part were coordinating concurrent writers, managing buffer swaps, and ensuring all remaining log records were flushed during shutdown.

## Time Spent and Feedback

- Edward: 6
- Nikita: 6

I liked how this lab brought together concepts from all three previous labs. It helped me understand why the transaction logging and buffer management decisions we made earlier were important.

One suggestion for future semesters would be to provide more guidance on which previous lab implementations need to be modified for recovery. A small example showing the complete ARIES process with a checkpoint and a crash during Undo would also be helpful.