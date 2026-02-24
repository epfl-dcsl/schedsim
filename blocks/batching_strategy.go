package blocks

import (
	"math"

	"github.com/epfl-dcsl/schedsim/engine"
)

// BatchingStrategy decides how many items to collect before processing a batch.
// Called once when the first item is available (before accumulation starts).
// outQueueCap == 0 means the downstream queue is unbounded.
type BatchingStrategy interface {
	BatchSize(inQueueLen, outQueueLen, outQueueCap int) int
}

// TimedBatchingStrategy extends BatchingStrategy with time-based accumulation.
// Strategies implementing this interface collect items over a time window rather
// than blocking until a fixed count is reached.
type TimedBatchingStrategy interface {
	BatchingStrategy
	// MaxWaitDuration returns the maximum time (in simulation μs) to wait for
	// more items after the first item is dequeued. Returns 0 for no waiting.
	MaxWaitDuration(inQueueLen, outQueueLen, outQueueCap int) float64
	// ShouldFlushOnItem returns true when the batch should be flushed
	// immediately after adding an item (e.g., batch reached MaxSize).
	ShouldFlushOnItem(currentBatchLen, inQueueLen, outQueueLen, outQueueCap int) bool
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

// ProportionalPressureStrategy (strategy 6) scales batch size proportionally
// to combined input + output queue pressure. Alpha controls the weighting:
// pressure = alpha * inPressure + (1-alpha) * outPressure.
// Never waits — returns min(target, inQueueLen).
type ProportionalPressureStrategy struct {
	MaxSize int
	Alpha   float64
}

func (s ProportionalPressureStrategy) BatchSize(inQueueLen, outQueueLen, outQueueCap int) int {
	if inQueueLen <= 0 {
		return 1
	}
	inPressure := float64(inQueueLen) / float64(s.MaxSize)
	if inPressure > 1.0 {
		inPressure = 1.0
	}
	var outPressure float64
	if outQueueCap > 0 {
		outPressure = float64(outQueueLen) / float64(outQueueCap)
	}
	pressure := s.Alpha*inPressure + (1.0-s.Alpha)*outPressure
	target := 1 + int(pressure*float64(s.MaxSize-1))
	if target > inQueueLen {
		target = inQueueLen
	}
	if target > s.MaxSize {
		target = s.MaxSize
	}
	if target < 1 {
		target = 1
	}
	return target
}

// DeadlineBatchStrategy (strategy 7) waits up to a fixed deadline for items
// to accumulate (Nagle's algorithm). Bounds latency overhead at low load;
// fills batches naturally at high load.
// Implements TimedBatchingStrategy.
type DeadlineBatchStrategy struct {
	MaxSize int
	MaxWait float64 // maximum wait time in simulation μs
}

func (s DeadlineBatchStrategy) BatchSize(inQueueLen, _, _ int) int {
	if inQueueLen > s.MaxSize {
		return s.MaxSize
	}
	return inQueueLen
}

func (s DeadlineBatchStrategy) MaxWaitDuration(_, _, _ int) float64 {
	return s.MaxWait
}

func (s DeadlineBatchStrategy) ShouldFlushOnItem(currentBatchLen, _, _, _ int) bool {
	return currentBatchLen >= s.MaxSize
}

// EWMAAdaptiveStrategy (strategy 8) tracks the arrival rate via an
// exponentially weighted moving average and computes a batch size target:
// target = ceil(batchCost * lambdaEst). At moderate load the EWMA target caps
// the batch size to avoid over-batching. Under heavy load (queue deeper than
// the EWMA target), it becomes opportunistic — taking everything available up
// to MaxSize — so it degrades gracefully. Stateful — must be used as a pointer.
type EWMAAdaptiveStrategy struct {
	MaxSize          int
	Alpha            float64 // EWMA smoothing factor (0 < alpha < 1)
	BatchCost        float64 // fixed batch overhead (used to compute target)
	ewmaInterArrival float64 // EWMA of per-item inter-arrival time
	lastCallTime     float64 // last time BatchSize was called
	lastBatchSize    int     // previous batch size (to normalize dt)
	initialized      bool
}

func (s *EWMAAdaptiveStrategy) BatchSize(inQueueLen, _, _ int) int {
	now := engine.GetTime()
	if !s.initialized {
		s.lastCallTime = now
		s.lastBatchSize = 1
		s.initialized = true
		if inQueueLen > s.MaxSize {
			return s.MaxSize
		}
		if inQueueLen < 1 {
			return 1
		}
		return inQueueLen
	}
	dt := now - s.lastCallTime
	s.lastCallTime = now
	// Normalize dt by previous batch size to estimate per-item inter-arrival time.
	if dt > 0 && s.lastBatchSize > 0 {
		perItem := dt / float64(s.lastBatchSize)
		if s.ewmaInterArrival == 0 {
			s.ewmaInterArrival = perItem
		} else {
			s.ewmaInterArrival = s.Alpha*perItem + (1.0-s.Alpha)*s.ewmaInterArrival
		}
	}
	var ewmaTarget int
	if s.ewmaInterArrival > 0 {
		lambdaEst := 1.0 / s.ewmaInterArrival
		ewmaTarget = int(math.Ceil(s.BatchCost * lambdaEst))
	} else {
		ewmaTarget = 1
	}
	if ewmaTarget < 1 {
		ewmaTarget = 1
	}
	if ewmaTarget > s.MaxSize {
		ewmaTarget = s.MaxSize
	}
	// When queue is deeper than the EWMA target, be opportunistic (take all
	// available) to maintain throughput under heavy load.
	target := ewmaTarget
	if inQueueLen > ewmaTarget {
		target = inQueueLen
	}
	if target > s.MaxSize {
		target = s.MaxSize
	}
	s.lastBatchSize = target
	if target < 1 {
		target = 1
	}
	return target
}

// DrainAwareBatchStrategy (strategy 9) waits a short DrainWait for more items.
// If none arrive, the pipeline is draining — flush immediately.
// Set DrainWait ≈ 1/lambda (one expected inter-arrival time).
// Implements TimedBatchingStrategy.
type DrainAwareBatchStrategy struct {
	MaxSize   int
	DrainWait float64 // wait time in simulation μs
}

func (s DrainAwareBatchStrategy) BatchSize(inQueueLen, _, _ int) int {
	if inQueueLen > s.MaxSize {
		return s.MaxSize
	}
	return inQueueLen
}

func (s DrainAwareBatchStrategy) MaxWaitDuration(_, _, _ int) float64 {
	return s.DrainWait
}

func (s DrainAwareBatchStrategy) ShouldFlushOnItem(currentBatchLen, _, _, _ int) bool {
	return currentBatchLen >= s.MaxSize
}

// AdaptiveTimedStrategy (strategy 10) combines EWMA load tracking, timed
// waiting, and downstream pressure into one strategy. Stateful — must be
// used as a pointer. Implements TimedBatchingStrategy.
type AdaptiveTimedStrategy struct {
	MaxSize          int
	Alpha            float64 // EWMA smoothing factor
	BatchCost        float64 // fixed batch overhead
	DsWeight         float64 // downstream pressure weight
	ewmaInterArrival float64
	lastCallTime     float64
	lastBatchSize    int // previous batch size (to normalize dt)
	initialized      bool
	lastTarget       int // cached for MaxWaitDuration
}

func (s *AdaptiveTimedStrategy) BatchSize(inQueueLen, outQueueLen, outQueueCap int) int {
	now := engine.GetTime()
	if !s.initialized {
		s.lastCallTime = now
		s.lastBatchSize = 1
		s.initialized = true
		s.lastTarget = 1
		if inQueueLen > s.MaxSize {
			return s.MaxSize
		}
		if inQueueLen < 1 {
			return 1
		}
		return inQueueLen
	}
	dt := now - s.lastCallTime
	s.lastCallTime = now
	// Normalize dt by previous batch size to estimate per-item inter-arrival time.
	if dt > 0 && s.lastBatchSize > 0 {
		perItem := dt / float64(s.lastBatchSize)
		if s.ewmaInterArrival == 0 {
			s.ewmaInterArrival = perItem
		} else {
			s.ewmaInterArrival = s.Alpha*perItem + (1.0-s.Alpha)*s.ewmaInterArrival
		}
	}
	// Base target from EWMA.
	var base float64
	if s.ewmaInterArrival > 0 {
		lambdaEst := 1.0 / s.ewmaInterArrival
		base = math.Ceil(s.BatchCost * lambdaEst)
	} else {
		base = 1
	}
	// Downstream pressure boost.
	var dsPressure float64
	if outQueueCap > 0 {
		dsPressure = float64(outQueueLen) / float64(outQueueCap)
	}
	ewmaTarget := int(base * (1.0 + s.DsWeight*dsPressure))
	if ewmaTarget < 1 {
		ewmaTarget = 1
	}
	if ewmaTarget > s.MaxSize {
		ewmaTarget = s.MaxSize
	}
	s.lastTarget = ewmaTarget
	// When queue is deeper than the EWMA target, be opportunistic.
	target := ewmaTarget
	if inQueueLen > ewmaTarget {
		target = inQueueLen
	}
	if target > s.MaxSize {
		target = s.MaxSize
	}
	s.lastBatchSize = target
	if target < 1 {
		target = 1
	}
	return target
}

func (s *AdaptiveTimedStrategy) MaxWaitDuration(inQueueLen, _, _ int) float64 {
	if s.ewmaInterArrival <= 0 {
		return 0
	}
	remaining := s.lastTarget - inQueueLen
	if remaining <= 0 {
		return 0
	}
	return s.ewmaInterArrival * float64(remaining)
}

func (s *AdaptiveTimedStrategy) ShouldFlushOnItem(currentBatchLen, _, _, _ int) bool {
	return currentBatchLen >= s.lastTarget
}
