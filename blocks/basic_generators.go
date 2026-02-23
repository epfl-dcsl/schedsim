package blocks

import (
	"fmt"
	"math/rand"
	"time"

	"github.com/epfl-dcsl/schedsim/engine"
)

// Generator interface describes how a generator behaves when describing
// a topology
type Generator interface {
	engine.ActorInterface
	SetCreator(ReqCreator)
}

type genericGenerator struct {
	engine.Actor
	Creator     ReqCreator
	ServiceTime randDist
	WaitTime    randDist
	SizeDist    randDist // nil = size defaults to 0 (bytes)
}

func (g *genericGenerator) SetCreator(rc ReqCreator) {
	g.Creator = rc
}

func (g *genericGenerator) sampleSize() float64 {
	if g.SizeDist == nil {
		return 0
	}
	return g.SizeDist.getRand()
}

type randGenerator struct {
	genericGenerator
}

func (g *randGenerator) Run() {
	for {
		req := g.Creator.NewRequest(g.ServiceTime.getRand(), g.sampleSize())
		qIdx := rand.Intn(g.GetOutQueueCount())
		if monitorReq, ok := req.(*MonitorReq); ok {
			monitorReq.initLength = g.GetAllOutQueueLens()[qIdx]
		}
		g.WriteOutQueueI(req, qIdx)
		g.Wait(g.WaitTime.getRand())
	}
}

type rRGenerator struct {
	genericGenerator
}

func (g *rRGenerator) Run() {
	for count := 0; ; count++ {
		req := g.Creator.NewRequest(g.ServiceTime.getRand(), g.sampleSize())
		g.WriteOutQueueI(req, count%g.GetOutQueueCount())
		g.Wait(g.WaitTime.getRand())
	}
}

// DDGenerator is a fixed waiting time generator that produces fixed service time requests
type DDGenerator struct {
	rRGenerator
}

// NewDDGenerator returns a DDGenerator
func NewDDGenerator(waitTime, serviceTime float64) *DDGenerator {
	g := &DDGenerator{}
	g.ServiceTime = newDeterministicDistr(serviceTime)
	g.WaitTime = newDeterministicDistr(waitTime)
	return g
}

// MDGenerator is a exponential waiting time generator that produces fixed service time requests
// If multiple queues they are fed round robin
type MDGenerator struct {
	rRGenerator
}

// NewMDGenerator returns a MDGenerator
func NewMDGenerator(waitLambda float64, serviceTime float64) *MDGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MDGenerator{}
	g.ServiceTime = newDeterministicDistr(serviceTime)
	g.WaitTime = newExponDistr(waitLambda)
	return g
}

// MDRandGenerator is a exponential waiting time generator that produces fixed service time requests
// If multiple queues they are fed randomly
type MDRandGenerator struct {
	randGenerator
}

// NewMDRandGenerator returns a MDRandGenerator
func NewMDRandGenerator(waitLambda float64, serviceTime float64) *MDRandGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MDRandGenerator{}
	g.WaitTime = newExponDistr(waitLambda)
	g.ServiceTime = newDeterministicDistr(serviceTime)
	return g
}

// MMGenerator is a exponential waiting time generator that produces exponential service time requests
// If multiple queues they are fed round robin
type MMGenerator struct {
	rRGenerator
}

// NewMMGenerator returns a MMGenerator
func NewMMGenerator(waitLambda float64, serviceMu float64) *MMGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MMGenerator{}
	g.ServiceTime = newExponDistr(serviceMu)
	g.WaitTime = newExponDistr(waitLambda)
	return g
}

// MMRandGenerator is a exponential waiting time generator that produces exponential service time requests
// If multiple queues they are fed randomly
type MMRandGenerator struct {
	randGenerator
}

// NewMMRandGenerator returns a MMRandGenerator
func NewMMRandGenerator(waitLambda float64, serviceMu float64) *MMRandGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MMRandGenerator{}
	g.ServiceTime = newExponDistr(serviceMu)
	g.WaitTime = newExponDistr(waitLambda)
	return g
}

