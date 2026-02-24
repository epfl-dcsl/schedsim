# New Batching Strategies (6-10): Design, Intuition, and Results

This document explains the five new batching strategies added to the pipeline simulator,
the problems they solve, and how they perform across different load regimes.

---

## Background: Why Batching Matters

In a pipeline stage, each batch invocation pays a fixed overhead (`batch_cost`) plus a
per-request cost (`cost_factor * value`). For a batch of size B:

```
total_cost = batch_cost + cost_factor * B * mean_service_time
per_request_cost = batch_cost/B + cost_factor * mean_service_time
```

The per-request cost decreases as B grows because the fixed `batch_cost` is amortized.
At high load this amortization is critical for throughput. At low load, waiting to fill
large batches adds latency. The challenge: picking the right batch size dynamically.

### Limitations of Strategies 0-5

| Strategy | Decision | Problem |
|----------|----------|---------|
| 0 NoBatch | Always 1 | Pays full batch_cost per request; throughput collapses under load |
| 1 AlwaysBatch | Always MaxSize | Waits for MaxSize items; terrible latency at low load |
| 2 Downstream-Full | Binary: 1 or MaxSize | No graduated response |
| 3 Threshold | Binary: 1 or MaxSize | Same; needs manual threshold tuning |
| 4 Input-Backlog | Binary: 1 or MaxSize | Same; ignores downstream state |
| 5 Opportunistic | Take what's available | Never waits; can't amortize at low load when queue is empty |

