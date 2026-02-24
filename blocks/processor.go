package blocks

import (
	"container/list"

	"github.com/epfl-dcsl/schedsim/engine"
)

// Processor Interface describes the main processor functionality used
// in describing a topology
type Processor interface {
	engine.ActorInterface
	SetReqDrain(rd RequestDrain) // We might want to specify different drains for different processors or use the same drain for all
	SetCtxCost(cost float64)
}

// generic processor: All processors should have it as an embedded field
type genericProcessor struct {
	engine.Actor
	reqDrain RequestDrain
	ctxCost  float64
}

func (p *genericProcessor) SetReqDrain(rd RequestDrain) {
	p.reqDrain = rd
}

func (p *genericProcessor) SetCtxCost(cost float64) {
	p.ctxCost = cost
}

// RTCProcessor is a run to completion processor
type RTCProcessor struct {
	genericProcessor
	scale float64
}

// Run is the main processor loop
func (p *RTCProcessor) Run() {
	for {
		req := p.ReadInQueue()
		p.Wait(req.GetServiceTime() + p.ctxCost)
		if monitorReq, ok := req.(*MonitorReq); ok {
			monitorReq.finalLength = p.GetInQueueLen(0)
		}
		p.reqDrain.TerminateReq(req)
	}
}

// TSProcessor is a time sharing processor
type TSProcessor struct {
	genericProcessor
	quantum float64
}

// NewTSProcessor returns a new *TSProcessor
func NewTSProcessor(quantum float64) *TSProcessor {
	return &TSProcessor{quantum: quantum}
}

// Run is the main processor loop
func (p *TSProcessor) Run() {
	for {
		req := p.ReadInQueue()

		if req.GetServiceTime() <= p.quantum {
			p.Wait(req.GetServiceTime() + p.ctxCost)
			p.reqDrain.TerminateReq(req)
		} else {
			p.Wait(p.quantum + p.ctxCost)
			req.SubServiceTime(p.quantum)
			p.WriteInQueue(req)
		}
	}
}

// PSProcessor is a processor sharing processor
type PSProcessor struct {
	genericProcessor
	workerCount int
	count       int // how many concurrent requests
	reqList     *list.List
	curr        *list.Element
	prevTime    float64
}

// NewPSProcessor returns a new *PSProcessor
func NewPSProcessor() *PSProcessor {
	return &PSProcessor{workerCount: 1, reqList: list.New()}
}

// SetWorkerCount sets the number of workers in a processor sharing processor
func (p *PSProcessor) SetWorkerCount(count int) {
	p.workerCount = count
}

func (p *PSProcessor) getMinService() *list.Element {
	minS := p.reqList.Front().Value.(*Request).ServiceTime
	minI := p.reqList.Front()
	for e := p.reqList.Front(); e != nil; e = e.Next() {
		val := e.Value.(*Request).ServiceTime
		if val < minS {
			minS = val
			minI = e
		}
	}
	return minI
}

func (p *PSProcessor) getFactor() float64 {
	if p.workerCount > p.count {
		return 1.0
	}
	return float64(p.workerCount) / float64(p.count)
}

func (p *PSProcessor) updateServiceTimes() {
	currTime := engine.GetTime()
	diff := (currTime - p.prevTime) * p.getFactor()
	p.prevTime = currTime
	for e := p.reqList.Front(); e != nil; e = e.Next() {
		req := e.Value.(engine.ReqInterface)
		req.SubServiceTime(diff)
	}
}

// Run is the main processor loop
func (p *PSProcessor) Run() {
	var d float64
	d = -1
	for {
		intr, newReq := p.WaitInterruptible(d)
		//update times
		p.updateServiceTimes()
		if intr {
			req := p.curr.Value.(engine.ReqInterface)
			p.reqDrain.TerminateReq(req)
			p.reqList.Remove(p.curr)
			p.count--
		} else {
			p.count++
			p.reqList.PushBack(newReq)
		}
		if p.count > 0 {
			p.curr = p.getMinService()
			d = p.curr.Value.(engine.ReqInterface).GetServiceTime() / p.getFactor()
		} else {
			d = -1
		}
	}
}

type BoundedProcessor struct {
	genericProcessor
	bufSize int
}

func NewBoundedProcessor(bufSize int) *BoundedProcessor {
	return &BoundedProcessor{bufSize: bufSize}
}

// Run is the main processor loop
func (p *BoundedProcessor) Run() {
	var factor float64
	for {
		req := p.ReadInQueue()

		if colorReq, ok := req.(*ColoredReq); ok {
			if colorReq.color == 1 {
				factor = 2
			} else {
				factor = 1
			}
		}
		p.Wait(factor * req.GetServiceTime())
		len := p.GetOutQueueLen(0)
		if len < p.bufSize {
			p.WriteOutQueue(req)
		} else {
			p.reqDrain.TerminateReq(req)
		}
	}
}

