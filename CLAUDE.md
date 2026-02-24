# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build and Run

```bash
go build
./schedsim [OPTIONS]
```

Key flags:
- `--topo`: 0=single queue, 1=multi queue, 2=bounded queue, 3=pipeline
- `--mu`: service rate per core [reqs/μs]
- `--lambda`: arrival rate [reqs/μs]
- `--genType`: 0=MM, 1=MD, 2=MB[90-10], 3=MB[99.9-0.1]
- `--procType`: 0=FIFO multi-core (core count set in `topologies/common.go`), 1=processor sharing
- `--buffersize`: bounded buffer size (topo 2)
- `--duration`: simulation end time (default 10,000,000)

Pipeline topology flags (topo=3):
- `--config`: path to JSON config file describing per-stage parameters
- `--sizeMu`: size distribution rate in bytes⁻¹ (1/sizeMu = mean bytes; 0 = no size sampling)
- `--sizeGenType`: size distribution shape (0=exp, 1=det, 2=bimodal 90-10, 3=bimodal 99.9-0.1)

JSON config format (see `sample.json`):
```json
{
  "stages": [
    { "batch_cost": 2.0, "cost_factor": 1.0, "strategy": 0, "max_batch_size": 1,  "in_queue_cap": 0,  "cost_metric": 0 },
    { "batch_cost": 2.0, "cost_factor": 1.0, "strategy": 1, "max_batch_size": 32, "in_queue_cap": 64, "cost_metric": 0 }
  ]
}
```

Stage fields:
- `strategy`: batching strategy ID:
  - 0=no batch, 1=always batch, 2=batch-if-downstream-full, 3=threshold, 4=input-backlog, 5=opportunistic
  - 6=proportional pressure, 7=deadline, 8=EWMA adaptive, 9=drain-aware, 10=adaptive timed
- `max_batch_size`: target batch size for strategies 1-2, 4-10
- `in_queue_cap`: bounded input queue capacity (0 = unbounded); first stage is always unbounded
- `batch_cost`: fixed overhead per batch invocation (also used by strategies 8, 10 to compute EWMA target)
- `cost_factor`: per-request cost multiplier (`req_factor` renamed). Unit depends on `cost_metric`:
  - `cost_metric=0` (default): dimensionless μs/μs — slowdown multiplier on service time
  - `cost_metric=1`: μs/byte — inverse-bandwidth coefficient (e.g. `0.001` ≈ 1 GB/s)
- `cost_metric`: 0=service_time (default), 1=size in bytes
- `alpha`: EWMA smoothing factor or pressure weight (strategies 6, 8, 10; default 0)
- `max_wait`: maximum wait deadline in μs (strategy 7)
- `drain_wait`: drain timeout in μs (strategy 9)
- `ds_weight`: downstream pressure weight (strategy 10)

Example: `./schedsim --topo=0 --mu=0.1 --lambda=0.005 --genType=2 --procType=0`

Pipeline example:
```bash
./schedsim --topo=3 --mu=0.1 --lambda=0.05 --config=sample.json
```

To sweep across arrival rates: add `schedsim` to `$PATH`, then run `./scripts/run_new.py "single_queue"` or `python3 ./scripts/run_many.py run --topo=0 --mu=0.1 --gen_type=1 --proc_type=0 --num_cores=10`.

## Architecture

This is a **discrete-event simulator** for queueing/scheduling research, built around a coroutine-based actor model.

### `engine/` — Simulation kernel

- **`model.go`**: Central simulation loop. Maintains a min-heap priority queue of timer events and two maps of blocked actors: `blockedInQueues` (waiting to read) and `blockedOnFull` (waiting to write to a full queue). Advances simulated time by firing the next timer event; also unblocks actors waiting on queues when items are available or space opens up. Actors communicate with the model via a shared `eventChan` channel. Defines `BoundedQueueInterface` (used for type assertions to check capacity without circular imports).
- **`actor.go`**: `Actor` struct embedded in all simulation elements. Provides:
  - `Wait(d)` — suspend for duration
  - `ReadInQueue()` — block until item available
  - `WaitInterruptible(d)` — block until timeout OR incoming item
  - `InQueueN(n)` — block until inQueue[0] has more than n items (peek, no dequeue)
  - `WriteOutQueueBlocking(req)` — enqueue to outQueue[0], blocking if it is a full `BoundedQueue`
  - `ReadInQueueOrWaitForSpace(inIdx, outIdx)` — block until EITHER inQueue has an item (returns `true, req`) OR outQueue gains space (returns `false, nil`); used for opportunistic batch accumulation
  - `GetOutQueueCap(idx)` — returns `BoundedQueue.Cap()` or 0 if unbounded
  - Multi-queue variants for work-stealing scenarios
- **`pq.go`**: Priority queue implementation (min-heap) for timer events.

The key abstraction: actors send an event to the model and then block on their `wakeUpCh`. The model wakes them up at the right simulation time or when queue state changes. Three event types beyond timers: `blockEvent` (wait for read), `writeBlockEvent` (wait for write space), `dualBlockEvent` (wait for read OR write space — registered in both maps simultaneously).

