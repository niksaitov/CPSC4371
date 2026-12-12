package storage

import (
	"sync/atomic"

	"github.com/puzpuzpuz/xsync/v3"
	"mit.edu/dsg/godb/common"
)

// maxUsage caps a frame's usage count, i.e. how many sweeps it survives without being used.
const maxUsage = 3

// BufferPool manages the reading and writing of database pages between the DiskFileManager and memory.
// It acts as a central cache to keep "hot" pages in memory with fixed capacity and selectively evicts
// pages to disk when the pool becomes full. Users will need to coordinate concurrent access to pages
// using page-level latches and metadata (which you should define in page.go). All methods
// must be thread-safe, as multiple threads will request the same or different pages concurrently.
// To get full credit, you likely need to do better than coarse-grained latching (i.e., a global latch for the entire
// BufferPool instance).
type BufferPool struct {
	frames    []PageFrame
	pageTable *xsync.MapOf[common.PageID, int]

	usageCount     []atomic.Uint64
	epoch          atomic.Uint64
	evictCheck     atomic.Uint64
	storageManager DBFileManager
	logManager     LogManager
}

// NewBufferPool creates a new BufferPool with a fixed capacity defined by numPages. It requires a
// storageManager to handle the underlying disk I/O operations.
//
// Hint: You will need to worry about logManager until Lab 3
func NewBufferPool(numPages int, storageManager DBFileManager, logManager LogManager) *BufferPool {
	return &BufferPool{
		frames:    make([]PageFrame, numPages),
		pageTable: xsync.NewMapOf[common.PageID, int](),

		usageCount:     make([]atomic.Uint64, numPages),
		storageManager: storageManager,
		logManager:     logManager,
	}
}

// StorageManager returns the underlying disk manager.
func (bp *BufferPool) StorageManager() DBFileManager {
	return bp.storageManager
}

// tryPinCached pins and returns pageID's frame if the page is already cached, or returns nil.
// A hit also bumps the frame's usage count (capped at maxUsage) for the eviction policy.
func (bp *BufferPool) tryPinCached(pageID common.PageID) *PageFrame {
	index, hit := bp.pageTable.Load(pageID)
	if !hit {
		return nil
	}

	frame := &bp.frames[index]
	frame.mu.Lock()

	if !frame.valid || frame.pageID != pageID {
		frame.mu.Unlock()
		return nil
	}
	frame.pinCount++

	// Bumped under frame.mu, which is also held when the eviction sweep decides on a victim.
	epoch := bp.epoch.Load()
	hotness := uint64(0)
	if cur := bp.usageCount[index].Load(); cur > epoch {
		hotness = cur - epoch
	}
	if hotness < maxUsage {
		bp.usageCount[index].Store(epoch + hotness + 1)
	}

	frame.mu.Unlock()
	return frame
}

// findEviction sweeps the frames clock-style for an unpinned frame whose usage count has expired,
// advancing the epoch after every full sweep. It returns the frame's index with frame.mu held.
func (bp *BufferPool) findEviction() int {
	n := len(bp.frames)
	for {
		epoch := bp.epoch.Load()
		start := int(bp.evictCheck.Load() % uint64(n))
		for k := 0; k < n; k++ {
			index := start + k
			if index >= n {
				index -= n
			}
			if bp.usageCount[index].Load() > epoch {
				continue
			}
			frame := &bp.frames[index]
			if !frame.mu.TryLock() {
				continue
			}
			if frame.pinCount <= 0 && bp.usageCount[index].Load() <= epoch {
				bp.evictCheck.Store(uint64(index + 1))
				return index
			}
			frame.mu.Unlock()
		}
		bp.epoch.CompareAndSwap(epoch, epoch+1)
	}
}

