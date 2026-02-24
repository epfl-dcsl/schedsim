package topologies

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/epfl-dcsl/schedsim/blocks"
	"github.com/epfl-dcsl/schedsim/engine"
)

// StageConfig holds per-stage configuration for the pipeline topology.
// cost_factor unit: μs/μs (dimensionless slowdown multiplier) when cost_metric=0;
// μs/byte (inverse bandwidth, e.g. 0.001 ≈ 1 GB/s) when cost_metric=1.
type StageConfig struct {
	BatchCost    float64 `json:"batch_cost"`
	CostFactor   float64 `json:"cost_factor"`   // renamed from req_factor
	Strategy     int     `json:"strategy"`
	MaxBatchSize int     `json:"max_batch_size"`
	InQueueCap   int     `json:"in_queue_cap"`
	CostMetric   int     `json:"cost_metric"` // 0=service_time (default), 1=size (bytes)
	Threshold    int     `json:"threshold"`   // used by strategies 3, 4
	Alpha        float64 `json:"alpha"`       // EWMA smoothing / pressure weight (strategies 6, 8, 10)
	MaxWait      float64 `json:"max_wait"`    // deadline in μs (strategy 7)
	DrainWait    float64 `json:"drain_wait"`  // drain timeout in μs (strategy 9)
	DsWeight     float64 `json:"ds_weight"`   // downstream pressure weight (strategy 10)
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
	case 3:
		return blocks.BatchIfDownstreamThresholdStrategy{MaxSize: sc.MaxBatchSize, Threshold: sc.Threshold}
	case 4:
		return blocks.BatchIfInQueueBacklogStrategy{MaxSize: sc.MaxBatchSize, Threshold: sc.Threshold}
	case 5:
		return blocks.OpportunisticBatchStrategy{MaxSize: sc.MaxBatchSize}
	case 6:
		return blocks.ProportionalPressureStrategy{MaxSize: sc.MaxBatchSize, Alpha: sc.Alpha}
	case 7:
		return blocks.DeadlineBatchStrategy{MaxSize: sc.MaxBatchSize, MaxWait: sc.MaxWait}
	case 8:
		return &blocks.EWMAAdaptiveStrategy{MaxSize: sc.MaxBatchSize, Alpha: sc.Alpha, BatchCost: sc.BatchCost}
	case 9:
		return blocks.DrainAwareBatchStrategy{MaxSize: sc.MaxBatchSize, DrainWait: sc.DrainWait}
	case 10:
		return &blocks.AdaptiveTimedStrategy{MaxSize: sc.MaxBatchSize, Alpha: sc.Alpha, BatchCost: sc.BatchCost, DsWeight: sc.DsWeight}
	default:
		panic(fmt.Sprintf("makeStrategy: unknown strategy %d", sc.Strategy))
	}
}

// Pipeline simulates an N-stage processing pipeline driven by cfg.
//
//	Generator → Q[0] → P[0] → Q[1] → P[1] → … → P[n-1] → AllKeeper
//
// Q[0] is always unbounded. Subsequent queues are bounded when InQueueCap > 0.
// sizeMu: size distribution rate in bytes⁻¹ (1/sizeMu = mean bytes); 0 = no size sampling.
// sizeGenType: same values as genType (0=exp, 1=det, 2=bimodal 90-10, 3=bimodal 99.9-0.1).
func Pipeline(lambda, mu, duration float64, genType int, sizeMu float64, sizeGenType int, cfg PipelineConfig) {
	engine.InitSim()

	stats := &blocks.AllKeeper{}
	stats.SetName("Pipeline E2E Stats")
	engine.InitStats(stats)

	g := blocks.NewPipelineGenerator(lambda, mu, genType, sizeMu, sizeGenType)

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
		p := blocks.NewPipelineProcessor(sc.BatchCost, sc.CostFactor, makeStrategy(sc), sc.CostMetric)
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
