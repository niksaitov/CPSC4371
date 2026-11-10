package storage

import (
	"encoding/binary"

	"mit.edu/dsg/godb/common"
)

// HeapPage Layout:
// LSN (8) | RowSize (2) | NumSlots (2) |  NumUsed (2) | Padding (2) | allocation Bitmap | deleted Bitmap | rows
type HeapPage struct {
	*PageFrame
	// Read-only header fields.
	rowSize  int
	numSlots int
	// Bitmap views.
	allocBm   Bitmap
	deletedBm Bitmap
	// Byte offset of the first tuple.
	tuplesStartOff int
}

const (
	rowSizeOff  int = 8
	numSlotsOff int = 10
	numUsedOff  int = 12
	allocBmOff  int = 16
)

const (
	bitsPerByte    int = 8
	bytesPerHeader int = 16
	bitsPerBmSlot  int = 1
)

// NumUsed returns the number of allocated slots, read from the page header.
func (hp HeapPage) NumUsed() int {
	return int(binary.LittleEndian.Uint16(hp.Bytes[numUsedOff : numUsedOff+2]))
}

// setNumUsed writes the number of allocated slots to the page header.
func (hp HeapPage) setNumUsed(numUsed int) {
	binary.LittleEndian.PutUint16(hp.Bytes[numUsedOff:numUsedOff+2], uint16(numUsed))
}

// NumSlots returns the number of tuple slots on the page.
func (hp HeapPage) NumSlots() int {
	return hp.numSlots
}

// RowSize returns the size in bytes of one tuple slot.
func (hp HeapPage) RowSize() int {
	return hp.rowSize
}

// InitializeHeapPage formats frame as an empty heap page for tuples described by desc. It fits as many
// slots as possible, given that each slot needs space for its row and one bit in each bitmap.
func InitializeHeapPage(desc *RawTupleDesc, frame *PageFrame) {
	// Guess numRows w/o accounting for alignment bytes.
	numSlotsGuess := (common.PageSize - bytesPerHeader) * bitsPerByte /
		(desc.bytesPerRow*bitsPerByte + 2*bitsPerBmSlot)

	common.Assert(
		numSlotsGuess > 0,
		"NumSlots <= 0. RowSize is likely too large. Check RowSize computed correctly!")

	// Align to nearest byte, then align to nearest 8 bytes.
	bytesPerBm := bmSizeFromNumSlots(numSlotsGuess)

	// Check if our guess works w/ alignment. Refine if not.
	for (numSlotsGuess*desc.bytesPerRow + bytesPerHeader + 2*bytesPerBm) > common.PageSize {
		numSlotsGuess -= 1
		bytesPerBm = bmSizeFromNumSlots(numSlotsGuess)
	}

	// Clear header fields except LSN; clear allocation and deletion bitmaps.
	clear(frame.Bytes[rowSizeOff : allocBmOff+2*bytesPerBm])

	binary.LittleEndian.PutUint16(
		frame.Bytes[rowSizeOff:rowSizeOff+2],
		uint16(desc.bytesPerRow))

	binary.LittleEndian.PutUint16(
		frame.Bytes[numSlotsOff:numSlotsOff+2],
		uint16(numSlotsGuess))
}

// bmSizeFromNumSlots returns the size in bytes of one bitmap, padded to 8-byte alignment.
func bmSizeFromNumSlots(numSlots int) int {
	return common.Align8((numSlots*bitsPerBmSlot + 7) / 8)
}

// AsHeapPage returns a HeapPage view over frame, which must hold an initialized heap page.
func (frame *PageFrame) AsHeapPage() HeapPage {
	rowSize := int(binary.LittleEndian.Uint16(frame.Bytes[rowSizeOff : rowSizeOff+2]))
	numSlots := int(binary.LittleEndian.Uint16(frame.Bytes[numSlotsOff : numSlotsOff+2]))

	common.Assert(numSlots > 0, "NumSlots <= 0. Frame likely does not hold an initialized heap page!")

	bmSize := bmSizeFromNumSlots(numSlots)
	// AsBitmap is a view (NOT A COPY) of the underlying array.
	// All changes to the bitmaps will change the frame bytes.
	allocBm := AsBitmap(frame.Bytes[allocBmOff:allocBmOff+bmSize], numSlots)
	deletedBm := AsBitmap(frame.Bytes[allocBmOff+bmSize:allocBmOff+2*bmSize], numSlots)

	return HeapPage{
		PageFrame:      frame,
		rowSize:        rowSize,
		numSlots:       numSlots,
		allocBm:        allocBm,
		deletedBm:      deletedBm,
		tuplesStartOff: allocBmOff + 2*bmSize,
	}
}

// FindFreeSlot returns the index of an unallocated slot, or -1 if the page is full.
func (hp HeapPage) FindFreeSlot() int {
	if hp.NumUsed() == hp.numSlots {
		return -1
	}
	// Assume almost all NumUsed() tuples frequently
	// occupy almost all slots in range 0-NumUsed().
	// The above is just an educated guess. Could be wrong.
	return hp.allocBm.FindFirstZero(hp.NumUsed())
}

// IsAllocated checks the allocation bitmap to see if a slot is valid.
func (hp HeapPage) IsAllocated(rid common.RecordID) bool {
	return hp.allocBm.LoadBit(int(rid.Slot))
}

// MarkAllocated sets the slot's allocation bit and keeps NumUsed in sync.
// Freeing a slot also clears its deleted bit.
func (hp HeapPage) MarkAllocated(rid common.RecordID, allocated bool) {
	wasAllocated := hp.allocBm.SetBit(int(rid.Slot), allocated)
	if !allocated {
		hp.deletedBm.SetBit(int(rid.Slot), false)
	}

	// Only update NumUsed if the bit actually flipped.
	if wasAllocated == allocated {
		return
	}
	if allocated {
		hp.setNumUsed(hp.NumUsed() + 1)
	} else {
		hp.setNumUsed(hp.NumUsed() - 1)
	}
}

// IsDeleted checks the deletion bitmap to see if a slot is logically deleted.
func (hp HeapPage) IsDeleted(rid common.RecordID) bool {
	return hp.deletedBm.LoadBit(int(rid.Slot))
}

// MarkDeleted sets the slot's deletion bit.
func (hp HeapPage) MarkDeleted(rid common.RecordID, deleted bool) {
	hp.deletedBm.SetBit(int(rid.Slot), deleted)
}

// AccessTuple returns the bytes of the slot's tuple. The slice aliases the page, not a copy.
func (hp HeapPage) AccessTuple(rid common.RecordID) RawTuple {
	tupleStart := hp.tuplesStartOff + hp.rowSize*int(rid.Slot)
	// 3-idx slice disallows access to other tuples through this slice.
	// E.g. attempting to append to this slice will create a new underlying array,
	// so the data in the next tuple won't be clobbered.
	return hp.Bytes[tupleStart : tupleStart+hp.rowSize : tupleStart+hp.rowSize]
}
