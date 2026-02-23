package main

import (
	"flag"
	"fmt"

	"github.com/epfl-dcsl/schedsim/topologies"
)

func main() {
	var topo = flag.Int("topo", 0, "topology selector")
	var mu = flag.Float64("mu", 0.02, "mu service rate") // default 50usec
	var lambda = flag.Float64("lambda", 0.005, "lambda poisson interarrival")
	var genType = flag.Int("genType", 0, "type of generator")
	var procType = flag.Int("procType", 0, "type of processor")
	var duration = flag.Float64("duration", 10000000, "experiment duration")
	var bufferSize = flag.Int("buffersize", 1, "size of the bounded buffer")

	var configFile  = flag.String("config", "", "path to JSON config file for pipeline topology (topo=3)")
	var sizeMu      = flag.Float64("sizeMu", 0, "size distribution rate in bytes⁻¹ (1/sizeMu = mean bytes; 0 = no size sampling)")
	var sizeGenType = flag.Int("sizeGenType", 0, "size distribution shape (0=exp, 1=det, 2=bimodal 90-10, 3=bimodal 99.9-0.1)")

	flag.Parse()
	fmt.Printf("Selected topology: %v\n", *topo)

	if *topo == 0 {
		topologies.SingleQueue(*lambda, *mu, *duration, *genType, *procType)
	} else if *topo == 1 {
		topologies.MultiQueue(*lambda, *mu, *duration, *genType, *procType)
	} else if *topo == 2 {
		topologies.BoundedQueue(*lambda, *mu, *duration, *bufferSize)
	} else if *topo == 3 {
		cfg, err := topologies.LoadPipelineConfig(*configFile)
		if err != nil {
			panic(err)
		}
		topologies.Pipeline(*lambda, *mu, *duration, *genType, *sizeMu, *sizeGenType, cfg)
	} else {
		panic("Unknown topology")
	}
}