//MLNGenerator is exponential waiting time lognormal service time generator
// If multiple queues they are fed round robin
type MLNGenerator struct {
	rRGenerator
}

// NewMLNGenerator returns an MLNGenerator
func NewMLNGenerator(waitLambda, mu, sigma float64) *MLNGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MLNGenerator{}
	g.ServiceTime = newLGDistr(mu, sigma)
	g.WaitTime = newExponDistr(waitLambda)
	return g
}

// MBGenerator is a poisson interarrival generator with
// requests with bimodal service times (2 values)
// If multiple queues they are fed roundrobin
type MBGenerator struct {
	rRGenerator
}

// NewMBGenerator returns a MBGenerator
func NewMBGenerator(waitLambda, peak1, peak2, ratio float64) *MBGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MBGenerator{}
	g.ServiceTime = newBiDistr(peak1, peak2, ratio)
	g.WaitTime = newExponDistr(waitLambda)
	return g
}

// MBRandGenerator is a poisson interarrival generator with
// requests with bimodal service times (2 values)
// If multiple queues they are fed randomly
type MBRandGenerator struct {
	randGenerator
}

// NewMBRandGenerator returns a new MBRandGenerator
func NewMBRandGenerator(waitLambda, peak1, peak2, ratio float64) *MBRandGenerator {
	// Seed with time
	rand.Seed(time.Now().UTC().UnixNano())

	g := &MBRandGenerator{}
	g.ServiceTime = newBiDistr(peak1, peak2, ratio)
	g.WaitTime = newExponDistr(waitLambda)
	return g
}

// makeSizeDist builds a size distribution from a genType-style selector and rate parameter.
// sizeMu is the rate (1/sizeMu = mean bytes).
// sizeGenType: 0=exponential, 1=deterministic, 2=bimodal 90-10, 3=bimodal 99.9-0.1.
func makeSizeDist(sizeGenType int, sizeMu float64) randDist {
	switch sizeGenType {
	case 0:
		return newExponDistr(sizeMu)
	case 1:
		return newDeterministicDistr(1 / sizeMu)
	case 2:
		return newBiDistr(1, 10*(1/sizeMu-0.9), 0.9)
	case 3:
		return newBiDistr(1, 1000*(1/sizeMu-0.999), 0.999)
	default:
		panic(fmt.Sprintf("makeSizeDist: unknown sizeGenType %d", sizeGenType))
	}
}

// NewPipelineGenerator creates a generator for the pipeline topology with both
// service-time and (optionally) size distributions configured internally.
// genType selects the service-time distribution (0=MM, 1=MD, 2=MB 90-10, 3=MB 99.9-0.1).
// sizeMu is the size distribution rate in bytes⁻¹ (0 = no size sampling).
// sizeGenType selects the size distribution shape (same values as genType).
func NewPipelineGenerator(lambda, mu float64, genType int, sizeMu float64, sizeGenType int) Generator {
	rand.Seed(time.Now().UTC().UnixNano())

	g := &randGenerator{}
	g.WaitTime = newExponDistr(lambda)
	g.Creator = &SimpleReqCreator{}

	switch genType {
	case 0:
		g.ServiceTime = newExponDistr(mu)
	case 1:
		g.ServiceTime = newDeterministicDistr(1 / mu)
	case 2:
		g.ServiceTime = newBiDistr(1, 10*(1/mu-0.9), 0.9)
	case 3:
		g.ServiceTime = newBiDistr(1, 1000*(1/mu-0.999), 0.999)
	default:
		panic(fmt.Sprintf("NewPipelineGenerator: unknown genType %d", genType))
	}

	if sizeMu > 0 {
		g.SizeDist = makeSizeDist(sizeGenType, sizeMu)
	}

	return g
}
