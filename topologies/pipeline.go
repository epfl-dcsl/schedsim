package topologies

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/epfl-dcsl/schedsim/blocks"
	"github.com/epfl-dcsl/schedsim/engine"
)

// StageConfig holds per-stage configuration for the pipeline topology.
type StageConfig struct {
	BatchCost    float64 `json:"batch_cost"`
	ReqFactor    float64 `json:"req_factor"`
	Strategy     int     `json:"strategy"`
	MaxBatchSize int     `json:"max_batch_size"`
	InQueueCap   int     `json:"in_queue_cap"`
}

// PipelineConfig holds the full config loaded from a JSON file.
type PipelineConfig struct {
	Stages []StageConfig `json:"stages"`
}

// LoadPipelineConfig reads and parses a JSON config file.
func LoadPipelineConfig(path string) (PipelineConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return PipelineConfig{}, fmt.Errorf("LoadPipelineConfig: %w", err)
	}
	var cfg PipelineConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return PipelineConfig{}, fmt.Errorf("LoadPipelineConfig: %w", err)
	}
	if len(cfg.Stages) == 0 {
		return PipelineConfig{}, fmt.Errorf("LoadPipelineConfig: at least one stage required")
	}
	return cfg, nil
}

func makeStrategy(sc StageConfig) blocks.BatchingStrategy {
	switch sc.Strategy {
	case 0:
		return blocks.NoBatchStrategy{}
	case 1:
		return blocks.AlwaysBatchStrategy{MaxSize: sc.MaxBatchSize}
	case 2:
		return blocks.BatchIfDownstreamFullStrategy{MaxSize: sc.MaxBatchSize}
	default:
		panic(fmt.Sprintf("makeStrategy: unknown strategy %d", sc.Strategy))
	}
}

// Pipeline simulates an N-stage processing pipeline driven by cfg.
//
//	Generator → Q[0] → P[0] → Q[1] → P[1] → … → P[n-1] → AllKeeper
//
// Q[0] is always unbounded. Subsequent queues are bounded when InQueueCap > 0.
func Pipeline(lambda, mu, duration float64, genType int, cfg PipelineConfig) {
	engine.InitSim()

	stats := &blocks.AllKeeper{}
	stats.SetName("Pipeline E2E Stats")
	engine.InitStats(stats)

	// Generator
	var g blocks.Generator
	switch genType {
	case 0:
		g = blocks.NewMMRandGenerator(lambda, mu)
	case 1:
		g = blocks.NewMDRandGenerator(lambda, 1/mu)
	case 2:
		g = blocks.NewMBRandGenerator(lambda, 1, 10*(1/mu-0.9), 0.9)
	case 3:
		g = blocks.NewMBRandGenerator(lambda, 1, 1000*(1/mu-0.999), 0.999)
	default:
		panic(fmt.Sprintf("Pipeline: unknown genType %d", genType))
	}
	g.SetCreator(&blocks.SimpleReqCreator{})

	n := len(cfg.Stages)

	// Build queues: one per stage (stage i reads from queues[i]).
	queues := make([]engine.QueueInterface, n)
	queues[0] = blocks.NewQueue() // always unbounded
	for i := 1; i < n; i++ {
		if cfg.Stages[i].InQueueCap > 0 {
			queues[i] = blocks.NewBoundedQueue(cfg.Stages[i].InQueueCap)
		} else {
			queues[i] = blocks.NewQueue()
		}
	}

	// Build and wire processors.
	for i, sc := range cfg.Stages {
		p := blocks.NewPipelineProcessor(sc.BatchCost, sc.ReqFactor, makeStrategy(sc))
		p.AddInQueue(queues[i])
		if i < n-1 {
			p.AddOutQueue(queues[i+1])
		} else {
			p.SetReqDrain(stats)
		}
		engine.RegisterActor(p)
	}

	// Wire generator.
	g.AddOutQueue(queues[0])
	engine.RegisterActor(g)

	fmt.Printf("Pipeline: lambda=%v mu=%v stages=%d\n", lambda, mu, n)
	engine.Run(duration)
}
