package blocks

import (
	"math/rand"

	"github.com/epfl-dcsl/schedsim/engine"
)

// Request is the basic request type
type Request struct {
	InitTime    float64
	ServiceTime float64
	Size        float64 // payload size in bytes; 0 if not set
}

// GetDelay returns the request latency from the time it was sent till the time
// processing was over
func (r Request) GetDelay() float64 {
	return engine.GetTime() - r.InitTime
}

// GetServiceTime returns the request service time
func (r Request) GetServiceTime() float64 {
	return r.ServiceTime
}

// GetSize returns the request payload size in bytes
func (r Request) GetSize() float64 {
	return r.Size
}

// SubServiceTime reduces service time by t
func (r *Request) SubServiceTime(t float64) {
	r.ServiceTime -= t
}

// StealableReq is a request that can be stolen and is used to account for steals
type StealableReq struct {
	Request
	stolen bool
}

// MonitorReq is a request used to monitor queue depths
type MonitorReq struct {
	Request
	initLength  int
	finalLength int
}

func (r MonitorReq) getInitLen() int {
	return r.initLength
}

func (r MonitorReq) getFinalLen() int {
	return r.finalLength
}

type ColoredReq struct {
	Request
	color int
}

// ReqCreator is a used by generators to create the appropriate type of requests
type ReqCreator interface {
	NewRequest(serviceTime float64, size float64) engine.ReqInterface
}

// SimpleReqCreator creates structs of type Request
type SimpleReqCreator struct{}

// NewRequest returns a new Request struct
func (rc SimpleReqCreator) NewRequest(serviceTime, size float64) engine.ReqInterface {
	return &Request{InitTime: engine.GetTime(), ServiceTime: serviceTime, Size: size}
}

// StealableReqCreator creates structs of type StealableReq
type StealableReqCreator struct{}

// NewRequest returns a new StealableReq struct
func (rc StealableReqCreator) NewRequest(serviceTime, size float64) engine.ReqInterface {
	return &StealableReq{Request{InitTime: engine.GetTime(), ServiceTime: serviceTime, Size: size}, false}
}

// MonitorReqCreator creates structs of type MonitorReq
type MonitorReqCreator struct{}

// NewRequest returns a new MonitorReq struct
func (rc MonitorReqCreator) NewRequest(serviceTime, size float64) engine.ReqInterface {
	return &MonitorReq{Request{InitTime: engine.GetTime(), ServiceTime: serviceTime, Size: size}, 0, 0}
}

type ColoredReqCreator struct{}

func (rc ColoredReqCreator) NewRequest(serviceTime, size float64) engine.ReqInterface {
	return &ColoredReq{Request{InitTime: engine.GetTime(), ServiceTime: serviceTime, Size: size}, rand.Int() % 2}
}
