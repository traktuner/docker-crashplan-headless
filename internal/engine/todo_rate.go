package engine

import (
	"math/big"
	"time"
)

// The speed the engine reports (sessionCompletedRateInBytesPerSec) counts
// deduplicated bytes and stays unchanged while files only get metadata
// versions. How fast the todo itself shrinks is the clearer sign of progress
// in those phases, so cphd derives it from successive readings.
const (
	todoRateMinSpan = 20 * time.Second
	todoRateWindow  = 120 * time.Second
	todoRateMaxKeep = 64
)

type todoSample struct {
	at           time.Time
	files, bytes *big.Int
}

// recordTodoRates stores this reading and fills TodoFilesPerSecond and
// TodoBytesPerSecond for every set with enough history. A todo that grew (a
// new scan added files) restarts the history for that set. Callers hold
// progressMu.
func (c *Client) recordTodoRates(out []DestinationProgress, now time.Time) {
	if c.todoSamples == nil {
		c.todoSamples = map[string][]todoSample{}
	}
	seen := map[string]bool{}
	for i := range out {
		for j := range out[i].Sets {
			set := &out[i].Sets[j]
			files, bytes := set.todo.remainingFiles, set.todo.remainingBytes
			if files == nil || bytes == nil || files.Sign() < 0 || bytes.Sign() < 0 {
				continue
			}
			key := out[i].TargetID + "/" + set.BackupSetID
			seen[key] = true
			history := c.todoSamples[key]
			if n := len(history); n > 0 {
				last := history[n-1]
				if files.Cmp(last.files) > 0 || bytes.Cmp(last.bytes) > 0 || !now.After(last.at) {
					history = nil
				}
			}
			cut := 0
			for cut < len(history) && now.Sub(history[cut].at) > todoRateWindow {
				cut++
			}
			history = append(history[cut:], todoSample{at: now, files: new(big.Int).Set(files), bytes: new(big.Int).Set(bytes)})
			if len(history) > todoRateMaxKeep {
				history = history[len(history)-todoRateMaxKeep:]
			}
			c.todoSamples[key] = history
			first := history[0]
			span := now.Sub(first.at)
			if span < todoRateMinSpan {
				continue
			}
			set.TodoFilesPerSecond = perSecond(new(big.Int).Sub(first.files, files), span)
			set.TodoBytesPerSecond = perSecond(new(big.Int).Sub(first.bytes, bytes), span)
		}
	}
	for key := range c.todoSamples {
		if !seen[key] {
			delete(c.todoSamples, key)
		}
	}
}

// perSecond returns delta/span as a whole decimal number.
func perSecond(delta *big.Int, span time.Duration) string {
	if delta.Sign() <= 0 {
		return "0"
	}
	scaled := new(big.Int).Mul(delta, big.NewInt(int64(time.Second)))
	return scaled.Quo(scaled, big.NewInt(int64(span))).String()
}
