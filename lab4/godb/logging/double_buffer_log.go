package logging

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"mit.edu/dsg/godb/storage"
)

const (
	flushInterval = 5 * time.Millisecond
	logBufferSize = 1 << 20
)

var ErrLogClosed = errors.New("log manager is closed")

// Appenders copy records into the active buffer under mu. A single background
// goroutine (flushLoop) owns all disk I/Os.
//
// The spare buffer is nil while the flusher is writing it. An appender blocks
// only when the active buffer is full and the spare is out.
//
// Flushes are triggered by the flush timer (flushInterval), a full active
// buffer, a WaitUntilFlushed caller, or Close.
// 
// Records appended while a flush
// is in progress are batched into the next one (group commit).
type DoubleBufferLogManager struct {
	file *os.File

	mu   sync.Mutex
	cond *sync.Cond // on mu; broadcast after every flush and on close

	active      []byte      // buffer appenders write into
	activeStart storage.LSN // LSN of active[0]
	spare       []byte      // idle buffer; nil while the flusher is writing it
	nextLSN     storage.LSN // LSN the next appended record will get
	closed      bool        // no more appends accepted
	err         error       // sticky I/O error; once set, the log is unusable

	// flushedUntil is the byte offset up to which the log is durable. It is only
	// written under mu, but stored atomically so FlushedUntil() is lock-free.
	flushedUntil atomic.Int64

	wake chan struct{} // buffered(1): asks the flusher to flush now
	done chan struct{} // closed when flushLoop exits
}

// NewDoubleBufferLogManager opens (or creates) the log at logPath and starts the
// background flusher. New records are appended after the last valid record in
// the file; any torn tail left by a crash is truncated first, so that it does not
// sit between old and new records and cut off every later record when read.
func NewDoubleBufferLogManager(logPath string) (*DoubleBufferLogManager, error) {
	file, err := os.OpenFile(logPath, os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		return nil, err
	}

	end, err := validLogEnd(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := truncateTornTail(file, end); err != nil {
		_ = file.Close()
		return nil, err
	}

	lm := &DoubleBufferLogManager{
		file:        file,
		active:      make([]byte, 0, logBufferSize),
		activeStart: storage.LSN(end),
		spare:       make([]byte, 0, logBufferSize),
		nextLSN:     storage.LSN(end),
		wake:        make(chan struct{}, 1),
		done:        make(chan struct{}),
	}
	lm.cond = sync.NewCond(&lm.mu)
	lm.flushedUntil.Store(end)

	go lm.flushLoop()
	return lm, nil
}

// validLogEnd returns the offset just past the last valid record in the file.
func validLogEnd(file *os.File) (int64, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	reader := bufio.NewReader(file)
	var offset int64
	buf := make([]byte, 0, 1<<16)
	for {
		sizeBytes, err := reader.Peek(2)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return offset, nil
			}
			return 0, err
		}
		size := int(binary.LittleEndian.Uint16(sizeBytes))
		if size == 0 {
			return offset, nil
		}
		buf = buf[:size]
		if _, err := io.ReadFull(reader, buf); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return offset, nil
			}
			return 0, err
		}
		if _, err := storage.AsVerifiedLogRecord(buf); err != nil {
			return offset, nil
		}
		offset += int64(size)
	}
}

// truncateTornTail cuts the file down to end if anything follows it.
func truncateTornTail(file *os.File, end int64) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() == end {
		return nil
	}
	if err := file.Truncate(end); err != nil {
		return err
	}
	return file.Sync()
}

// Append copies record into the active buffer and returns its LSN. 
// It blocks only when both buffers are full.
func (lm *DoubleBufferLogManager) Append(record storage.LogRecord) (storage.LSN, error) {
	size := record.Size()
	if size > logBufferSize {
		return 0, fmt.Errorf("log record of %d bytes exceeds log buffer size %d", size, logBufferSize)
	}

	lm.mu.Lock()
	defer lm.mu.Unlock()
	for {
		if lm.closed {
			return 0, ErrLogClosed
		}
		if lm.err != nil {
			return 0, lm.err
		}
		if len(lm.active)+size <= cap(lm.active) {
			break
		}
		// Active buffer is full: ask for a flush and wait for the swap.
		lm.requestFlush()
		lm.cond.Wait()
	}

	lsn := lm.nextLSN
	start := len(lm.active)
	lm.active = lm.active[:start+size]
	record.WriteToLog(lm.active[start:])
	lm.nextLSN += storage.LSN(size)
	return lsn, nil
}