type BoundedProcessor2 struct {
	genericProcessor
}

// Run is the main processor loop
func (p *BoundedProcessor2) Run() {
	var factor float64
	for {
		req := p.ReadInQueue()

		if colorReq, ok := req.(*ColoredReq); ok {
			if colorReq.color == 0 {
				factor = 2
			} else {
				factor = 1
			}
		}
		p.Wait(factor * req.GetServiceTime())
		p.reqDrain.TerminateReq(req)
	}
}

// PipelineProcessor is a pipeline stage processor that supports configurable
// batching strategies. Each batch pays a fixed ctxCost (batch_cost) plus
// costFactor × Σ(values), where the value per request depends on costMetric:
//
//	costMetric=0: value = serviceTime (dimensionless μs/μs slowdown multiplier)
//	costMetric=1: value = size in bytes (μs/byte inverse-bandwidth coefficient)
type PipelineProcessor struct {
	genericProcessor
	costFactor float64
	strategy   BatchingStrategy
	costMetric int // 0=service_time (default), 1=size (bytes)
}

// NewPipelineProcessor creates a PipelineProcessor with the given costs and strategy.
func NewPipelineProcessor(batchCost, costFactor float64, strategy BatchingStrategy, costMetric int) *PipelineProcessor {
	p := &PipelineProcessor{costFactor: costFactor, strategy: strategy, costMetric: costMetric}
	p.ctxCost = batchCost
	return p
}

// Run is the main processor loop.
func (p *PipelineProcessor) Run() {
	ef, isEarlyFlushable := p.strategy.(EarlyFlushable)
	ts, isTimed := p.strategy.(TimedBatchingStrategy)

	for {
		// Step 1: wait until at least 1 item is available (peek, no dequeue).
		p.InQueueN(0)

		// Step 2: decide batch size based on current queue lengths.
		inLen := p.GetInQueueLen(0)
		var outLen, outCap int
		if p.GetOutQueueCount() > 0 {
			outLen = p.GetOutQueueLen(0)
			outCap = p.GetOutQueueCap(0)
		}
		n := p.strategy.BatchSize(inLen, outLen, outCap)

		// Step 3: collect the batch.
		var batch []engine.ReqInterface

		if isTimed {
			// Timed accumulation: eagerly drain available items (free — no
			// waiting), then use a timer to wait for any remaining.
			for p.GetInQueueLen(0) > 0 && len(batch) < n {
				batch = append(batch, p.ReadInQueue())
			}
			if len(batch) == 0 {
				batch = append(batch, p.ReadInQueue())
			}
			if !ts.ShouldFlushOnItem(len(batch), p.GetInQueueLen(0), outLen, outCap) {
				batchStart := engine.GetTime()
				deadline := ts.MaxWaitDuration(p.GetInQueueLen(0), outLen, outCap)

				for !ts.ShouldFlushOnItem(len(batch), p.GetInQueueLen(0), outLen, outCap) {
					remaining := deadline - (engine.GetTime() - batchStart)
					if remaining <= 0 {
						break
					}
					timedOut, req := p.WaitInterruptible(remaining)
					if timedOut {
						break
					}
					if req != nil {
						batch = append(batch, req)
					}
					// (false, nil) = spurious wakeup — loop retries
				}
			}
		} else if isEarlyFlushable {
			for {
				gotItem, req := p.ReadInQueueOrWaitForSpace(0, 0)
				if gotItem {
					batch = append(batch, req)
					if len(batch) == n {
						break
					}
				} else {
					// Space appeared downstream; flush if there's room for the full batch.
					if ef.ShouldFlushEarly(len(batch), p.GetOutQueueLen(0), p.GetOutQueueCap(0)) {
						break
					}
				}
			}
		} else {
			// Wait until n items are available, then dequeue all at once.
			p.InQueueN(n - 1)
			for i := 0; i < n; i++ {
				batch = append(batch, p.ReadInQueue())
			}
		}

		// Step 4: compute processing cost.
		cost := p.ctxCost
		for _, r := range batch {
			var v float64
			if p.costMetric == 1 {
				v = r.GetSize()
			} else {
				v = r.GetServiceTime()
			}
			cost += p.costFactor * v
		}

		// Step 5: simulate processing time.
		p.Wait(cost)

		// Step 6: forward each item downstream or terminate.
		for _, r := range batch {
			if p.GetOutQueueCount() > 0 {
				p.WriteOutQueueBlocking(r)
			} else {
				p.reqDrain.TerminateReq(r)
			}
		}
	}
}
