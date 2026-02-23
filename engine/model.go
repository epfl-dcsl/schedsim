package engine

import (
	"container/heap"
	"container/list"
)

// BoundedQueueInterface is optionally implemented by queues with a fixed capacity.
// The model uses this to manage actors blocked waiting for space.
type BoundedQueueInterface interface {
	QueueInterface
	IsFull() bool
	Cap() int
}

var mdl *model

// ActorInterface is the main interface to be used in main package.
// Every element of the topology should implement this interface.
// Init, AddInQueuem AddOutQueue are provided by the Actor nested struct and
// only the Run() function needs to be implemented
type ActorInterface interface {
	Run()
	AddInQueue(q QueueInterface)
	AddOutQueue(q QueueInterface)
	init(ch chan interface{})
}

// ReqInterface describes what a basic request should look like
type ReqInterface interface {
	GetDelay() float64
	GetServiceTime() float64
	GetSize() float64 // payload size in bytes; 0 if not set
	SubServiceTime(t float64)
}

// QueueInterface describe basic queue functionality
type QueueInterface interface {
	Enqueue(ReqInterface)
	Dequeue() ReqInterface
	Len() int
}

// Stats is an interface that is called at the end of the simulation and
// prints the collected statistics
type Stats interface {
	PrintStats()
}

type timerEventInterface interface {
	getTime() float64
	setIdx(idx int)
	getChannel() chan int
}

type timerEvent struct {
	time     float64
	wakeUpCh chan int
	idx      int
}

func (te *timerEvent) getTime() float64 {
	return te.time
}

func (te *timerEvent) setIdx(idx int) {
	te.idx = idx
}

func (te *timerEvent) getChannel() chan int {
	return te.wakeUpCh
}

type blockEventInterface interface {
	getChannel() chan int
	getQueues() []QueueInterface
	deactivateReplicas()
	addReplica(pair listElPair)
}

type listElPair struct {
	el *list.Element
	l  *list.List
}

type blockEvent struct {
	wakeUpCh chan int
	queues   []QueueInterface
	replicas []listElPair
}

func (be *blockEvent) getChannel() chan int {
	return be.wakeUpCh
}

func (be *blockEvent) getQueues() []QueueInterface {
	return be.queues
}

func (be *blockEvent) deactivateReplicas() {
	for _, pair := range be.replicas {
		pair.l.Remove(pair.el)
	}
}

func (be *blockEvent) addReplica(pair listElPair) {
	be.replicas = append(be.replicas, pair)
}

type linkedEvent struct {
	timerEvent
	blockEvent
}

func (le *linkedEvent) getChannel() chan int {
	return le.blockEvent.wakeUpCh
}

// writeBlockEvent is sent by an actor blocked waiting for space in a full output queue.
type writeBlockEvent struct {
	wakeUpCh chan int
	queues   []QueueInterface
	replicas []listElPair
}

func (be *writeBlockEvent) getChannel() chan int        { return be.wakeUpCh }
func (be *writeBlockEvent) getQueues() []QueueInterface { return be.queues }
func (be *writeBlockEvent) deactivateReplicas() {
	for _, pair := range be.replicas {
		pair.l.Remove(pair.el)
	}
}
func (be *writeBlockEvent) addReplica(pair listElPair) {
	be.replicas = append(be.replicas, pair)
}

// dualBlockEvent blocks until EITHER inQueues has an item OR outQueues has space.
// Registered in both blockedInQueues (read side) and blockedOnFull (write side).
type dualBlockEvent struct {
	wakeUpCh  chan int
	inQueues  []QueueInterface
	outQueues []QueueInterface
	replicas  []listElPair
}

func (de *dualBlockEvent) getChannel() chan int        { return de.wakeUpCh }
func (de *dualBlockEvent) getQueues() []QueueInterface { return de.inQueues }
func (de *dualBlockEvent) deactivateReplicas() {
	for _, pair := range de.replicas {
		pair.l.Remove(pair.el)
	}
}
func (de *dualBlockEvent) addReplica(pair listElPair) {
	de.replicas = append(de.replicas, pair)
}

type model struct {
	time            float64
	actorCount      int
	pq              priorityQueue
	eventChan       chan interface{}
	blockedInQueues map[QueueInterface]*list.List
	blockedOnFull   map[QueueInterface]*list.List
	queues          map[QueueInterface]bool
	bookkeeping     []Stats
}

func newModel() *model {
	m := &model{}
	m.eventChan = make(chan interface{})
	m.pq = make(priorityQueue, 0)
	m.queues = make(map[QueueInterface]bool)
	m.blockedInQueues = make(map[QueueInterface]*list.List)
	m.blockedOnFull = make(map[QueueInterface]*list.List)
	heap.Init(&m.pq)
	return m
}

