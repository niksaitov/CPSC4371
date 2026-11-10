package execution

import (
	"mit.edu/dsg/godb/common"
	"mit.edu/dsg/godb/planner"
	"mit.edu/dsg/godb/storage"
)

// AggregateExecutor implements hash-based aggregation.
type AggregateExecutor struct {
	// Fill me in!
	plan	*planner.AggregateNode	
	child 	Executor
	keyDesc	*storage.RawTupleDesc	// layout of GROUP BY values
	results []storage.Tuple			// 1 output row per group
	pos 	int 					// num rows returned so far
	built	bool					// child drained and built results?
}

func NewAggregateExecutor(plan *planner.AggregateNode, child Executor) *AggregateExecutor {
	keyTypes := plan.OutputSchema()[:len(plan.GroupByClause)]
	return &AggregateExecutor{
		plan:    plan,
		child:   child,
		keyDesc: storage.NewRawTupleDesc(keyTypes),
	}

}

func (e *AggregateExecutor) PlanNode() planner.PlanNode {
	return e.plan
}

func (e *AggregateExecutor) Init(ctx *ExecutorContext) error {
	e.results = nil
	e.pos = 0
	e.built = false
	return e.child.Init(ctx)
}

func (e *AggregateExecutor) Next() bool {
	// On the first call, read every tuple from the child and group them in a hash table.
	if !e.built {
		groups := NewExecutionHashTable[[]common.Value](e.keyDesc)
		groupVals := make([]common.Value, len(e.plan.GroupByClause))
 
		for e.child.Next() {
			row := e.child.Current()
 
			// find this row's group
			for i, expr := range e.plan.GroupByClause {
				groupVals[i] = expr.Eval(row)
			}
			key := storage.FromValues(groupVals...)
			aggs, found := groups.Get(key)
 
			// new group: COUNT starts at 0, everything else starts as NULL
			if !found {
				aggs = make([]common.Value, len(e.plan.AggClauses))
				for i, clause := range e.plan.AggClauses {
					if clause.Type == planner.AggCount {
						aggs[i] = common.NewIntValue(0)
					} else if clause.Expr.OutputType() == common.StringType {
						aggs[i] = common.NewNullString()
					} else {
						aggs[i] = common.NewNullInt()
					}
				}
				groups.Insert(key, aggs)
			}
 
			// update each aggregate with this row (aggs is the same slice stored in the table)
			for i, clause := range e.plan.AggClauses {
				val := clause.Expr.Eval(row)
				if val.IsNull() {
					continue // aggregates skip NULLs
				}
				switch clause.Type {
				case planner.AggCount:
					aggs[i] = common.NewIntValue(aggs[i].IntValue() + 1)
				case planner.AggSum:
					if aggs[i].IsNull() {
						aggs[i] = val
					} else {
						aggs[i] = common.NewIntValue(aggs[i].IntValue() + val.IntValue())
					}
				case planner.AggMin:
					if aggs[i].IsNull() || val.Compare(aggs[i]) < 0 {
						aggs[i] = val.Copy() // copy, since strings point into the child's buffer
					}
				case planner.AggMax:
					if aggs[i].IsNull() || val.Compare(aggs[i]) > 0 {
						aggs[i] = val.Copy()
					}
				}
			}
		}
		if e.child.Error() != nil {
			return false
		}
 
		// each output row is the group's GROUP BY values followed by its aggregates
		groups.Iterate(func(key storage.Tuple, aggs []common.Value) {
			e.results = append(e.results, key.Extend(aggs))
		})
		e.built = true
	}
 
	// Then return the groups one at a time.
	if e.pos >= len(e.results) {
		return false
	}
	e.pos++
	return true
}

func (e *AggregateExecutor) Current() storage.Tuple {
	return e.results[e.pos-1]
}

func (e *AggregateExecutor) Error() error {
	return e.child.Error()
}

func (e *AggregateExecutor) Close() error {
	e.results = nil
	return e.child.Close()
}
