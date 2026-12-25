package ratelimit

import "testing"

func TestTheTableForgetsWhatWasTouchedTheLongestAgo(t *testing.T) {
	table := newTable[string, int](2)
	*table.touch("a") = 1
	*table.touch("b") = 2
	*table.touch("a")++
	if *table.peek("b") != 2 { // peeking does not count as a touch
		t.Error("b is lost")
	}
	table.touch("c")
	if table.peek("b") != nil || *table.peek("a") != 2 || *table.peek("c") != 0 {
		t.Errorf("a %v, b %v, c %v", table.peek("a"), table.peek("b"), table.peek("c"))
	}
	table.remove("a")
	table.remove("a")
	if table.touch("d"); len(table.entries) != 2 || table.order.Len() != 2 || table.peek("c") == nil {
		t.Errorf("%d entries, %d in order", len(table.entries), table.order.Len())
	}
}
