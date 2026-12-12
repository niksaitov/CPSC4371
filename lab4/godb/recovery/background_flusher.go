package recovery

import (
	"log"
	"sync"
	"time"

	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/storage"
)

// BackgroundFlusher is a standalone component responsible for periodically
// flushing dirty pages from the BufferPool to disk.
// This helps keep the Checkpoint/recovery time bounded.
type BackgroundFlusher struct {
	bp       *storage.BufferPool
	interval time.Duration

	mu      sync.Mutex // guards started and stopped
	started bool
	stopped bool

	stop chan struct{} // closed by Stop to tell the goroutine to exit
	done chan struct{} // closed by the goroutine when it has exited
}

// NewBackgroundFlusher creates a new flusher instance.
func NewBackgroundFlusher(bp *storage.BufferPool, interval time.Duration) *BackgroundFlusher {
	common.Assert(interval > 0, "flush interval must be positive, got %v", interval)
	return &BackgroundFlusher{
		bp:       bp,
		interval: interval,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// Start initiates background flushing every interval. Calling it again, or
// after Stop, does nothing.
func (bf *BackgroundFlusher) Start() {
	bf.mu.Lock()
	defer bf.mu.Unlock()
	if bf.started || bf.stopped {
		return
	}
	bf.started = true
	go bf.run()
}

// Stop signals the flusher to shut down and blocks until complete. A flush
// already in progress finishes first. It is safe to call more than once, and
// without Start.
func (bf *BackgroundFlusher) Stop() {
	bf.mu.Lock()
	if !bf.stopped {
		bf.stopped = true
		close(bf.stop)
	}
	started := bf.started
	bf.mu.Unlock()
	if started {
		<-bf.done
	}
}

// run flushes every dirty page each interval until Stop is called.
func (bf *BackgroundFlusher) run() {
	defer close(bf.done)
	ticker := time.NewTicker(bf.interval)
	defer ticker.Stop()
	for {
		select {
		case <-bf.stop:
			return
		case <-ticker.C:
		}
		// A failed flush is not fatal: the pages stay dirty, so the next round
		// retries them, and until then recovery just replays more of the log.
		if err := bf.bp.FlushAllPages(); err != nil {
			log.Printf("background flusher: flushing pages failed: %v", err)
		}
	}
}
