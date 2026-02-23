package topologies

import (
	"fmt"

	"github.com/epfl-dcsl/schedsim/blocks"
	"github.com/epfl-dcsl/schedsim/engine"
)

// Pipeline simulates a 3-stage processing pipeline:
//
//	Generator → Q1 → P1 → Q2(bounded) → P2 → Q3(bounded) → P3 → AllKeeper
//
// Each stage uses PipelineProcessor with the given strategy and costs.
// Q1 is unbounded (generator never blocks); Q2 and Q3 are bounded by queueCap.
func Pipeline(lambda, mu, duration float64, genType int,
	s1, s2, s3 blocks.BatchingStrategy,
	batchCost, reqFactor float64,
	queueCap int) {

	engine.InitSim()

	stats := &blocks.AllKeeper{}
	stats.SetName("Pipeline E2E Stats")
	engine.InitStats(stats)

	// Add generator
	var g blocks.Generator
	if genType == 0 {
		g = blocks.NewMMRandGenerator(lambda, mu)
	} else if genType == 1 {
		g = blocks.NewMDRandGenerator(lambda, 1/mu)
	} else if genType == 2 {
		g = blocks.NewMBRandGenerator(lambda, 1, 10*(1/mu-0.9), 0.9)
	} else if genType == 3 {
		g = blocks.NewMBRandGenerator(lambda, 1, 1000*(1/mu-0.999), 0.999)
	}
	g.SetCreator(&blocks.SimpleReqCreator{})

	// Queues.
	q1 := blocks.NewQueue()
	q2 := blocks.NewBoundedQueue(queueCap)
	q3 := blocks.NewBoundedQueue(queueCap)

	// Stage 1: reads from Q1, writes to Q2.
	p1 := blocks.NewPipelineProcessor(batchCost, reqFactor, s1)
	p1.AddInQueue(q1)
	p1.AddOutQueue(q2)
	engine.RegisterActor(p1)

	// Stage 2: reads from Q2, writes to Q3.
	p2 := blocks.NewPipelineProcessor(batchCost, reqFactor, s2)
	p2.AddInQueue(q2)
	p2.AddOutQueue(q3)
	engine.RegisterActor(p2)

	// Stage 3: reads from Q3, terminates to stats (no outQueue).
	p3 := blocks.NewPipelineProcessor(batchCost, reqFactor, s3)
	p3.AddInQueue(q3)
	p3.SetReqDrain(stats)
	engine.RegisterActor(p3)

	// Wire the generator.
	g.AddOutQueue(q1)
	engine.RegisterActor(g)

	fmt.Printf("Pipeline: lambda=%v mu=%v batchCost=%v reqFactor=%v queueCap=%v\n",
		lambda, mu, batchCost, reqFactor, queueCap)
	engine.Run(duration)
}