All are **stateless** (no memory), **binary** (1 or MaxSize), and have **no time
awareness** (can't set latency deadlines). The new strategies address these gaps.

---

## Test Setup

All benchmarks use a **2-stage pipeline** (`--topo=3 --mu=0.1 --duration=10000000`):

- **Stage 0 (batching stage):** `batch_cost=40`, `cost_factor=1.0`, `cost_metric=0`
- **Stage 1 (downstream):** `batch_cost=0`, `cost_factor=0.5`, `cost_metric=0`, `in_queue_cap=64`

With `mu=0.1`, the mean service time is 10 us. Stage 0's per-request cost with batch
size B is `40/B + 10`. The system needs B >= 4 to sustain lambda=0.05, and much larger
batches for lambda=0.09.

Three load levels tested:

| Regime | Lambda | Offered Load | Character |
|--------|--------|-------------|-----------|
| Low | 0.01 | ~10% | Mostly idle; latency is what matters |
| Medium | 0.05 | ~50% | Balanced; need some batching to keep up |
| High | 0.09 | ~90% | Near saturation; aggressive batching needed |

---

## Strategy 6: Proportional Pressure

### Config

```json
// cfgs/proportional_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 6, "max_batch_size": 32, "in_queue_cap": 0, "alpha": 0.5 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

Instead of a binary "batch or don't batch" decision, scale the batch size smoothly
based on how much pressure the system is under. Combine two signals:

- **Input pressure:** How full is my input queue relative to MaxSize?
- **Output pressure:** How full is the downstream queue relative to its capacity?

When both queues are nearly empty, pressure is low and the batch size is ~1 (low
latency). When queues fill up, pressure rises and the batch size grows toward MaxSize
(high throughput). The `alpha` parameter controls the weighting between the two
signals.

### How It Works

```
inPressure  = clamp(inQueueLen / MaxSize, 0, 1)
outPressure = outQueueLen / outQueueCap    (0 if unbounded)
pressure    = alpha * inPressure + (1 - alpha) * outPressure
target      = 1 + floor(pressure * (MaxSize - 1))
return      = min(target, inQueueLen, MaxSize)
```

Key property: **never waits**. It only takes items that are already in the queue.
This means it can't amortize batch_cost when the queue happens to be empty.

### When to Use

- You want a simple, smooth response to load without time-based complexity
- Both input and output queue signals are meaningful (bounded downstream queue)
- You don't need batch_cost amortization at very low load

---

## Strategy 7: Deadline Batching

### Config

```json
// cfgs/deadline_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 7, "max_batch_size": 32, "in_queue_cap": 0, "max_wait": 100.0 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

This is Nagle's algorithm applied to batching. After receiving the first request,
start a timer. Keep collecting requests until either the batch is full (MaxSize) or
the timer expires (max_wait). This bounds the worst-case latency overhead: no request
waits longer than `max_wait` microseconds for its batch to be flushed.

At high load, batches fill before the deadline fires, so the timer is irrelevant.
At low load, the timer fires and flushes a partial batch, adding at most `max_wait`
latency per batch.

### How It Works

Uses the `TimedBatchingStrategy` interface:

1. Drain any immediately available items (up to MaxSize)
2. If batch isn't full, start a timer for `max_wait` us
3. Collect arriving items via `WaitInterruptible`
4. Flush when batch reaches MaxSize OR timer expires

### When to Use

- You want a hard latency bound on batching delay
- The workload is predictable enough that a fixed `max_wait` makes sense
- Simple to reason about: one tuning parameter

### Tradeoff

The `max_wait` value is static. Set it too low and you don't batch enough. Set it too
high and low-load latency suffers. It doesn't adapt to changing conditions.

---

## Strategy 8: EWMA Adaptive

### Config

```json
// cfgs/ewma_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 8, "max_batch_size": 64, "in_queue_cap": 0, "alpha": 0.1 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

Track the arrival rate using an Exponentially Weighted Moving Average (EWMA) and
compute the batch size that amortizes `batch_cost` optimally:

```
target = ceil(batch_cost * lambda_est)
```

This is the batch size where the amortized fixed overhead per request approximately
equals the inter-arrival time. At low load (small lambda), target is small (good
latency). At high load (large lambda), target grows (good throughput).

When the input queue is deeper than the EWMA target, the strategy switches to
**opportunistic mode** -- taking everything available up to MaxSize. This prevents
throughput collapse when the EWMA formula underestimates the needed batch size (which
happens when per-item cost is significant relative to batch_cost).

### How It Works

1. On each `BatchSize()` call, compute elapsed time since the last call
2. Divide by the previous batch size to estimate per-item inter-arrival time
3. Update the EWMA: `ewmaInterArrival = alpha * sample + (1-alpha) * ewmaInterArrival`
4. Compute target: `ceil(batch_cost / ewmaInterArrival)`
5. If `inQueueLen > target`: be opportunistic (take all available, up to MaxSize)
6. Otherwise: return `min(target, inQueueLen)`

**Never waits** for items that haven't arrived yet. The `alpha` parameter controls
how quickly the EWMA adapts (higher = more responsive to recent changes, noisier;
lower = smoother, slower to adapt).

### When to Use

- The workload varies over time and you want automatic adaptation
- You don't want to tune a static threshold or deadline
- You care about both low-load latency and high-load throughput

### Tradeoff

- Cold-start: the first few batches have no arrival rate estimate
- The EWMA tracks a smoothed average; it can lag behind sudden load spikes
- `alpha` is still a tuning parameter (though less sensitive than `max_wait`)

---

## Strategy 9: Drain-Aware Batching

### Config

```json
// cfgs/drain_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 9, "max_batch_size": 32, "in_queue_cap": 0, "drain_wait": 50.0 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

The "last batch" problem: with AlwaysBatch, the final items in a burst can wait
forever for more items that never come. Drain-Aware solves this by setting a short
timeout (`drain_wait`). If no new items arrive within the timeout, the pipeline is
"draining" -- flush the partial batch immediately.

Set `drain_wait` to approximately one expected inter-arrival time (`1/lambda`). During
active bursts, items arrive within `drain_wait` and batches fill naturally. When a
burst ends, the timeout fires and flushes the leftover items promptly.

### How It Works

Uses the `TimedBatchingStrategy` interface, identical mechanism to Strategy 7 but with
a different conceptual use:

1. Drain immediately available items
2. If batch isn't full, wait `drain_wait` us for more items
3. Flush when batch reaches MaxSize OR timeout fires

The difference from Strategy 7 is the intent: `max_wait` is a latency SLA (set
based on latency requirements), while `drain_wait` is an arrival-rate probe (set
based on expected inter-arrival time).

### When to Use

- Bursty workloads where you want to batch within bursts but flush quickly between them
- You know the approximate arrival rate and can set `drain_wait` accordingly
- You want to prevent the "last batch waiting forever" problem

### Tradeoff

- Static `drain_wait` doesn't adapt to changing arrival rates
- Ignores downstream state entirely
- Every batch at low load pays the `drain_wait` penalty

---

## Strategy 10: Adaptive Timed (EWMA + Deadline + Downstream Pressure)

### Config

```json
// cfgs/adaptive_timed_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 10, "max_batch_size": 64, "in_queue_cap": 0, "alpha": 0.1, "ds_weight": 0.5 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

Combine the best ideas from strategies 6, 7, and 8 into one:

- **EWMA** (from strategy 8): track arrival rate, compute base target
- **Downstream pressure** (from strategy 6): boost the target when the next stage is congested
- **Timed waiting** (from strategy 7): wait for items to accumulate up to the target
- **Opportunistic fallback**: when queue is deeper than the target, take everything

This is the "kitchen sink" strategy. It adapts to load changes (EWMA), responds to
backpressure (downstream weight), waits intelligently (adaptive deadline), and handles
congestion gracefully (opportunistic mode).

### How It Works

1. Update EWMA inter-arrival estimate (same as Strategy 8, normalized by previous batch size)
2. Compute base target: `ceil(batch_cost * lambda_est)`
3. Apply downstream pressure boost: `target = base * (1 + ds_weight * outQueueLen/outQueueCap)`
4. If `inQueueLen > target`: be opportunistic (take all available, up to MaxSize)
5. Otherwise: drain available items, then wait `ewmaInterArrival * (target - inQueueLen)` us for more
6. Flush when batch reaches target OR timer expires

The wait budget is **adaptive**: it's the estimated time for the remaining needed items
to arrive, based on the EWMA arrival rate. At high load this is near-zero (items arrive
fast). At low load it's a reasonable wait that doesn't overshoot.

### When to Use

- You want the most adaptive strategy and are OK with more tuning parameters
- The downstream queue has bounded capacity (so `ds_weight` has meaning)
- You need consistently good performance across a wide range of load levels

### Tradeoff

- Three tuning parameters: `alpha`, `ds_weight`, and implicit via `batch_cost`
- More complex to reason about than single-mechanism strategies
- EWMA cold-start applies here too

---

## Benchmark Results

### Common Parameters

```
--topo=3  --mu=0.1  --duration=10000000
```

All configs use a 2-stage pipeline. Stage 0 has `batch_cost=40, cost_factor=1.0`.
Stage 1 has `batch_cost=0, cost_factor=0.5, in_queue_cap=64`.

With `mu=0.1`, mean service time = 10 us. Single-request cost at stage 0 = 40 + 10 = 50 us,
giving a max single-item throughput of 0.020 reqs/us. Batching is necessary to sustain
lambda > 0.02.

### Low Load: lambda=0.01

```
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/<config>.json
```

| Strategy | Config | Count | AVG | p50 | p99 | Throughput |
|----------|--------|------:|----:|----:|----:|-----------:|
| 0 NoBatch | `nobatch_demo.json` | 99,787 | 81.0 | 67.4 | 238.1 | 0.0100 |
| 1 AlwaysBatch | `batch_demo.json` | 100,008 | 493.1 | 443.5 | 1326.8 | 0.0100 |
| 5 Opportunistic | `test_strat5.json` | 99,800 | 70.4 | 63.3 | 153.2 | 0.0100 |
| **6 Proportional** | `proportional_demo.json` | 99,742 | 70.8 | 63.4 | 157.6 | 0.0100 |
| **7 Deadline** | `deadline_demo.json` | 100,455 | 163.4 | 161.5 | 282.5 | 0.0100 |
| **8 EWMA** | `ewma_demo.json` | 99,915 | 70.3 | 63.5 | 154.5 | 0.0100 |
| **9 Drain-Aware** | `drain_demo.json` | 100,010 | 121.0 | 114.6 | 218.5 | 0.0100 |
| **10 Adaptive** | `adaptive_timed_demo.json` | 99,700 | 70.5 | 63.1 | 153.8 | 0.0100 |

**Observations:**

- All strategies sustain the offered load (all ~100K requests completed).
- **Strategies 5, 6, 8, 10** have the lowest latency (~70 us avg) because they never wait
  when the queue is nearly empty.
- **Strategy 0 (NoBatch)** is slightly worse (81 us) because it pays the full batch_cost=40
  per request with no amortization.
- **Strategy 7 (Deadline)** adds ~100 us (its `max_wait` value) to every batch at low load.
  The p50 of 161.5 us shows most batches fire at the deadline with only 1-2 items.
- **Strategy 9 (Drain-Aware)** adds ~50 us (its `drain_wait` value) per batch.
- **Strategy 1 (AlwaysBatch)** is the worst at 493 us avg -- it waits for 8 items
  that arrive slowly at lambda=0.01 (one every ~100 us on average).

**Winner:** Strategies 5, 6, 8, 10 (all ~70 us; never-wait strategies dominate).

---

### Medium Load: lambda=0.05

```
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/<config>.json
```

| Strategy | Config | Count | AVG | p50 | p99 | Throughput |
|----------|--------|------:|----:|----:|----:|-----------:|
| 0 NoBatch | `nobatch_demo.json` | 199,988 | 2,991,725 | 2,991,888 | 5,930,038 | 0.0200 |
| 1 AlwaysBatch | `batch_demo.json` | 499,921 | 231.7 | 226.2 | 414.0 | 0.0500 |
| 5 Opportunistic | `test_strat5.json` | 498,926 | 159.0 | 149.2 | 352.3 | 0.0499 |
| **6 Proportional** | `proportional_demo.json` | 499,506 | 180.9 | 172.8 | 376.4 | 0.0500 |
| **7 Deadline** | `deadline_demo.json` | 499,433 | 383.2 | 374.7 | 699.1 | 0.0499 |
| **8 EWMA** | `ewma_demo.json` | 499,350 | 159.6 | 149.6 | 352.5 | 0.0499 |
| **9 Drain-Aware** | `drain_demo.json` | 498,541 | 271.8 | 262.3 | 535.1 | 0.0499 |
| **10 Adaptive** | `adaptive_timed_demo.json` | 498,274 | 159.3 | 149.3 | 351.5 | 0.0498 |

**Observations:**

- **Strategy 0 (NoBatch) catastrophically fails.** Only 200K of ~500K requests
  completed. Avg latency is 3 million us. The system cannot sustain lambda=0.05
  without batching (max throughput = 1/50 = 0.020).
- **Strategies 5, 8, 10** lead with ~159 us avg. Their opportunistic behavior
  naturally takes larger batches as the queue builds up under load.
- **Strategy 6 (Proportional)** is slightly worse at 181 us. Its graduated response
  sometimes under-batches compared to pure opportunistic when alpha=0.5 blends in
  a low downstream signal.
- **Strategy 7 (Deadline)** at 383 us. The `max_wait=100` adds overhead even when items
  are available, because the timer starts after the first item.
- **Strategy 9 (Drain-Aware)** at 272 us. The `drain_wait=50` penalty is visible.
- **Strategy 1 (AlwaysBatch)** works (232 us) because at lambda=0.05 the 8-item
  batches fill in reasonable time.

**Winner:** Strategies 5, 8, 10 (all ~159 us).

---

### High Load: lambda=0.09

```
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/<config>.json
```

| Strategy | Config | Count | AVG | p50 | p99 | Throughput |
|----------|--------|------:|----:|----:|----:|-----------:|
| 0 NoBatch | `nobatch_demo.json` | 199,915 | 3,882,651 | 3,886,171 | 7,687,279 | 0.0200 |
| 1 AlwaysBatch | `batch_demo.json` | 665,928 | 1,305,830 | 1,291,147 | 2,582,408 | 0.0666 |
| 5 Opportunistic | `test_strat5.json` | 898,890 | 861.5 | 835.1 | 1,890.4 | 0.0899 |
| **6 Proportional** | `proportional_demo.json` | 839,980 | 331,382 | 336,033 | 662,455 | 0.0840 |
| **7 Deadline** | `deadline_demo.json` | 890,424 | 60,115 | 54,755 | 110,895 | 0.0890 |
| **8 EWMA** | `ewma_demo.json` | 898,903 | 865.5 | 811.1 | 1,879.2 | 0.0899 |
| **9 Drain-Aware** | `drain_demo.json` | 888,618 | 65,494 | 54,484 | 121,999 | 0.0889 |
| **10 Adaptive** | `adaptive_timed_demo.json` | 899,144 | 864.3 | 821.1 | 1,937.8 | 0.0899 |

**Observations:**

- **Strategy 0** is completely overwhelmed (3.9M avg, only 200K completed).
- **Strategy 1** also fails -- `max_batch_size=8` isn't large enough.
  Only 666K requests at 0.067 throughput. The waiting penalty dominates.
- **Strategies 5, 8, 10** are the clear winners (~862 us avg, ~0.090 throughput).
  Their opportunistic behavior under deep queues drives large batch sizes, maximally
  amortizing `batch_cost`.
- **Strategy 6 (Proportional)** struggles (331K avg, 0.084 throughput). The
  proportional formula with alpha=0.5 doesn't ramp up aggressively enough when the
  downstream queue is unbounded (outPressure=0). Only the input pressure signal
  drives batching, and it maxes out at `MaxSize=32`.
- **Strategies 7 and 9** are much better than NoBatch/AlwaysBatch (60K and 65K avg)
  but still lag far behind the opportunistic strategies. Their fixed timeouts
  (`max_wait=100`, `drain_wait=50`) add overhead on every batch, even when the
  queue has plenty of items.

**Winner:** Strategies 5, 8, 10 (all ~863 us, full throughput).

---

## Summary Table

| ID | Strategy | Stateful | Timed | Graduated | Best Regime |
|----|----------|:--------:|:-----:|:---------:|-------------|
| 6 | Proportional Pressure | No | No | Yes | Low-medium load with bounded downstream |
| 7 | Deadline | No | Yes | No | Predictable load where latency SLA matters |
| 8 | EWMA Adaptive | Yes | No | Yes | General purpose; adapts across load levels |
| 9 | Drain-Aware | No | Yes | No | Bursty workloads with known inter-arrival time |
| 10 | Adaptive Timed | Yes | Yes | Yes | General purpose; most adaptive, most complex |

### Key Takeaways

1. **Strategies 8 (EWMA) and 10 (Adaptive Timed) match the best existing strategy
   (5 Opportunistic) at all load levels** while adding intelligence that should shine
   in more complex scenarios (multi-stage backpressure, variable load).

2. **Timed strategies (7, 9) trade latency for simplicity.** Their fixed timeouts are
   easy to reason about but add per-batch overhead. They work best when you know your
   workload characteristics.

3. **Strategy 6 (Proportional) provides smooth graduated response** but needs a bounded
   downstream queue for the output pressure signal to be meaningful. With an unbounded
   downstream (as in these benchmarks), only input pressure drives batching.

4. **The opportunistic fallback in strategies 8 and 10 is critical.** The EWMA formula
   `ceil(batch_cost * lambda)` can underestimate the needed batch size when per-item
   cost is significant. Falling back to "take everything available" when the queue is
   deep prevents throughput collapse.

5. **AlwaysBatch (strategy 1) is a trap.** It works at medium load but fails at both
   extremes: terrible latency at low load, and if `max_batch_size` is too small for
   the load, it still saturates. The adaptive strategies avoid both failure modes.

---

## Running the Benchmarks Yourself

```bash
go build

# Low load
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/proportional_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/deadline_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/ewma_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/drain_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/adaptive_timed_demo.json

# Medium load
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/proportional_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/deadline_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/ewma_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/drain_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/adaptive_timed_demo.json

# High load
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/proportional_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/deadline_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/ewma_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/drain_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/adaptive_timed_demo.json
```

Output columns: `Count  Stolen  AVG  STDDev  50th  90th  95th  99th  Reqs/time_unit`
---

# New Batching Strategies (6-10): Design, Intuition, and Results

This document explains the five new batching strategies added to the pipeline simulator,
the problems they solve, and how they perform across different load regimes.

---

## Background: Why Batching Matters

In a pipeline stage, each batch invocation pays a fixed overhead (`batch_cost`) plus a
per-request cost (`cost_factor * value`). For a batch of size B:

```
total_cost = batch_cost + cost_factor * B * mean_service_time
per_request_cost = batch_cost/B + cost_factor * mean_service_time
```

The per-request cost decreases as B grows because the fixed `batch_cost` is amortized.
At high load this amortization is critical for throughput. At low load, waiting to fill
large batches adds latency. The challenge: picking the right batch size dynamically.

### Limitations of Strategies 0-5

| Strategy | Decision | Problem |
|----------|----------|---------|
| 0 NoBatch | Always 1 | Pays full batch_cost per request; throughput collapses under load |
| 1 AlwaysBatch | Always MaxSize | Waits for MaxSize items; terrible latency at low load |
| 2 Downstream-Full | Binary: 1 or MaxSize | No graduated response |
| 3 Threshold | Binary: 1 or MaxSize | Same; needs manual threshold tuning |
| 4 Input-Backlog | Binary: 1 or MaxSize | Same; ignores downstream state |
| 5 Opportunistic | Take what's available | Never waits; can't amortize at low load when queue is empty |

All are **stateless** (no memory), **binary** (1 or MaxSize), and have **no time
awareness** (can't set latency deadlines). The new strategies address these gaps.

---

## Test Setup

All benchmarks use a **2-stage pipeline** (`--topo=3 --mu=0.1 --duration=10000000`):

- **Stage 0 (batching stage):** `batch_cost=40`, `cost_factor=1.0`, `cost_metric=0`
- **Stage 1 (downstream):** `batch_cost=0`, `cost_factor=0.5`, `cost_metric=0`, `in_queue_cap=64`

With `mu=0.1`, the mean service time is 10 us. Stage 0's per-request cost with batch
size B is `40/B + 10`. The system needs B >= 4 to sustain lambda=0.05, and much larger
batches for lambda=0.09.

Three load levels tested:

| Regime | Lambda | Offered Load | Character |
|--------|--------|-------------|-----------|
| Low | 0.01 | ~10% | Mostly idle; latency is what matters |
| Medium | 0.05 | ~50% | Balanced; need some batching to keep up |
| High | 0.09 | ~90% | Near saturation; aggressive batching needed |

---

## Strategy 6: Proportional Pressure

### Config

```json
// cfgs/proportional_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 6, "max_batch_size": 32, "in_queue_cap": 0, "alpha": 0.5 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

Instead of a binary "batch or don't batch" decision, scale the batch size smoothly
based on how much pressure the system is under. Combine two signals:

- **Input pressure:** How full is my input queue relative to MaxSize?
- **Output pressure:** How full is the downstream queue relative to its capacity?

When both queues are nearly empty, pressure is low and the batch size is ~1 (low
latency). When queues fill up, pressure rises and the batch size grows toward MaxSize
(high throughput). The `alpha` parameter controls the weighting between the two
signals.

### How It Works

```
inPressure  = clamp(inQueueLen / MaxSize, 0, 1)
outPressure = outQueueLen / outQueueCap    (0 if unbounded)
pressure    = alpha * inPressure + (1 - alpha) * outPressure
target      = 1 + floor(pressure * (MaxSize - 1))
return      = min(target, inQueueLen, MaxSize)
```

Key property: **never waits**. It only takes items that are already in the queue.
This means it can't amortize batch_cost when the queue happens to be empty.

### When to Use

- You want a simple, smooth response to load without time-based complexity
- Both input and output queue signals are meaningful (bounded downstream queue)
- You don't need batch_cost amortization at very low load

### Prior Art

Proportional control (the P in PID) from classical control theory. The blending of
two queue signals mirrors [DCTCP](https://dl.acm.org/doi/10.1145/1851182.1851192)
(Alizadeh et al., SIGCOMM 2010), which uses ECN marking fraction as a proportional
signal to scale the congestion window.

---

## Strategy 7: Deadline Batching

### Config

```json
// cfgs/deadline_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 7, "max_batch_size": 32, "in_queue_cap": 0, "max_wait": 100.0 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

This is Nagle's algorithm applied to batching. After receiving the first request,
start a timer. Keep collecting requests until either the batch is full (MaxSize) or
the timer expires (max_wait). This bounds the worst-case latency overhead: no request
waits longer than `max_wait` microseconds for its batch to be flushed.

At high load, batches fill before the deadline fires, so the timer is irrelevant.
At low load, the timer fires and flushes a partial batch, adding at most `max_wait`
latency per batch.

### How It Works

Uses the `TimedBatchingStrategy` interface:

1. Drain any immediately available items (up to MaxSize)
2. If batch isn't full, start a timer for `max_wait` us
3. Collect arriving items via `WaitInterruptible`
4. Flush when batch reaches MaxSize OR timer expires

### When to Use

- You want a hard latency bound on batching delay
- The workload is predictable enough that a fixed `max_wait` makes sense
- Simple to reason about: one tuning parameter

### Tradeoff

The `max_wait` value is static. Set it too low and you don't batch enough. Set it too
high and low-load latency suffers. It doesn't adapt to changing conditions.

### Prior Art

**Nagle's Algorithm**, RFC 896 (1984), John Nagle. Also appears as interrupt coalescing
in OS/NIC design (Linux NAPI, `ethtool --coalesce`) and as `linger.ms` in Apache
Kafka's producer.

---

## Strategy 8: EWMA Adaptive

### Config

```json
// cfgs/ewma_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 8, "max_batch_size": 64, "in_queue_cap": 0, "alpha": 0.1 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

Track the arrival rate using an Exponentially Weighted Moving Average (EWMA) and
compute the batch size that amortizes `batch_cost` optimally:

```
target = ceil(batch_cost * lambda_est)
```

This is the batch size where the amortized fixed overhead per request approximately
equals the inter-arrival time. At low load (small lambda), target is small (good
latency). At high load (large lambda), target grows (good throughput).

When the input queue is deeper than the EWMA target, the strategy switches to
**opportunistic mode** — taking everything available up to MaxSize. This prevents
throughput collapse when the EWMA formula underestimates the needed batch size (which
happens when per-item cost is significant relative to batch_cost).

### How It Works

1. On each `BatchSize()` call, compute elapsed time since the last call
2. Divide by the previous batch size to estimate per-item inter-arrival time
3. Update the EWMA: `ewmaInterArrival = alpha * sample + (1-alpha) * ewmaInterArrival`
4. Compute target: `ceil(batch_cost / ewmaInterArrival)`
5. If `inQueueLen > target`: be opportunistic (take all available, up to MaxSize)
6. Otherwise: return `min(target, inQueueLen)`

**Never waits** for items that haven't arrived yet. The `alpha` parameter controls
how quickly the EWMA adapts (higher = more responsive to recent changes, noisier;
lower = smoother, slower to adapt).

### When to Use

- The workload varies over time and you want automatic adaptation
- You don't want to tune a static threshold or deadline
- You care about both low-load latency and high-load throughput

### Tradeoff

- Cold-start: the first few batches have no arrival rate estimate
- The EWMA tracks a smoothed average; it can lag behind sudden load spikes
- `alpha` is still a tuning parameter (though less sensitive than `max_wait`)

### Prior Art

EWMA for forecasting: Holt (1957), Brown (1956). The break-even formula
`target = ceil(batch_cost * lambda)` derives from M/G/1 queue analysis — the same
logic underlies database **group commit** literature (DeWitt et al.) and I/O elevator
scheduling from the 1990s.

---

## Strategy 9: Drain-Aware Batching

### Config

```json
// cfgs/drain_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 9, "max_batch_size": 32, "in_queue_cap": 0, "drain_wait": 50.0 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

The "last batch" problem: with AlwaysBatch, the final items in a burst can wait
forever for more items that never come. Drain-Aware solves this by setting a short
timeout (`drain_wait`). If no new items arrive within the timeout, the pipeline is
"draining" — flush the partial batch immediately.

Set `drain_wait` to approximately one expected inter-arrival time (`1/lambda`). During
active bursts, items arrive within `drain_wait` and batches fill naturally. When a
burst ends, the timeout fires and flushes the leftover items promptly.

### How It Works

Uses the `TimedBatchingStrategy` interface, identical mechanism to Strategy 7 but with
a different conceptual use:

1. Drain immediately available items
2. If batch isn't full, wait `drain_wait` us for more items
3. Flush when batch reaches MaxSize OR timeout fires

The difference from Strategy 7 is the intent: `max_wait` is a latency SLA (set
based on latency requirements), while `drain_wait` is an arrival-rate probe (set
based on expected inter-arrival time).

### When to Use

- Bursty workloads where you want to batch within bursts but flush quickly between them
- You know the approximate arrival rate and can set `drain_wait` accordingly
- You want to prevent the "last batch waiting forever" problem

### Tradeoff

- Static `drain_wait` doesn't adapt to changing arrival rates
- Ignores downstream state entirely
- Every batch at low load pays the `drain_wait` penalty

### Prior Art

**Idle flush / drain timeout** is standard practice in stream processing: Apache Flink's
`setBufferTimeout`, Kafka Streams' flush-on-idle behavior, and Linux pipe buffering
semantics.

---

## Strategy 10: Adaptive Timed (EWMA + Deadline + Downstream Pressure)

### Config

```json
// cfgs/adaptive_timed_demo.json
{
  "stages": [
    { "batch_cost": 40.0, "cost_factor": 1.0, "cost_metric": 0,
      "strategy": 10, "max_batch_size": 64, "in_queue_cap": 0, "alpha": 0.1, "ds_weight": 0.5 },
    { "batch_cost": 0.0,  "cost_factor": 0.5, "cost_metric": 0,
      "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 64 }
  ]
}
```

### Intuition

Combine the best ideas from strategies 6, 7, and 8 into one:

- **EWMA** (from strategy 8): track arrival rate, compute base target
- **Downstream pressure** (from strategy 6): boost the target when the next stage is congested
- **Timed waiting** (from strategy 7): wait for items to accumulate up to the target
- **Opportunistic fallback**: when queue is deeper than the target, take everything

This is the "kitchen sink" strategy. It adapts to load changes (EWMA), responds to
backpressure (downstream weight), waits intelligently (adaptive deadline), and handles
congestion gracefully (opportunistic mode).

### How It Works

1. Update EWMA inter-arrival estimate (same as Strategy 8, normalized by previous batch size)
2. Compute base target: `ceil(batch_cost * lambda_est)`
3. Apply downstream pressure boost: `target = base * (1 + ds_weight * outQueueLen/outQueueCap)`
4. If `inQueueLen > target`: be opportunistic (take all available, up to MaxSize)
5. Otherwise: drain available items, then wait `ewmaInterArrival * (target - inQueueLen)` us for more
6. Flush when batch reaches target OR timer expires

The wait budget is **adaptive**: it's the estimated time for the remaining needed items
to arrive, based on the EWMA arrival rate. At high load this is near-zero (items arrive
fast). At low load it's a reasonable wait that doesn't overshoot.

### When to Use

- You want the most adaptive strategy and are OK with more tuning parameters
- The downstream queue has bounded capacity (so `ds_weight` has meaning)
- You need consistently good performance across a wide range of load levels

### Tradeoff

- Three tuning parameters: `alpha`, `ds_weight`, and implicit via `batch_cost`
- More complex to reason about than single-mechanism strategies
- EWMA cold-start applies here too

### Prior Art

A synthesis with no single source. Closest published work: adaptive batching with
deadline + load signal in FaRM (Dragojević et al., SOSP 2015); the general
batching-vs-latency tradeoff is surveyed in Barroso & Hölzle,
"The Datacenter as a Computer".

---

## Benchmark Results

### Common Parameters

```
--topo=3  --mu=0.1  --duration=10000000
```

All configs use a 2-stage pipeline. Stage 0 has `batch_cost=40, cost_factor=1.0`.
Stage 1 has `batch_cost=0, cost_factor=0.5, in_queue_cap=64`.

With `mu=0.1`, mean service time = 10 us. Single-request cost at stage 0 = 40 + 10 = 50 us,
giving a max single-item throughput of 0.020 reqs/us. Batching is necessary to sustain
lambda > 0.02.

### Low Load: lambda=0.01

```
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/<config>.json
```

| Strategy | Config | Count | AVG (us) | p50 (us) | p99 (us) | Throughput |
|----------|--------|------:|---------:|---------:|---------:|-----------:|
| 0 NoBatch | `nobatch_demo.json` | 99,787 | 81.0 | 67.4 | 238.1 | 0.0100 |
| 1 AlwaysBatch | `batch_demo.json` | 100,008 | 493.1 | 443.5 | 1,326.8 | 0.0100 |
| 5 Opportunistic | `test_strat5.json` | 99,800 | 70.4 | 63.3 | 153.2 | 0.0100 |
| **6 Proportional** | `proportional_demo.json` | 99,742 | 70.8 | 63.4 | 157.6 | 0.0100 |
| **7 Deadline** | `deadline_demo.json` | 100,455 | 163.4 | 161.5 | 282.5 | 0.0100 |
| **8 EWMA** | `ewma_demo.json` | 99,915 | 70.3 | 63.5 | 154.5 | 0.0100 |
| **9 Drain-Aware** | `drain_demo.json` | 100,010 | 121.0 | 114.6 | 218.5 | 0.0100 |
| **10 Adaptive** | `adaptive_timed_demo.json` | 99,700 | 70.5 | 63.1 | 153.8 | 0.0100 |

**Observations:**

- All strategies sustain the offered load (all ~100K requests completed).
- **Strategies 5, 6, 8, 10** have the lowest latency (~70 us avg) because they never wait
  when the queue is nearly empty.
- **Strategy 0 (NoBatch)** is slightly worse (81 us) because it pays the full batch_cost=40
  per request with no amortization.
- **Strategy 7 (Deadline)** adds ~100 us (its `max_wait` value) to every batch at low load.
  The p50 of 161.5 us shows most batches fire at the deadline with only 1-2 items.
- **Strategy 9 (Drain-Aware)** adds ~50 us (its `drain_wait` value) per batch.
- **Strategy 1 (AlwaysBatch)** is the worst at 493 us avg — it waits for 8 items
  that arrive slowly at lambda=0.01 (one every ~100 us on average).

**Winner at low load:** Strategies 5, 6, 8, 10 (all ~70 us; never-wait strategies dominate).

---

### Medium Load: lambda=0.05

```
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/<config>.json
```

| Strategy | Config | Count | AVG (us) | p50 (us) | p99 (us) | Throughput |
|----------|--------|------:|---------:|---------:|---------:|-----------:|
| 0 NoBatch | `nobatch_demo.json` | 199,988 | 2,991,725 | 2,991,888 | 5,930,038 | 0.0200 |
| 1 AlwaysBatch | `batch_demo.json` | 499,921 | 231.7 | 226.2 | 414.0 | 0.0500 |
| 5 Opportunistic | `test_strat5.json` | 498,926 | 159.0 | 149.2 | 352.3 | 0.0499 |
| **6 Proportional** | `proportional_demo.json` | 499,506 | 180.9 | 172.8 | 376.4 | 0.0500 |
| **7 Deadline** | `deadline_demo.json` | 499,433 | 383.2 | 374.7 | 699.1 | 0.0499 |
| **8 EWMA** | `ewma_demo.json` | 499,350 | 159.6 | 149.6 | 352.5 | 0.0499 |
| **9 Drain-Aware** | `drain_demo.json` | 498,541 | 271.8 | 262.3 | 535.1 | 0.0499 |
| **10 Adaptive** | `adaptive_timed_demo.json` | 498,274 | 159.3 | 149.3 | 351.5 | 0.0498 |

**Observations:**

- **Strategy 0 (NoBatch) catastrophically fails.** Only 200K of ~500K requests
  completed. Avg latency is 3 million us. The system cannot sustain lambda=0.05
  without batching (max single-item throughput = 1/50 = 0.020).
- **Strategies 5, 8, 10** lead with ~159 us avg. Their opportunistic behavior
  naturally takes larger batches as the queue builds up under load.
- **Strategy 6 (Proportional)** is slightly worse at 181 us. Its graduated response
  sometimes under-batches compared to pure opportunistic when alpha=0.5 blends in
  a low downstream signal.
- **Strategy 7 (Deadline)** at 383 us. The `max_wait=100` adds overhead even when items
  are available, because the timer starts after the first item.
- **Strategy 9 (Drain-Aware)** at 272 us. The `drain_wait=50` penalty is visible.
- **Strategy 1 (AlwaysBatch)** works (232 us) because at lambda=0.05 the 8-item
  batches fill in reasonable time.

**Winner at medium load:** Strategies 5, 8, 10 (all ~159 us).

---

### High Load: lambda=0.09

```
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/<config>.json
```

| Strategy | Config | Count | AVG (us) | p50 (us) | p99 (us) | Throughput |
|----------|--------|------:|---------:|---------:|---------:|-----------:|
| 0 NoBatch | `nobatch_demo.json` | 199,915 | 3,882,651 | 3,886,171 | 7,687,279 | 0.0200 |
| 1 AlwaysBatch | `batch_demo.json` | 665,928 | 1,305,830 | 1,291,147 | 2,582,408 | 0.0666 |
| 5 Opportunistic | `test_strat5.json` | 898,890 | 861.5 | 835.1 | 1,890.4 | 0.0899 |
| **6 Proportional** | `proportional_demo.json` | 839,980 | 331,382 | 336,033 | 662,455 | 0.0840 |
| **7 Deadline** | `deadline_demo.json` | 890,424 | 60,115 | 54,755 | 110,895 | 0.0890 |
| **8 EWMA** | `ewma_demo.json` | 898,903 | 865.5 | 811.1 | 1,879.2 | 0.0899 |
| **9 Drain-Aware** | `drain_demo.json` | 888,618 | 65,494 | 54,484 | 121,999 | 0.0889 |
| **10 Adaptive** | `adaptive_timed_demo.json` | 899,144 | 864.3 | 821.1 | 1,937.8 | 0.0899 |

**Observations:**

- **Strategy 0** is completely overwhelmed (3.9M avg, only 200K completed).
- **Strategy 1** also fails — `max_batch_size=8` isn't large enough.
  Only 666K requests at 0.067 throughput. The waiting penalty dominates.
- **Strategies 5, 8, 10** are the clear winners (~862 us avg, ~0.090 throughput).
  Their opportunistic behavior under deep queues drives large batch sizes, maximally
  amortizing `batch_cost`.
- **Strategy 6 (Proportional)** struggles (331K us avg, 0.084 throughput). The
  proportional formula with alpha=0.5 doesn't ramp up aggressively enough when the
  downstream queue is unbounded (outPressure=0). Only the input pressure signal
  drives batching, and it maxes out at `MaxSize=32`.
- **Strategies 7 and 9** are much better than NoBatch/AlwaysBatch (60K and 65K us avg)
  but still lag far behind the opportunistic strategies. Their fixed timeouts
  (`max_wait=100`, `drain_wait=50`) add overhead on every batch, even when the
  queue has plenty of items.

**Winner at high load:** Strategies 5, 8, 10 (all ~863 us, full throughput).

---

## Summary Table

| ID | Strategy | Stateful | Timed | Graduated | Best Regime |
|----|----------|:--------:|:-----:|:---------:|-------------|
| 6 | Proportional Pressure | No | No | Yes | Low-medium load with bounded downstream |
| 7 | Deadline | No | Yes | No | Predictable load where latency SLA matters |
| 8 | EWMA Adaptive | Yes | No | Yes | General purpose; adapts across load levels |
| 9 | Drain-Aware | No | Yes | No | Bursty workloads with known inter-arrival time |
| 10 | Adaptive Timed | Yes | Yes | Yes | General purpose; most adaptive, most complex |

### Key Takeaways

1. **Strategies 8 (EWMA) and 10 (Adaptive Timed) match the best existing strategy
   (5 Opportunistic) at all load levels** while adding intelligence that should shine
   in more complex scenarios (multi-stage backpressure, variable load).

2. **Timed strategies (7, 9) trade latency for simplicity.** Their fixed timeouts are
   easy to reason about but add per-batch overhead. They work best when you know your
   workload characteristics.

3. **Strategy 6 (Proportional) provides smooth graduated response** but needs a bounded
   downstream queue for the output pressure signal to be meaningful. With an unbounded
   downstream (as in these benchmarks), only input pressure drives batching.

4. **The opportunistic fallback in strategies 8 and 10 is critical.** The EWMA formula
   `ceil(batch_cost * lambda)` can underestimate the needed batch size when per-item
   cost is significant. Falling back to "take everything available" when the queue is
   deep prevents throughput collapse.

5. **AlwaysBatch (strategy 1) is a trap.** It works at medium load but fails at both
   extremes: terrible latency at low load, and if `max_batch_size` is too small for
   the load, it still saturates. The adaptive strategies avoid both failure modes.

---

## Running the Benchmarks Yourself

```bash
go build

# Low load
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/proportional_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/deadline_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/ewma_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/drain_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.01 --config=cfgs/adaptive_timed_demo.json

# Medium load
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/proportional_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/deadline_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/ewma_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/drain_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=cfgs/adaptive_timed_demo.json

# High load
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/proportional_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/deadline_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/ewma_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/drain_demo.json
./schedsim --topo=3 --mu=0.1 --lambda=0.09 --config=cfgs/adaptive_timed_demo.json
```

Output columns: `Count  Stolen  AVG  STDDev  50th  90th  95th  99th  Reqs/time_unit`
