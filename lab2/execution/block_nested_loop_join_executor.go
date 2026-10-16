package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// The size of block, in bytes, that the join operator is allowed to buffer
const blockSize = 1 << 15

// BlockNestedLoopJoinExecutor implements the block nested loop join algorithm.
// It loads a block of tuples from the left child into memory and then scans the right child
// to find matches. This reduces the number of times the right child is sequentially scanned.
type BlockNestedLoopJoinExecutor struct {
	plan  *planner.NestedLoopJoinNode
	left  Executor
	right Executor
	ctx   *ExecutorContext

	// Per-run state, reset in Init.
	bufEntries int  // Left tuples currently loaded in buf.
	leftIdx    int  // Next block entry to compare against the current right tuple.
	haveRight  bool // The right child is positioned on a tuple for the current block.
	leftDone   bool // The left child is exhausted.
	rightUsed  bool // The right child was scanned for a block and must be re-initialized.

	// Fixed by the plan's schemas, set up once in the constructor.
	leftDesc      *storage.RawTupleDesc
	buf           []byte // Block of serialized left tuples: the only buffered data.
	maxBufEntries int    // Left tuples that fit in buf.
	outDesc       *storage.RawTupleDesc
	outBuf        []byte // Joined output tuple, reused for every match.

	cur  storage.Tuple
	err  error
	open bool // Init called and Close not yet called.
}

// NewBlockNestedLoopJoinExecutor creates a new BlockNestedLoopJoinExecutor.
func NewBlockNestedLoopJoinExecutor(plan *planner.NestedLoopJoinNode, left Executor, right Executor) *BlockNestedLoopJoinExecutor {
	leftDesc := storage.NewRawTupleDesc(plan.Left.OutputSchema())
	outDesc := storage.NewRawTupleDesc(plan.OutputSchema())

	// At least one entry, even if a single left tuple is wider than blockSize.
	maxBufEntries := max(1, blockSize/leftDesc.BytesPerTuple())

	return &BlockNestedLoopJoinExecutor{
		plan:          plan,
		left:          left,
		right:         right,
		leftDesc:      leftDesc,
		buf:           make([]byte, maxBufEntries*leftDesc.BytesPerTuple()),
		maxBufEntries: maxBufEntries,
		outDesc:       outDesc,
		outBuf:        make([]byte, outDesc.BytesPerTuple()),
	}
}

func (e *BlockNestedLoopJoinExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

// Init resets the join and initializes both children. Blocks are loaded lazily by Next.
func (e *BlockNestedLoopJoinExecutor) Init(ctx *ExecutorContext) error {
	e.ctx = ctx
	e.err = nil
	e.open = true
	e.bufEntries = 0
	e.leftIdx = 0
	e.haveRight = false
	e.leftDone = false
	e.rightUsed = false

	// Initialize both children even if the first fails, so Close can close both.
	leftErr := e.left.Init(ctx)
	rightErr := e.right.Init(ctx)
	if leftErr != nil {
		e.err = leftErr
	} else if rightErr != nil {
		e.err = rightErr
	}
	return e.err
}

// blockTuple returns a view of the i-th left tuple in the block.
func (e *BlockNestedLoopJoinExecutor) blockTuple(i int) storage.Tuple {
	sz := e.leftDesc.BytesPerTuple()
	return storage.FromRawTuple(e.buf[i*sz:(i+1)*sz], e.leftDesc, common.RecordID{})
}

// Next emits the next joined row whose predicate is true. 
// Each right tuple is compared against the
// whole block before the right child advances, 
// so the right child is scanned once per block.
// Next resumes where the previous call stopped,
// tracked by leftIdx, haveRight and bufEntries.
func (e *BlockNestedLoopJoinExecutor) Next() bool {
	common.Assert(e.open, "BNLJ: Next called before Init or after Close")
	for e.err == nil {
		if e.probeBlock() {
			return true
		}
		if e.advanceRight() {
			continue
		}
		// Right child exhausted (or this is the first call): move on to the next block.
		if e.err != nil || !e.loadBlock() {
			return false
		}
	}
	return false
}

// probeBlock compares the current right tuple against the remaining block entries and stops at
// the first match. It returns true with e.cur set to the joined row on a match.
func (e *BlockNestedLoopJoinExecutor) probeBlock() bool {
	if !e.haveRight {
		return false
	}
	right := e.right.Current()
	for e.leftIdx < e.bufEntries {
		// The predicate's columns refer to the joined schema, so evaluate it on the merged row.
		merged := storage.MergeTuples(e.outBuf, e.outDesc, e.blockTuple(e.leftIdx), right)
		e.leftIdx++
		if planner.ExprIsTrue(e.plan.Predicate.Eval(merged)) {
			e.cur = merged
			return true
		}
	}
	return false
}

// advanceRight moves the right child to its next tuple and rewinds the block scan for it.
// It returns false when the right child is exhausted, recording any error it reports.
func (e *BlockNestedLoopJoinExecutor) advanceRight() bool {
	if e.bufEntries > 0 && e.right.Next() {
		e.haveRight = true
		e.leftIdx = 0
		return true
	}
	e.haveRight = false
	if err := e.right.Error(); err != nil {
		e.err = err
	}
	return false
}

// loadBlock copies the next block of left tuples into buf and rewinds the right child for it.
// It returns false when there is nothing left to join, recording any error.
func (e *BlockNestedLoopJoinExecutor) loadBlock() bool {
	if e.leftDone {
		return false
	}

	// Copy, don't keep, the left tuples: the left child reuses its buffer on every Next.
	sz := e.leftDesc.BytesPerTuple()
	e.bufEntries = 0
	for e.bufEntries < e.maxBufEntries && e.left.Next() {
		i := e.bufEntries
		e.left.Current().WriteToBuffer(e.buf[i*sz:(i+1)*sz], e.leftDesc)
		e.bufEntries++
	}
	if e.bufEntries < e.maxBufEntries {
		e.leftDone = true
		if err := e.left.Error(); err != nil {
			e.err = err
			return false
		}
	}
	if e.bufEntries == 0 {
		return false
	}

	// Init positioned the right child at its start for the first block; later blocks rescan it.
	if e.rightUsed {
		if err := e.right.Init(e.ctx); err != nil {
			e.err = err
			return false
		}
	}
	e.rightUsed = true
	return true
}

func (e *BlockNestedLoopJoinExecutor) Current() storage.Tuple {
	common.Assert(e.open, "BNLJ: Current called before Init or after Close")
	return e.cur
}

func (e *BlockNestedLoopJoinExecutor) Error() error {
	return e.err
}

func (e *BlockNestedLoopJoinExecutor) Close() error {
	common.Assert(e.open, "BNLJ: Close called before Init or twice")
	e.open = false
	leftErr := e.left.Close()
	rightErr := e.right.Close()
	err := leftErr
	if err == nil {
		err = rightErr
	}
	if err != nil && e.err == nil {
		e.err = err
	}
	return err
}
