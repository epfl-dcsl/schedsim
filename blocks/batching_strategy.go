package blocks

// BatchingStrategy decides how many items to collect before processing a batch.
// Called once when the first item is available (before accumulation starts).
// outQueueCap == 0 means the downstream queue is unbounded.
type BatchingStrategy interface {
	BatchSize(inQueueLen, outQueueLen, outQueueCap int) int
}

// EarlyFlushable is an optional extension for strategies that should flush a
// partial batch when the downstream queue frees up enough space.
type EarlyFlushable interface {
	BatchingStrategy
	// ShouldFlushEarly returns true when the current partial batch should be
	// flushed because the downstream queue has enough room for it.
	ShouldFlushEarly(currentBatchLen, outQueueLen, outQueueCap int) bool
}

// NoBatchStrategy always processes one request at a time.
type NoBatchStrategy struct{}

func (s NoBatchStrategy) BatchSize(_, _, _ int) int { return 1 }

// AlwaysBatchStrategy always accumulates MaxSize items before processing.
type AlwaysBatchStrategy struct {
	MaxSize int
}

func (s AlwaysBatchStrategy) BatchSize(_, _, _ int) int { return s.MaxSize }

// BatchIfDownstreamFullStrategy accumulates a full batch only when the
// downstream queue is at capacity, otherwise processes one item at a time.
// Implements EarlyFlushable: flushes the partial batch as soon as the
// downstream queue has room for the entire current batch.
type BatchIfDownstreamFullStrategy struct {
	MaxSize int
}

func (s BatchIfDownstreamFullStrategy) BatchSize(_, outQueueLen, outQueueCap int) int {
	if outQueueCap > 0 && outQueueLen >= outQueueCap {
		return s.MaxSize
	}
	return 1
}

func (s BatchIfDownstreamFullStrategy) ShouldFlushEarly(currentBatchLen, outQueueLen, outQueueCap int) bool {
	return outQueueCap-outQueueLen >= currentBatchLen
}

// BatchIfDownstreamThresholdStrategy accumulates a full batch when the
// downstream queue depth reaches Threshold, otherwise processes one item at a time.
// Implements EarlyFlushable: flushes the partial batch when the queue drops back
// below Threshold and has room for the entire current batch.
type BatchIfDownstreamThresholdStrategy struct {
	MaxSize   int
	Threshold int
}

func (s BatchIfDownstreamThresholdStrategy) BatchSize(_, outQueueLen, _ int) int {
	if outQueueLen >= s.Threshold {
		return s.MaxSize
	}
	return 1
}

func (s BatchIfDownstreamThresholdStrategy) ShouldFlushEarly(currentBatchLen, outQueueLen, outQueueCap int) bool {
	return outQueueLen < s.Threshold && outQueueCap-outQueueLen >= currentBatchLen
}

// BatchIfInQueueBacklogStrategy accumulates a full batch when the stage's own
// input queue depth reaches Threshold, otherwise processes one item at a time.
// Use this when the current stage is the bottleneck and needs to amortize
// batchCost to increase throughput under load.
type BatchIfInQueueBacklogStrategy struct {
	MaxSize   int
	Threshold int
}

func (s BatchIfInQueueBacklogStrategy) BatchSize(inQueueLen, _, _ int) int {
	if inQueueLen >= s.Threshold {
		return s.MaxSize
	}
	return 1
}

// OpportunisticBatchStrategy always batches whatever is currently in the
// input queue, up to MaxSize. Never waits for more items to arrive.
type OpportunisticBatchStrategy struct {
	MaxSize int
}

func (s OpportunisticBatchStrategy) BatchSize(inQueueLen, _, _ int) int {
	if inQueueLen > s.MaxSize {
		return s.MaxSize
	}
	return inQueueLen
}
