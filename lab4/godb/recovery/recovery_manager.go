package recovery

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"

	"mit.edu/dsg/godb/catalog"
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/execution"
	"mit.edu/dsg/godb/indexing"
	"mit.edu/dsg/godb/storage"
	"mit.edu/dsg/godb/transaction"
)

// MasterRecordFileName is the file used to bootstrap recovery.
// Currently, it stores the LSN of the last CheckpointBegin record.
// In the future, this can be expanded to store indexing snapshots or other metadata.
const MasterRecordFileName = "checkpoint.dat"

// RecoveryManager implements the ARIES recovery protocol.
// It coordinates interactions between the Log Manager, Buffer Pool, and Transaction Manager
// to ensure database consistency and durability in the event of a crash.
type RecoveryManager struct {
	logManager         storage.LogManager
	bufferPool         *storage.BufferPool
	transactionManager *transaction.TransactionManager
	checkpointPath     string
	catalog            *catalog.Catalog
	indexManager       *indexing.IndexManager
	tableManager       *execution.TableManager

	// Add more fields
}

// NewRecoveryManager initializes a new RecoveryManager.
func NewRecoveryManager(
	logManager storage.LogManager,
	bufferPool *storage.BufferPool,
	transactionManager *transaction.TransactionManager,
	logPath string,
	catalog *catalog.Catalog,
	tableManager *execution.TableManager,
	indexManager *indexing.IndexManager) *RecoveryManager {

	return &RecoveryManager{
		logManager:         logManager,
		bufferPool:         bufferPool,
		transactionManager: transactionManager,
		checkpointPath:     logPath,
		catalog:            catalog,
		tableManager:       tableManager,
		indexManager:       indexManager,
	}
}

