# Lab 2 Write-up

## Division of Work

My partner and I split the lab between us. I implemented Parts 1 and 2 (the basic operators, the index scan and
lookup executors, and the insert, delete and update executors), the block nested loop join from Part 3, and
materialization from Part 4. My partner implemented the other two Part 3 operators and the other Part 4 operator.

## Time spent

It took us between 20 and 25 hr to complete this lab.

## Design Decisions

### Shared base for the modification executors

The one place where I deviated significantly from the proposed structure is the modification executors in Part 2.
Insert, delete and update all follow the same shape: drain the child, apply a change to the table heap and its indexes
for every row, and emit a single tuple with the number of modified rows. Instead of repeating that logic three times, I
moved it into a shared `modifyBase` type in `execution/modify_base.go`:

* `modifyBase` owns the lifecycle state (child, context, error, done flag, current tuple) and implements `Init`,
  `Current`, `Error` and `Close`. Each modification executor embeds it and gets those methods for free.
* `run(apply)` drains the child, calls a per-row function, keeps the first error, and produces the count tuple. Each
  executor's `Next` is just `return e.run(e.insertRow)` (or `deleteRow` / `updateRow`), so each file only contains the
  logic that is actually specific to that operation.
* Two small helpers, `newKeyBufs` and `buildKey`, build index keys from a row. Getting key construction wrong in one
  copy would silently leave an index out of sync with the table, so having a single implementation felt worth it.

The assumption behind this is that insert, delete and update are the only low-level modification operators. A
modification operator that does not fit the "drain the child, apply per row, return a count" pattern would not fit this
base and would need its own implementation.

### Failing loudly on invalid use

The second decision was to panic (via `common.Assert`) when an executor is used in a way the interface does not allow,
rather than quietly returning `false` or `nil`. I split executor calls into two cases:

* **Allowed:** the normal `Init` → `Next`/`Current` → `Close` sequence. This includes calling `Init` again to re-run
  an executor (with or without a `Close` in between), since the interface and the tests rely on that, and calling
  `Close` after a failed `Init`.
* **Fails loudly:** `Next` or `Current` before `Init` or after `Close`, `Close` before `Init`, and closing twice.

Each executor tracks this with an `open` flag. Real runtime failures (I/O errors, failed reads) are still reported
through `Error()` as usual; only misuse of the interface panics. My reasoning is that misuse is always a bug in the
calling code, and it is much easier to fix with a stack trace pointing at the bad call than with a pipeline that
silently returns zero rows. I expect this to save time in later labs.

## Challenges

As in the previous labs, my biggest challenge was navigating a large codebase: finding which function does what I need,
and then double-checking that it actually behaves the way I expect and is being used in the right context (for
example, which buffers a tuple may still point into, or what a helper does with its arguments). I am getting more
familiar with the codebase, but this verification still takes a significant amount of time.

Compared to Lab 1, debugging was fairly easy. There is no concurrency to reason about in the executors, and the tests
are comprehensive enough that failures usually point straight at the problem.

## Feedback

The main thing I would change is the amount of repetitive implementation work. Many executors share the same
structure (lifecycle handling, error tracking, draining a child, copying tuples into stable memory), and a lot of the
time went into writing that boilerplate again for each one. There might be room for something like C++-style
templating, or more shared scaffolding in the starter code, to cut down on this, although I am not sure such an
approach would be flexible enough to cover all the different operator types.

In general, I would prefer a lab with less coding work overall. Something like one operator from Part 1 as a warm-up,
two from Part 2, two from Part 3, and one from Part 4 would cover the same concepts with less repetition.
