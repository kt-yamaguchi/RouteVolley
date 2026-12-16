package probe

import (
	"sync/atomic"

	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// Phase of the receiver.
const (
	PhaseOff      int32 = 0
	PhasePrecheck int32 = 1
	PhaseMeasure  int32 = 2
)

// RxCounters are per-worker receive counters (no sharing on the hot path).
type RxCounters struct {
	Received  uint64 // probes accepted for the current phase
	Stale     uint64 // probes of another test_id, or precheck probes during measurement
	Invalid   uint64 // bad version / unknown prefix ID / address mismatch
	NotProbe  uint64 // frames delivered to the socket that are not probes
	Duplicate uint64 // probes of prefixes already reached
	_         [3]uint64
}

// Arrivals records, per prefix ID, the first and last arrival time and the
// number of received probes (design ch.9; about 20 bytes per prefix).
type Arrivals struct {
	tbl                *routegen.Table
	dport              uint16
	vlan               int // VLAN ID of the received frames, 0 = untagged
	testID             atomic.Uint32
	phase              atomic.Int32
	First              []int64  // monotonic ns, 0 = not reached
	Last               []int64  // monotonic ns
	Count              []uint32 // received probes
	reached            atomic.Int64
	reached4, reached6 atomic.Int64
}

// NewArrivals allocates the arrival arrays for a route table. vlan is the
// VLAN ID the received probe frames carry (0 = untagged; frames read from a
// VLAN subinterface with AF_PACKET are untagged).
func NewArrivals(t *routegen.Table, dport uint16, vlan int) *Arrivals {
	n := t.Len()
	return &Arrivals{tbl: t, dport: dport, vlan: vlan, First: make([]int64, n), Last: make([]int64, n), Count: make([]uint32, n)}
}

// Arm resets the arrays and starts accepting probes of testID in phase.
func (a *Arrivals) Arm(testID uint32, phase int32) {
	a.phase.Store(PhaseOff)
	clear(a.First)
	clear(a.Last)
	clear(a.Count)
	a.reached.Store(0)
	a.reached4.Store(0)
	a.reached6.Store(0)
	a.testID.Store(testID)
	a.phase.Store(phase)
}

// Disarm stops accepting probes.
func (a *Arrivals) Disarm() { a.phase.Store(PhaseOff) }

// Reached returns the number of prefixes that have received a probe.
func (a *Arrivals) Reached() int64 { return a.reached.Load() }

// ReachedFamily returns reached counts per address family.
func (a *Arrivals) ReachedFamily() (v4, v6 int64) { return a.reached4.Load(), a.reached6.Load() }

// Len returns the number of prefixes.
func (a *Arrivals) Len() int { return len(a.First) }

// Handle processes one received frame. It is safe for concurrent use by
// several receive queues and does not allocate.
func (a *Arrivals) Handle(frame []byte, now int64, c *RxCounters) {
	var p Parsed
	if err := ParseFrame(frame, a.dport, a.vlan, &p); err != nil {
		if err == ErrNotProbe {
			atomic.AddUint64(&c.NotProbe, 1)
		} else {
			atomic.AddUint64(&c.Invalid, 1)
		}
		return
	}
	phase := a.phase.Load()
	if phase == PhaseOff || p.Payload.TestID != a.testID.Load() {
		atomic.AddUint64(&c.Stale, 1)
		return
	}
	pre := p.Payload.Flags&FlagPrecheck != 0
	if pre != (phase == PhasePrecheck) {
		atomic.AddUint64(&c.Stale, 1)
		return
	}
	id := p.Payload.PrefixID
	if int(id) >= len(a.First) {
		atomic.AddUint64(&c.Invalid, 1)
		return
	}
	// Cross-check the destination address against the prefix ID so that a
	// corrupted payload is not counted (design ch.8).
	pf := &a.tbl.Prefixes[id]
	if pf.V6 != p.V6 || !probeDstMatches(pf, &p.Dst) {
		atomic.AddUint64(&c.Invalid, 1)
		return
	}
	atomic.AddUint64(&c.Received, 1)
	atomic.StoreInt64(&a.Last[id], now)
	atomic.AddUint32(&a.Count[id], 1)
	if atomic.LoadInt64(&a.First[id]) != 0 {
		atomic.AddUint64(&c.Duplicate, 1)
		return
	}
	if atomic.CompareAndSwapInt64(&a.First[id], 0, now) {
		a.reached.Add(1)
		if pf.V6 {
			a.reached6.Add(1)
		} else {
			a.reached4.Add(1)
		}
	}
}

// ProbeDst writes the probe destination of p into d. Host bits of generated
// prefixes are zero, so network+1 only sets the lowest bit.
func ProbeDst(p *routegen.Prefix, d *[16]byte) {
	*d = p.A
	last, max := 3, 32
	if p.V6 {
		last, max = 15, 128
	}
	if int(p.Bits) < max-1 {
		d[last] |= 1
	}
}

func probeDstMatches(p *routegen.Prefix, dst *[16]byte) bool {
	var d [16]byte
	ProbeDst(p, &d)
	if p.V6 {
		return d == *dst
	}
	return [4]byte(d[:4]) == [4]byte(dst[:4])
}

// Snapshot returns a copy of the counters that is safe to read while
// receivers are running.
func (c *RxCounters) Snapshot() RxCounters {
	return RxCounters{
		Received:  atomic.LoadUint64(&c.Received),
		Stale:     atomic.LoadUint64(&c.Stale),
		Invalid:   atomic.LoadUint64(&c.Invalid),
		NotProbe:  atomic.LoadUint64(&c.NotProbe),
		Duplicate: atomic.LoadUint64(&c.Duplicate),
	}
}

// Add accumulates o into c (for aggregation of snapshots).
func (c *RxCounters) Add(o RxCounters) {
	c.Received += o.Received
	c.Stale += o.Stale
	c.Invalid += o.Invalid
	c.NotProbe += o.NotProbe
	c.Duplicate += o.Duplicate
}