func (m *model) registerActor(a ActorInterface) {
	a.init(m.eventChan)
	m.actorCount++

	go a.Run()
}

func (m *model) registerBlockEvent(e blockEventInterface) {
	for _, q := range e.getQueues() {
		if _, ok := m.blockedInQueues[q]; !ok {
			m.blockedInQueues[q] = list.New()
		}
		el := m.blockedInQueues[q].PushBack(e)
		e.addReplica(listElPair{el, m.blockedInQueues[q]})
	}
}

// registerOnFull registers e in blockedOnFull for the given queues.
func (m *model) registerOnFull(e blockEventInterface, queues []QueueInterface) {
	for _, q := range queues {
		if _, ok := m.blockedOnFull[q]; !ok {
			m.blockedOnFull[q] = list.New()
		}
		el := m.blockedOnFull[q].PushBack(e)
		e.addReplica(listElPair{el, m.blockedOnFull[q]})
	}
}

func (m *model) getTime() float64 {
	return m.time
}

func (m *model) waitActor() {
	newEvent := <-m.eventChan
	if timerE, ok := newEvent.(timerEvent); ok {
		heap.Push(&m.pq, &timerE)
		return
	}
	if blockE, ok := newEvent.(blockEvent); ok {
		m.registerBlockEvent(&blockE)
		return
	}
	if linkedE, ok := newEvent.(linkedEvent); ok {
		heap.Push(&m.pq, &linkedE)
		m.registerBlockEvent(&linkedE)
		return
	}
	if writeE, ok := newEvent.(writeBlockEvent); ok {
		m.registerOnFull(&writeE, writeE.queues)
		return
	}
	if dualE, ok := newEvent.(dualBlockEvent); ok {
		m.registerBlockEvent(&dualE)
		m.registerOnFull(&dualE, dualE.outQueues)
		return
	}
}

func (m *model) run(threshold float64) {
	////wait for all actors to start and add an event or block on a queue
	for i := 0; i < m.actorCount; i++ {
		m.waitActor()
	}

	//all actors started
	for m.time < threshold {

		for q := range m.queues {
			if q.Len() == 0 {
				continue
			}

			// Check if none is waiting for this active queue
			if val, ok := m.blockedInQueues[q]; ok {
				if val.Len() == 0 {
					continue
				}
			} else {
				continue
			}

			for e := m.blockedInQueues[q].Front(); e != nil && q.Len() > 0; e = e.Next() {
				be := e.Value.(blockEventInterface)
				// Remove the blockEvents for the rest of the queues if any
				be.deactivateReplicas()

				if linkedE, ok := e.Value.(*linkedEvent); ok {
					heap.Remove(&m.pq, linkedE.timerEvent.idx)
				}
				be.getChannel() <- 1 // try to unblock
				m.waitActor()
			}
		}

		// Wake writers blocked on full queues that now have space.
		for q, writers := range m.blockedOnFull {
			if writers.Len() == 0 {
				continue
			}
			bq, ok := q.(BoundedQueueInterface)
			if !ok || bq.IsFull() {
				continue
			}
			for writers.Len() > 0 && !bq.IsFull() {
				e := writers.Front()
				be := e.Value.(blockEventInterface)
				be.deactivateReplicas()
				be.getChannel() <- 1
				m.waitActor()
			}
		}

		// pick event and wake up process
		e := heap.Pop(&m.pq).(timerEventInterface)
		m.time = e.getTime()

		// if it's linked deactivate the blocked requests
		if linkedE, ok := e.(*linkedEvent); ok {
			linkedE.blockEvent.deactivateReplicas()
		}
		e.getChannel() <- 1

		// wait till process adds event or blocks in queue
		m.waitActor()
	}
	for _, s := range m.bookkeeping {
		s.PrintStats()
	}
}

// InitSim initialises the simulation
func InitSim() {
	mdl = newModel()
}

// GetTime returns the current simulation time
func GetTime() float64 {
	return mdl.getTime()
}

// RegisterActor registers a specific simulation element.
// All actors should be registered
func RegisterActor(a ActorInterface) {
	mdl.registerActor(a)
}

// Run runs the simulation for till the given threshold time
func Run(threshold float64) {
	mdl.run(threshold)
}

// InitStats sets the interface in charge of collecting statistics.
// This is interface is called at the end of the simulation to print the
// collected statistics
func InitStats(s Stats) {
	mdl.bookkeeping = append(mdl.bookkeeping, s)
}