// Recover performs the ARIES recovery protocol upon a crash.
func (rm *RecoveryManager) Recover() error {
	// Find the latest checkpoint.
	var checkpointLSN storage.LSN

	master, err := os.ReadFile(
		filepath.Join(rm.checkpointPath, MasterRecordFileName),
	)

	if err == nil {
		if len(master) != 8 {
			return fmt.Errorf("invalid checkpoint master record")
		}

		checkpointLSN = storage.LSN(
			binary.LittleEndian.Uint64(master),
		)

		if checkpointLSN < 0 {
			return fmt.Errorf("invalid checkpoint LSN")
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	// PHASE 1: ANALYSIS

	att := make(map[common.TransactionID]storage.LSN)
	dpt := make(map[common.PageID]storage.LSN)
	ended := make(map[common.TransactionID]bool)

	var maxID common.TransactionID
	var lastRecord storage.LSN = -1

	// Find transaction IDs from before the checkpoint.
	if checkpointLSN > 0 {
		iter, err := rm.logManager.Iterator(0)
		if err != nil {
			return err
		}

		for iter.Next() {
			if iter.CurrentLSN() >= checkpointLSN {
				break
			}

			record := iter.CurrentRecord()
			rt := record.RecordType()

			if rt != storage.LogBeginCheckpoint &&
				rt != storage.LogEndCheckpoint {

				if record.TxnID() > maxID {
					maxID = record.TxnID()
				}
			}
		}

		err = iter.Error()
		iter.Close()

		if err != nil {
			return err
		}
	}

	// Analysis starts at the checkpoint.
	iter, err := rm.logManager.Iterator(checkpointLSN)
	if err != nil {
		return err
	}

	for iter.Next() {
		record := iter.CurrentRecord()
		lsn := iter.CurrentLSN()
		rt := record.RecordType()

		lastRecord = lsn

		// Checkpoint records do not have transaction IDs.
		if rt == storage.LogBeginCheckpoint {
			continue
		}

		if rt == storage.LogEndCheckpoint {
			err := mergeCheckpoint(
				record.CheckpointData(),
				att,
				dpt,
				ended,
			)

			if err != nil {
				iter.Close()
				return err
			}

			continue
		}

		id := record.TxnID()

		if id > maxID {
			maxID = id
		}

		switch rt {
		case storage.LogBeginTransaction:
			att[id] = lsn

		case storage.LogCommit, storage.LogAbort:
			delete(att, id)
			ended[id] = true

		case storage.LogInsert,
			storage.LogUpdate,
			storage.LogDelete,
			storage.LogInsertCLR,
			storage.LogUpdateCLR,
			storage.LogDeleteCLR:

			pageID := record.RID().PageID

			if _, exists := dpt[pageID]; !exists {
				dpt[pageID] = lsn
			}
		}
	}

	err = iter.Error()
	iter.Close()

	if err != nil {
		return err
	}

	// Determine the earliest LSN needed for Redo.
	scanStart := lastRecord + 1

	for _, recLSN := range dpt {
		if recLSN < scanStart {
			scanStart = recLSN
		}
	}

	// Reconstruct surviving transaction contexts.
	survivors := make(
		map[common.TransactionID]*transaction.TransactionContext,
	)

	for id, startLSN := range att {
		if startLSN < scanStart {
			scanStart = startLSN
		}

		if id > maxID {
			maxID = id
		}

		survivors[id] =
			rm.transactionManager.RestartTransactionForRecovery(id)
	}

	rm.transactionManager.SetNextTxnID(maxID)

	// PHASE 2: REDO

	if scanStart <= lastRecord {
		iter, err := rm.logManager.Iterator(scanStart)
		if err != nil {
			return err
		}

		for iter.Next() {
			record := iter.CurrentRecord()
			lsn := iter.CurrentLSN()

			if lsn > lastRecord {
				break
			}

			switch record.RecordType() {
			case storage.LogBeginTransaction:
				id := record.TxnID()

				if txn, exists := survivors[id]; exists {
					txn.BufferRecordForRecovery(record)
				}

			case storage.LogInsert,
				storage.LogUpdate,
				storage.LogDelete,
				storage.LogInsertCLR,
				storage.LogUpdateCLR,
				storage.LogDeleteCLR:

				id := record.TxnID()

				// Reconstruct the surviving transaction's
				// in-memory undo buffer.
				if txn, exists := survivors[id]; exists {
					if lsn >= att[id] {
						txn.BufferRecordForRecovery(record)
					}
				}

				// Replay modifications to dirty pages.
				pageID := record.RID().PageID

				recLSN, exists := dpt[pageID]

				if exists && lsn >= recLSN {
					err := rm.redoRecord(record, lsn)

					if err != nil {
						iter.Close()
						return err
					}
				}
			}

			if lsn == lastRecord {
				break
			}
		}

		err = iter.Error()
		iter.Close()

		if err != nil {
			return err
		}
	}

	// PHASE 3: UNDO

	for _, txn := range survivors {
		err := rm.transactionManager.Abort(txn)

		if err != nil {
			return err
		}
	}

	// Rebuild the in-memory indexes.
	return rebuildIndexes(
		rm.catalog,
		rm.tableManager,
		rm.indexManager,
	)
}

func mergeCheckpoint(
	data []byte,
	att map[common.TransactionID]storage.LSN,
	dpt map[common.PageID]storage.LSN,
	ended map[common.TransactionID]bool,
) error {
	if len(data) < 8 {
		return storage.ErrCorruptedLogRecord
	}

	// Read ATT.
	numATT := int(binary.LittleEndian.Uint32(data))
	offset := 4

	if numATT > (len(data)-8)/16 {
		return storage.ErrCorruptedLogRecord
	}

	for i := 0; i < numATT; i++ {
		id := common.TransactionID(
			binary.LittleEndian.Uint64(data[offset:]),
		)

		startLSN := storage.LSN(
			binary.LittleEndian.Uint64(data[offset+8:]),
		)

		offset += 16

		if startLSN < 0 {
			return storage.ErrCorruptedLogRecord
		}

		_, exists := att[id]

		if !exists && !ended[id] {
			att[id] = startLSN
		}
	}

	// Read DPT.
	numDPT := int(binary.LittleEndian.Uint32(data[offset:]))
	offset += 4

	if len(data)-offset != numDPT*16 {
		return storage.ErrCorruptedLogRecord
	}

	for i := 0; i < numDPT; i++ {
		var pageID common.PageID
		pageID.LoadFrom(data[offset:])

		recLSN := storage.LSN(
			binary.LittleEndian.Uint64(data[offset+8:]),
		)

		offset += 16

		if recLSN < 0 {
			return storage.ErrCorruptedLogRecord
		}

		old, exists := dpt[pageID]

		if !exists || recLSN < old {
			dpt[pageID] = recLSN
		}
	}

	return nil
}

func (rm *RecoveryManager) redoRecord(
	record storage.LogRecord,
	lsn storage.LSN,
) error {
	rid := record.RID()

	frame, err := rm.bufferPool.GetPage(rid.PageID)
	if err != nil {
		return err
	}

	dirty := false

	defer func() {
		rm.bufferPool.UnpinPage(frame, dirty)
	}()

	frame.PageLatch.Lock()
	defer frame.PageLatch.Unlock()

	// If this modification is already on the page,
	// there is nothing to redo.
	if frame.LSN() >= lsn {
		return nil
	}

	// A newly allocated page may not have been
	// initialized on disk before the crash.
	if binary.LittleEndian.Uint16(frame.Bytes[10:12]) == 0 {
		table, err := rm.tableManager.GetTable(rid.Oid)
		if err != nil {
			return err
		}

		storage.InitializeHeapPage(
			table.StorageSchema(),
			frame,
		)
	}

	hp := frame.AsHeapPage()

	if rid.Slot < 0 || int(rid.Slot) >= hp.NumSlots() {
		return fmt.Errorf("invalid redo RID: %v", rid)
	}

	switch record.RecordType() {
	case storage.LogInsert:
		if len(record.AfterImage()) != hp.RowSize() {
			return storage.ErrCorruptedLogRecord
		}

		hp.MarkAllocated(rid, true)
		hp.MarkDeleted(rid, false)

		copy(hp.AccessTuple(rid), record.AfterImage())

	case storage.LogUpdate, storage.LogUpdateCLR:
		if len(record.AfterImage()) != hp.RowSize() {
			return storage.ErrCorruptedLogRecord
		}

		copy(hp.AccessTuple(rid), record.AfterImage())

	case storage.LogDelete, storage.LogInsertCLR:
		hp.MarkDeleted(rid, true)

	case storage.LogDeleteCLR:
		hp.MarkDeleted(rid, false)
	}

	frame.MonotonicallyUpdateLSN(lsn)
	dirty = true

	return nil
}