### `blocks/` — Reusable simulation components

- **`basic_generators.go`** / **`adv_generators.go`**: Request generators. Types follow Kendall's notation: `MMRandGenerator` (Poisson arrivals, exponential service), `MDRandGenerator` (Poisson arrivals, deterministic service), `MBRandGenerator` (bimodal service), etc. `Rand` variants distribute requests randomly across output queues; non-`Rand` variants use round-robin.
- **`distributions.go`**: `randDist` interface with implementations: exponential, deterministic, lognormal, bimodal.
- **`processor.go`**: Processor types:
  - `RTCProcessor` — run-to-completion FIFO
  - `TSProcessor` — time-sharing with quanta
  - `PSProcessor` — processor sharing (true concurrency)
  - `BoundedProcessor` — drops requests when output queue full
  - `PipelineProcessor` — configurable batching strategy; cost = `batchCost + costFactor × Σ(value)` where value is `serviceTime` (`cost_metric=0`) or `size` in bytes (`cost_metric=1`); writes downstream with backpressure via `WriteOutQueueBlocking`
- **`batching_strategy.go`**: `BatchingStrategy`, `EarlyFlushable`, and `TimedBatchingStrategy` interfaces, plus implementations:
  - `NoBatchStrategy` (0) — always batch size 1
  - `AlwaysBatchStrategy` (1) — always waits for MaxSize items
  - `BatchIfDownstreamFullStrategy` (2) — batches when downstream queue is at capacity; implements `EarlyFlushable`
  - `BatchIfDownstreamThresholdStrategy` (3) — batches when downstream queue depth reaches threshold; implements `EarlyFlushable`
  - `BatchIfInQueueBacklogStrategy` (4) — batches when input queue depth reaches threshold
  - `OpportunisticBatchStrategy` (5) — batches whatever is currently available, up to MaxSize
  - `ProportionalPressureStrategy` (6) — scales batch size proportionally to combined input+output pressure
  - `DeadlineBatchStrategy` (7) — waits up to a fixed deadline for items (Nagle's algorithm); implements `TimedBatchingStrategy`
  - `EWMAAdaptiveStrategy` (8) — tracks arrival rate via EWMA, computes optimal batch size; stateful
  - `DrainAwareBatchStrategy` (9) — waits a short drain timeout, flushes if no arrivals; implements `TimedBatchingStrategy`
  - `AdaptiveTimedStrategy` (10) — combines EWMA, timed waiting, and downstream pressure; stateful, implements `TimedBatchingStrategy`
- **`queue.go`**: `Queue` (unbounded FIFO) and `BoundedQueue` (fixed-capacity FIFO with `IsFull()` and `Cap()`), both implementing `QueueInterface`.
- **`request.go`**: `Request` base struct plus variants (`StealableReq`, `MonitorReq`, `ColoredReq`) and `ReqCreator` interface.
- **`req_terminal.go`**: Statistics collectors implementing `RequestDrain`: `AllKeeper` (stores all latencies, prints count/avg/stddev/percentiles), `BookKeeper` (histogram-based), `MonitorKeeper` (tracks queue depths).

### `topologies/` — Wired simulation configurations

Each topology function: initializes the model, creates stats/generators/queues/processors, wires them together with `AddInQueue`/`AddOutQueue`, registers actors, then calls `engine.Run(duration)`.

- `common.go`: `cores` constant — change this to adjust multi-core topology parallelism.
- `single_queue.go`: One shared queue, multiple `RTCProcessor` or one `PSProcessor`.
- `multi_queue.go`: One queue per core, work-stealing or random dispatch.
- `bounded_server.go`: Two-stage pipeline with a bounded drop queue.
- `pipeline.go`: N-stage pipeline driven by a JSON config file (`LoadPipelineConfig`). Topology: `Generator → Q[0] → P[0] → Q[1] → P[1] → … → P[n-1] → AllKeeper`. Q[0] is always unbounded; subsequent queues are bounded when `in_queue_cap > 0`. Each stage uses a `PipelineProcessor` with a per-stage `BatchingStrategy`. `StageConfig` and `PipelineConfig` structs define the config schema. Demonstrates backpressure-driven opportunistic batching.

### Adding a new topology

1. Create `topologies/my_topo.go` following existing topology functions.
2. Add a `case` in `main.go`.
3. The `cores` constant in `topologies/common.go` is shared across topologies — factor it out if per-topology core counts are needed.

### Adding a new batching strategy

1. Add a struct implementing `BatchingStrategy` (and optionally `EarlyFlushable` or `TimedBatchingStrategy`) in `blocks/batching_strategy.go`.
2. Add a `case` in the `makeStrategy` switch in `topologies/pipeline.go`.
3. For `TimedBatchingStrategy`: no processor changes needed — `PipelineProcessor.Run()` already handles the timed accumulation loop.
4. For stateful strategies: return a pointer from `makeStrategy`.
