package storage

import (
	"math/bits"
	"sync"
	"sync/atomic"
	"unsafe"

	"mit.edu/dsg/godb/common"
)

// pageOffsetLSN is the byte offset of the LSN within the page.
const pageOffsetLSN = 0

// PageFrame represents a physical page of data in memory.
// It holds the raw bytes of the page and acts as the container for Buffer Pool management.
type PageFrame struct {
	// Bytes holds the raw physical data of the page.
	Bytes [common.PageSize]byte
	// PageLatch protects the content of the page from concurrent access.
	PageLatch sync.RWMutex
	// Hint: You will need to add fields and synchronization structures here to track the state of this page.

	mu       sync.Mutex // Protects the bookkeeping fields below.
	pageID   common.PageID
	valid    bool // False for an empty frame.
	pinCount int  // Number of callers currently using the page.
	dirty    bool // Modified since it was read from disk.

	recoveryLSN atomic.Int64
}

// Detect system endianness -- compiler should statically replace this with a constant
var isBigEndian = func() bool {
	buf := [2]byte{}
	*(*uint16)(unsafe.Pointer(&buf[0])) = uint16(0xCAFE)
	return buf[0] == 0xCA
}()

// LSN atomically reads the Log Sequence Number from the page header.
func (frame *PageFrame) LSN() LSN {
	ptr := (*uint64)(unsafe.Pointer(&frame.Bytes[pageOffsetLSN]))
	val := atomic.LoadUint64(ptr)
	if isBigEndian {
		val = bits.ReverseBytes64(val)
	}
	return LSN(val)
}

// MonotonicallyUpdateLSN atomically updates the LSN. The update is atomic and is only applied if the given lsn is
// larger than the current value.
func (frame *PageFrame) MonotonicallyUpdateLSN(lsn LSN) {
	// HINT: For lab 4, you may need to modify this function to ensure correct dirty page table computation
	for {
		old := frame.recoveryLSN.Load()
		next := int64(lsn) + 1

		if old != 0 && old <= next {
			break
		}

		if frame.recoveryLSN.CompareAndSwap(old, next) {
			break
		}
	}

	ptr := (*uint64)(unsafe.Pointer(&frame.Bytes[pageOffsetLSN]))
	newVal := uint64(lsn)
	for {
		rawCurrent := atomic.LoadUint64(ptr)
		logicalCurrent := rawCurrent
		if isBigEndian {
			logicalCurrent = bits.ReverseBytes64(rawCurrent)
		}
		if newVal <= logicalCurrent {
			return
		}
		rawNew := newVal
		if isBigEndian {
			rawNew = bits.ReverseBytes64(newVal)
		}
		if atomic.CompareAndSwapUint64(ptr, rawCurrent, rawNew) {
			return
		}
	}

}
