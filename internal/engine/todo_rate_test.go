package engine

import (
	"math/big"
	"testing"
	"time"
)

func todoReading(files, bytes int64) []DestinationProgress {
	set := SetProgress{BackupSetID: "1"}
	set.todo.remainingFiles, set.todo.remainingBytes = big.NewInt(files), big.NewInt(bytes)
	return []DestinationProgress{{TargetID: "9", Sets: []SetProgress{set}}}
}

func TestTodoRateNeedsHistoryThenReportsShrink(t *testing.T) {
	c := &Client{}
	start := time.Unix(1_700_000_000, 0)
	first := todoReading(1000, 40_000_000_000)
	c.recordTodoRates(first, start)
	if s := first[0].Sets[0]; s.TodoFilesPerSecond != "" || s.TodoBytesPerSecond != "" {
		t.Fatalf("rate without history: %+v", s)
	}
	early := todoReading(990, 39_000_000_000)
	c.recordTodoRates(early, start.Add(10*time.Second))
	if early[0].Sets[0].TodoBytesPerSecond != "" {
		t.Fatal("rate before the minimum span")
	}
	later := todoReading(940, 32_000_000_000)
	c.recordTodoRates(later, start.Add(40*time.Second))
	if s := later[0].Sets[0]; s.TodoFilesPerSecond != "1" || s.TodoBytesPerSecond != "200000000" {
		t.Fatalf("got files %q bytes %q", s.TodoFilesPerSecond, s.TodoBytesPerSecond)
	}
}

func TestTodoRateRestartsWhenTodoGrowsAndDropsOldSamples(t *testing.T) {
	c := &Client{}
	start := time.Unix(1_700_000_000, 0)
	c.recordTodoRates(todoReading(100, 1000), start)
	grown := todoReading(500, 9000)
	c.recordTodoRates(grown, start.Add(30*time.Second))
	if grown[0].Sets[0].TodoBytesPerSecond != "" {
		t.Fatal("a grown todo must restart the history")
	}
	still := todoReading(500, 9000)
	c.recordTodoRates(still, start.Add(60*time.Second))
	if s := still[0].Sets[0]; s.TodoFilesPerSecond != "0" || s.TodoBytesPerSecond != "0" {
		t.Fatalf("an unchanged todo has rate 0, got %+v", s)
	}
	stale := todoReading(400, 8000)
	c.recordTodoRates(stale, start.Add(60*time.Second+todoRateWindow+time.Second))
	if stale[0].Sets[0].TodoBytesPerSecond != "" {
		t.Fatal("samples older than the window must not count")
	}
	c.recordTodoRates([]DestinationProgress{}, start.Add(10*time.Minute))
	if len(c.todoSamples) != 0 {
		t.Fatal("a vanished set must drop its history")
	}
}
