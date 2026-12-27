package service

import (
	"github.com/yunzck8s/KubeZhiwei/store"
	"sync/atomic"
	"time"
)

// Process counters have a fixed cardinality. No identity, query, quote or memory text is retained.
type memoryMetrics struct {
	recalls, personal, experience, bytes, micros, disabled                 atomic.Uint64
	prefiltered, declined, failed, modelCalls, inputTokens, outputTokens   atomic.Uint64
	created, corrected, invalidated, contested, undo, irrelevant, renewals atomic.Uint64
}

var memoryStats memoryMetrics

func MemoryStatistics() map[string]uint64 {
	m := &memoryStats
	return map[string]uint64{
		"recall_requests": m.recalls.Load(), "personal_items": m.personal.Load(), "experience_items": m.experience.Load(), "prompt_bytes": m.bytes.Load(), "recall_microseconds": m.micros.Load(), "disabled_turns": m.disabled.Load(),
		"extraction_prefiltered": m.prefiltered.Load(), "extraction_skipped": m.declined.Load(), "extraction_failed": m.failed.Load(), "model_calls": m.modelCalls.Load(), "input_tokens": m.inputTokens.Load(), "output_tokens": m.outputTokens.Load(),
		"created": m.created.Load(), "corrected": m.corrected.Load(), "invalidated": m.invalidated.Load(), "contested": m.contested.Load(), "undo": m.undo.Load(), "irrelevant": m.irrelevant.Load(), "renewals": m.renewals.Load(),
	}
}
func observeRecall(start time.Time, prompt string, items []store.TurnMemoryRecallItem) {
	memoryStats.recalls.Add(1)
	memoryStats.micros.Add(uint64(time.Since(start).Microseconds()))
	memoryStats.bytes.Add(uint64(len(prompt)))
	for _, r := range items {
		switch r.Layer {
		case "personal":
			memoryStats.personal.Add(1)
		case "experience":
			memoryStats.experience.Add(1)
		}
	}
}
func observeMemoryChange(op string) {
	switch op {
	case "create":
		memoryStats.created.Add(1)
	case "correct", "extend":
		memoryStats.corrected.Add(1)
	case "invalidate":
		memoryStats.invalidated.Add(1)
	case "conflict":
		memoryStats.contested.Add(1)
	case "undo":
		memoryStats.undo.Add(1)
	}
}