// GetPage retrieves a page from the buffer pool, ensuring it is pinned (i.e. prevented from eviction until
// unpinned) and ready for use. If the page is already in the pool, the cached bytes are returned. If the page is not
// present, the method must first make space by selecting a victim frame to evict
// (potentially writing it to disk if dirty), and then read the requested page from disk into that frame.
func (bp *BufferPool) GetPage(pageID common.PageID) (*PageFrame, error) {
	for {
		// Try to pin the page if it is cached.
		page := bp.tryPinCached(pageID)
		if page != nil {
			return page, nil
		}

		// Find a frame to evict; it comes back locked.
		evictIndex := bp.findEviction()

		// Claim the page.
		_, loaded := bp.pageTable.LoadOrStore(pageID, evictIndex)
		if loaded {
			bp.frames[evictIndex].mu.Unlock()
			continue
		}

		frame := &bp.frames[evictIndex]
		oldID := frame.pageID

		// Evict the old page.
		if frame.valid {
			if frame.dirty {
				var err error
				var file DBFile
				// The log must be durable up to the page's LSN before the page is written.
				// The frame is unpinned and we hold frame.mu, so nobody can modify it (or its LSN) meanwhile.
				err = bp.logManager.WaitUntilFlushed(frame.LSN())
				if err != nil {
					bp.pageTable.Delete(pageID)
					frame.mu.Unlock()
					return nil, err
				}
				// A valid, dirty frame must be written to disk first.
				file, err = bp.storageManager.GetDBFile(oldID.Oid)
				if err != nil {
					bp.pageTable.Delete(pageID)
					frame.mu.Unlock()
					return nil, err
				}

				err = file.WritePage(int(oldID.PageNum), frame.Bytes[:])

				if err == nil {
					err = file.Sync()
				}

				if err != nil {
					bp.pageTable.Delete(pageID)
					frame.mu.Unlock()
					return nil, err
				}
			}
			// Drop the old page from the page table.
			bp.pageTable.Delete(oldID)
		}

		// Initialize the frame for the new page.
		frame.pageID = pageID
		frame.valid = false
		frame.dirty = false
		frame.recoveryLSN.Store(0)

		// Get the file and read in the new page.
		file, err := bp.storageManager.GetDBFile(pageID.Oid)
		if err != nil {
			bp.pageTable.Delete(pageID)
			frame.mu.Unlock()
			return nil, err
		}

		frame.PageLatch.Lock()
		err = file.ReadPage(int(pageID.PageNum), frame.Bytes[:])
		frame.PageLatch.Unlock()
		if err != nil {
			bp.pageTable.Delete(pageID)
			frame.mu.Unlock()
			return nil, err
		}

		frame.valid = true
		frame.pinCount = 1
		bp.usageCount[evictIndex].Store(0)

		frame.mu.Unlock()
		return frame, nil
	}
}

// UnpinPage indicates that the caller is done using a page. It unpins the page, making the page potentially evictable
// if no other thread is accessing it. If the setDirty flag is true, the page is marked as modified, ensuring
// it will be written back to disk before eviction.
func (bp *BufferPool) UnpinPage(frame *PageFrame, setDirty bool) {
	frame.mu.Lock()
	if frame.pinCount == 0 {
		frame.mu.Unlock()
		panic("pincount already 0")
	}

	frame.pinCount--
	if setDirty {
		frame.dirty = true
	}
	frame.mu.Unlock()
}

// FlushAllPages flushes all dirty pages to disk that have an LSN less than `flushedUntil`, regardless of pins.
// This is typically called during a checkpoint or Shutdown to ensure durability, but also useful for tests
func (bp *BufferPool) FlushAllPages() error {
	for i := 0; i < len(bp.frames); i++ {
		frame := &bp.frames[i]
		frame.mu.Lock()

		if !frame.dirty || !frame.valid {
			frame.mu.Unlock()
			continue
		}

		pageID := frame.pageID

		file, err := bp.storageManager.GetDBFile(pageID.Oid)
		if err != nil {
			frame.mu.Unlock()
			return err
		}

		// The page may be pinned, so latch it before reading its LSN.
		frame.PageLatch.RLock()

		err = bp.logManager.WaitUntilFlushed(frame.LSN())
		if err != nil {
			frame.PageLatch.RUnlock()
			frame.mu.Unlock()
			return err
		}

		err = file.WritePage(int(pageID.PageNum), frame.Bytes[:])

		if err == nil {
			err = file.Sync()
		}

		if err == nil {
			frame.recoveryLSN.Store(0)
			frame.dirty = false
		}

		frame.PageLatch.RUnlock()
		frame.mu.Unlock()

		if err != nil {
			return err
		}
	}

	return nil
}

// GetDirtyPageTableSnapshot returns a map of all currently dirty pages and their RecoveryLSN.
// This is called during checkpoint to snapshot the current DPT into the log.
//
// Hint: You do not need to worry about this function until lab 4
func (bp *BufferPool) GetDirtyPageTableSnapshot() map[common.PageID]LSN {
	// You will not need to implement this until lab4
	snapshot := make(map[common.PageID]LSN)

	for i := range bp.frames {
		frame := &bp.frames[i]

		frame.mu.Lock()

		if frame.valid {
			frame.PageLatch.RLock()

			rec := frame.recoveryLSN.Load()

			if rec != 0 {
				snapshot[frame.pageID] = LSN(rec - 1)
			} else if frame.dirty {
				snapshot[frame.pageID] = frame.LSN()
			}

			frame.PageLatch.RUnlock()
		}

		frame.mu.Unlock()
	}

	return snapshot
}