// WaitUntilFlushed blocks until the record at lsn and every record before it are
// durable. If no record at lsn has been appended yet, it waits for everything
// appended so far, so it never waits for records that may never arrive.
func (lm *DoubleBufferLogManager) WaitUntilFlushed(lsn storage.LSN) error {
	if int64(lsn) < lm.flushedUntil.Load() {
		return nil
	}

	lm.mu.Lock()
	defer lm.mu.Unlock()
	target := min(lsn+1, lm.nextLSN)
	for storage.LSN(lm.flushedUntil.Load()) < target {
		if lm.err != nil {
			return lm.err
		}
		lm.requestFlush()
		lm.cond.Wait()
	}
	return nil
}

// Close flushes all buffered records, stops the flusher and closes the file.
// Appends that arrive after Close starts return ErrLogClosed.
func (lm *DoubleBufferLogManager) Close() error {
	lm.mu.Lock()
	if lm.closed {
		lm.mu.Unlock()
		<-lm.done
		return nil
	}
	lm.closed = true
	// Wake appenders blocked on a full buffer so they see closed and return.
	lm.cond.Broadcast()
	lm.mu.Unlock()

	// The flusher drains everything appended before closed was set, then exits.
	lm.requestFlush()
	<-lm.done

	lm.mu.Lock()
	flushErr := lm.err
	lm.mu.Unlock()
	return errors.Join(flushErr, lm.file.Close())
}

func (lm *DoubleBufferLogManager) Iterator(startLSN storage.LSN) (storage.LogIterator, error) {
	return NewLogFileIterator(lm.file.Name(), startLSN)
}

// FlushedUntil returns the offset just past the last durable record.
func (lm *DoubleBufferLogManager) FlushedUntil() storage.LSN {
	return storage.LSN(lm.flushedUntil.Load())
}

// requestFlush wakes the flusher without blocking. A pending request already
// covers this one, so a full channel is fine.
func (lm *DoubleBufferLogManager) requestFlush() {
	select {
	case lm.wake <- struct{}{}:
	default:
	}
}

// flushLoop is the background goroutine that performs all disk writes.
func (lm *DoubleBufferLogManager) flushLoop() {
	defer close(lm.done)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-lm.wake:
		case <-ticker.C:
		}
		if !lm.flushOnce() {
			return
		}
	}
}

// flushOnce swaps out the active buffer and writes it to disk. It returns false
// once the log is closed and fully drained (or failed), telling the loop to exit.
func (lm *DoubleBufferLogManager) flushOnce() bool {
	lm.mu.Lock()
	if lm.err != nil || len(lm.active) == 0 {
		keepGoing := !lm.closed && lm.err == nil
		lm.mu.Unlock()
		return keepGoing
	}
	// The spare is always present here: only this goroutine takes it, and it
	// gives it back before returning.
	buf, start := lm.active, lm.activeStart
	lm.active, lm.spare = lm.spare, nil
	lm.activeStart = lm.nextLSN
	// Appenders blocked on a full buffer can continue into the fresh active
	// buffer now; they must not wait for the disk write below.
	lm.cond.Broadcast()
	lm.mu.Unlock()

	_, err := lm.file.WriteAt(buf, int64(start))
	if err == nil {
		err = lm.file.Sync()
	}

	lm.mu.Lock()
	if err != nil {
		lm.err = fmt.Errorf("log flush failed: %w", err)
	} else {
		lm.flushedUntil.Store(int64(start) + int64(len(buf)))
	}
	lm.spare = buf[:0]
	lm.cond.Broadcast()
	// If closing, keep looping until the active buffer is drained.
	keepGoing := lm.err == nil && (!lm.closed || len(lm.active) > 0)
	if keepGoing && lm.closed {
		lm.requestFlush()
	}
	lm.mu.Unlock()
	return keepGoing
}
