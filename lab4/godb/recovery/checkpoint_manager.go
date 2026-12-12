package recovery

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mit.edu/dsg/godb/storage"
	"mit.edu/dsg/godb/transaction"
)

// CheckpointManager periodically writes fuzzy checkpoints to disk.
// This advances the starting point of recovery's Analysis scan, bounding
// how far back Redo must replay in the event of a crash.
type CheckpointManager struct {
	// Fill me in!
	logManager         storage.LogManager
	bufferPool         *storage.BufferPool
	transactionManager *transaction.TransactionManager

	checkpointPath string
	interval       time.Duration

	stop chan struct{}
	done chan struct{}

	startOnce sync.Once
	stopOnce  sync.Once

	mu            sync.Mutex
	truncationLSN storage.LSN
}

// NewCheckpointManager creates a new CheckpointManager.
// checkpointPath is the directory where the master record file is written.
func NewCheckpointManager(
	logManager storage.LogManager,
	bufferPool *storage.BufferPool,
	transactionManager *transaction.TransactionManager,
	checkpointPath string,
	interval time.Duration,
) *CheckpointManager {
	return &CheckpointManager{
		logManager:         logManager,
		bufferPool:         bufferPool,
		transactionManager: transactionManager,
		checkpointPath:     checkpointPath,
		interval:           interval,
		stop:               make(chan struct{}),
		done:               make(chan struct{}),
	}
}

// Start launches a background goroutine that checkpoints every interval until stopped.
func (cm *CheckpointManager) Start() {
	cm.startOnce.Do(func() {
		go func() {
			defer close(cm.done)

			ticker := time.NewTicker(cm.interval)
			defer ticker.Stop()

			for {
				select {
				case <-cm.stop:
					return

				case <-ticker.C:
					_, err := cm.Checkpoint()
					if err != nil {
						log.Printf("Checkpoint failed: %v", err)
					}
				}
			}
		}()
	})
}

// Stop signals the background goroutine to shut down and blocks until complete
func (cm *CheckpointManager) Stop() {
	cm.Start()

	cm.stopOnce.Do(func() {
		close(cm.stop)
	})

	<-cm.done
}

// Checkpoint writes a fuzzy checkpoint and returns the truncation LSN — the
// earliest LSN that recovery must scan from. The truncation LSN is also stored
// internally and accessible via TruncationLSN() for future log truncation.
func (cm *CheckpointManager) Checkpoint() (storage.LSN, error) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// 1. Write BeginCheckpoint.
	beginRecord := storage.NewBeginCheckpointRecord(
		make([]byte, storage.BeginCheckpointRecordSize()),
	)

	beginLSN, err := cm.logManager.Append(beginRecord)
	if err != nil {
		return 0, err
	}

	// 2. Take snapshots.
	att := cm.transactionManager.GetActiveTransactionsSnapshot()
	dpt := cm.bufferPool.GetDirtyPageTableSnapshot()

	truncationLSN := beginLSN

	// 3. Allocate the EndCheckpoint record.
	size := 8 + 16*len(att) + 16*len(dpt)

	if storage.EndCheckpointRecordSize(size) > 65535 {
		return 0, fmt.Errorf("checkpoint record too large")
	}

	endRecord := storage.NewEndCheckpointRecord(
		make([]byte, storage.EndCheckpointRecordSize(size)),
		size,
	)

	data := endRecord.CheckpointData()

	// 4. Serialize ATT.
	binary.LittleEndian.PutUint32(data, uint32(len(att)))
	offset := 4

	for _, entry := range att {
		binary.LittleEndian.PutUint64(
			data[offset:], uint64(entry.ID),
		)
		binary.LittleEndian.PutUint64(
			data[offset+8:], uint64(entry.StartLSN),
		)

		offset += 16

		if entry.StartLSN < truncationLSN {
			truncationLSN = entry.StartLSN
		}
	}

	// 5. Serialize DPT.
	binary.LittleEndian.PutUint32(
		data[offset:], uint32(len(dpt)),
	)

	offset += 4

	for pageID, recLSN := range dpt {
		pageID.WriteTo(data[offset:])

		binary.LittleEndian.PutUint64(
			data[offset+8:], uint64(recLSN),
		)

		offset += 16

		if recLSN < truncationLSN {
			truncationLSN = recLSN
		}
	}

	// 6. Append and flush EndCheckpoint.
	endLSN, err := cm.logManager.Append(endRecord)
	if err != nil {
		return 0, err
	}

	err = cm.logManager.WaitUntilFlushed(endLSN)
	if err != nil {
		return 0, err
	}

	// 7. Save the master record.
	master := make([]byte, 8)
	binary.LittleEndian.PutUint64(master, uint64(beginLSN))

	f, err := os.CreateTemp(cm.checkpointPath, "checkpoint-*")
	if err != nil {
		return 0, err
	}

	defer os.Remove(f.Name())

	_, err = f.Write(master)

	if err == nil {
		err = f.Sync()
	}

	closeErr := f.Close()

	if err == nil {
		err = closeErr
	}

	if err != nil {
		return 0, err
	}

	err = os.Rename(
		f.Name(),
		filepath.Join(cm.checkpointPath, MasterRecordFileName),
	)

	if err != nil {
		return 0, err
	}

	dir, err := os.Open(cm.checkpointPath)
	if err != nil {
		return 0, err
	}

	err = dir.Sync()
	dir.Close()

	if err != nil {
		return 0, err
	}

	// 8. Remember the truncation LSN.
	cm.truncationLSN = truncationLSN

	return truncationLSN, nil
}

// TruncationLSN returns the truncation LSN from the most recent successful checkpoint.
// The log manager can safely discard records before this LSN.
func (cm *CheckpointManager) TruncationLSN() storage.LSN {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	return cm.truncationLSN
}
