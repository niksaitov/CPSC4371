package logging

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"os"

	"mit.edu/dsg/godb/storage"
)

// LogFileIterator reads log records sequentially from a log file.
//
// The log ends at the first record that is not fully and validly on disk: a
// zero size field, a record cut short by EOF, or a checksum mismatch. All of
// these are what a crash mid-write (a torn write) leaves behind, so they end the
// iteration cleanly. Error() only reports unexpected I/O failures.
//
// Each record returned by CurrentRecord owns its bytes, so it stays valid after
// Next is called again (recovery keeps records in transactions' undo logs).
type LogFileIterator struct {
	file   *os.File // nil when reading from a caller-owned reader
	reader *bufio.Reader

	nextLSN storage.LSN // offset of the first byte not yet consumed
	curLSN  storage.LSN // LSN of the current record (startLSN before the first Next)
	cur     storage.LogRecord

	done bool  // the end of the valid log was reached, or an error occurred
	err  error // first unexpected error
}

// NewLogFileIterator opens the log at path and positions the iterator at
// startLSN, which must be the offset of a record boundary (or the end of the log).
func NewLogFileIterator(path string, startLSN storage.LSN) (*LogFileIterator, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if _, err := file.Seek(int64(startLSN), io.SeekStart); err != nil {
		_ = file.Close()
		return nil, err
	}
	iter := newLogIterator(file, startLSN)
	iter.file = file
	return iter, nil
}

// newLogIterator iterates over records read from r, whose first byte is at
// startLSN. The caller keeps ownership of r.
func newLogIterator(r io.Reader, startLSN storage.LSN) *LogFileIterator {
	return &LogFileIterator{
		reader:  bufio.NewReader(r),
		nextLSN: startLSN,
		curLSN:  startLSN,
	}
}

// Next advances to the next valid record. It returns false at the end of the
// valid log or on an unexpected error (see Error).
func (iter *LogFileIterator) Next() bool {
	if iter.done {
		return false
	}
	rec, err := iter.readRecord()
	if err != nil {
		iter.done = true
		if !isEndOfLog(err) {
			iter.err = err
		}
		return false
	}
	iter.cur = rec
	iter.curLSN = iter.nextLSN
	iter.nextLSN += storage.LSN(rec.Size())
	return true
}

// errEndOfLog marks a zero size field, which is where the written log stops.
var errEndOfLog = errors.New("end of log")

// readRecord reads and verifies the record at the reader's position.
func (iter *LogFileIterator) readRecord() (storage.LogRecord, error) {
	sizeBytes, err := iter.reader.Peek(2)
	if err != nil {
		return storage.LogRecord{}, err
	}
	size := int(binary.LittleEndian.Uint16(sizeBytes))
	if size == 0 {
		return storage.LogRecord{}, errEndOfLog
	}
	// A fresh buffer per record keeps earlier records valid; see LogFileIterator.
	buf := make([]byte, size)
	if _, err := io.ReadFull(iter.reader, buf); err != nil {
		return storage.LogRecord{}, err
	}
	return storage.AsVerifiedLogRecord(buf)
}

// isEndOfLog reports whether err means the valid log simply ends here, as
// opposed to an I/O failure.
func isEndOfLog(err error) bool {
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, errEndOfLog) ||
		errors.Is(err, storage.ErrCorruptedLogRecord)
}

// CurrentRecord returns the record found by the last successful Next.
func (iter *LogFileIterator) CurrentRecord() storage.LogRecord {
	return iter.cur
}

// CurrentLSN returns the LSN of the current record, or startLSN before the first Next.
func (iter *LogFileIterator) CurrentLSN() storage.LSN {
	return iter.curLSN
}

// Error returns the first unexpected error. Reaching the end of the valid log,
// including at a torn write, is not an error.
func (iter *LogFileIterator) Error() error {
	return iter.err
}

// Close releases the log file. It is safe to call more than once.
func (iter *LogFileIterator) Close() error {
	if iter.file == nil {
		return nil
	}
	err := iter.file.Close()
	iter.file = nil
	return err
}

// endOfValidLog returns the offset just past the last valid record read from r,
// which must start at offset 0 of the log.
func endOfValidLog(r io.Reader) (int64, error) {
	iter := newLogIterator(r, 0)
	end := int64(0)
	for iter.Next() {
		end = int64(iter.CurrentLSN()) + int64(iter.CurrentRecord().Size())
	}
	return end, iter.Error()
}
