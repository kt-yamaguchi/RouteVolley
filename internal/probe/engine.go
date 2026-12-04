package probe

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// SendSpec describes a probe transmission.
type SendSpec struct {
	Table  *routegen.Table
	T4, T6 *Template // per-family frame templates (nil if unused)
	Period time.Duration
	Cycles int   // number of periods to send; 0 = until Stop
	Cores  []int // CPU per worker (optional)
}

type workerStat struct {
	sent atomic.Uint64
	_    [56]byte
}

// Sender paces probes so that every prefix gets one probe per period,
// spread evenly over the period (no bursts; design ch.9).
type Sender struct {
	spec    SendSpec
	queues  []TxQueue
	stop    atomic.Bool
	stats   []workerStat
	late    atomic.Int64 // periods that finished after their end time
	maxLag  atomic.Int64 // ns
	errMu   sync.Mutex
	err     error
	wg      sync.WaitGroup
	done    chan struct{}
	startNs int64
}

// StartSender starts one worker per TX queue. Prefix IDs are split into
// contiguous ranges, one per worker. startNs is the schedule origin (T0).
func StartSender(queues []TxQueue, spec SendSpec, startNs int64) *Sender {
	s := &Sender{spec: spec, queues: queues, stats: make([]workerStat, len(queues)), done: make(chan struct{}), startNs: startNs}
	n := spec.Table.Len()
	w := len(queues)
	for i, q := range queues {
		lo, hi := i*n/w, (i+1)*n/w
		cpu := -1
		if i < len(spec.Cores) {
			cpu = spec.Cores[i]
		}
		s.wg.Add(1)
		go s.worker(i, q, lo, hi, cpu)
	}
	go func() { s.wg.Wait(); close(s.done) }()
	return s
}

// Stop asks the workers to stop and waits for them.
func (s *Sender) Stop() { s.stop.Store(true); <-s.done }

// Done is closed when all workers have finished.
func (s *Sender) Done() <-chan struct{} { return s.done }

// Sent returns the number of probes sent.
func (s *Sender) Sent() uint64 {
	var t uint64
	for i := range s.stats {
		t += s.stats[i].sent.Load()
	}
	return t
}

// Late returns the number of late periods and the largest lag.
func (s *Sender) Late() (int64, time.Duration) {
	return s.late.Load(), time.Duration(s.maxLag.Load())
}

// Err returns the first send error.
func (s *Sender) Err() error { s.errMu.Lock(); defer s.errMu.Unlock(); return s.err }

type fillState struct {
	tbl    *routegen.Table
	t4, t6 *Template
	base   int // first prefix ID of the batch
	seq    uint32
	now    int64
	dst    [16]byte
}

func (f *fillState) fill(buf []byte, i int) int {
	id := f.base + i
	p := &f.tbl.Prefixes[id]
	ProbeDst(p, &f.dst)
	t := f.t4
	if p.V6 {
		t = f.t6
	}
	return t.Write(buf, &f.dst, uint32(id), f.seq, f.now)
}

func (s *Sender) worker(idx int, q TxQueue, lo, hi, cpu int) {
	defer s.wg.Done()
	defer q.Flush()
	_ = PinThread(cpu)
	defer runtime.UnlockOSThread()
	n := int64(hi - lo)
	if n == 0 {
		return
	}
	period := int64(s.spec.Period)
	fs := &fillState{tbl: s.spec.Table, t4: s.spec.T4, t6: s.spec.T6}
	fill := fs.fill
	st := &s.stats[idx]
	cycleStart := s.startNs
	var i int64
	cycle := 0
	for !s.stop.Load() {
		now := clock.Now()
		if i >= n {
			// a period counts as late when it ends more than 1% of the
			// period (at least 1 ms) after its scheduled end
			if lag := now - (cycleStart + period); lag > max(period/100, 1_000_000) {
				s.late.Add(1)
				for {
					m := s.maxLag.Load()
					if lag <= m || s.maxLag.CompareAndSwap(m, lag) {
						break
					}
				}
			}
			cycle++
			if s.spec.Cycles > 0 && cycle >= s.spec.Cycles {
				return
			}
			cycleStart += period
			if now > cycleStart+period/10 {
				cycleStart = now // fell behind: restart the schedule, do not burst
			}
			i = 0
			continue
		}
		due := (now-cycleStart)*n/period + 1
		if due > n {
			due = n
		}
		if i < due {
			k := min(due-i, batchSize)
			fs.base, fs.seq, fs.now = lo+int(i), uint32(cycle), now
			sent, err := q.Send(int(k), fill)
			if err != nil {
				s.errMu.Lock()
				if s.err == nil {
					s.err = err
				}
				s.errMu.Unlock()
				return
			}
			i += int64(sent)
			st.sent.Add(uint64(sent))
			if sent == 0 {
				runtime.Gosched()
			}
			continue
		}
		next := cycleStart + i*period/n
		if wait := next - now; wait > 300_000 {
			time.Sleep(time.Duration(wait - 200_000))
		} else {
			runtime.Gosched()
		}
	}
}

// Receiver runs one goroutine per RX queue feeding an Arrivals table.
type Receiver struct {
	port     RxPort
	arr      *Arrivals
	stop     atomic.Bool
	counters []RxCounters
	wg       sync.WaitGroup
	errMu    sync.Mutex
	err      error
}

// StartReceiver starts receiving on every queue of port.
func StartReceiver(port RxPort, arr *Arrivals, cores []int) *Receiver {
	qs := port.Queues()
	r := &Receiver{port: port, arr: arr, counters: make([]RxCounters, len(qs))}
	for i, q := range qs {
		cpu := -1
		if len(cores) > 0 {
			cpu = cores[i%len(cores)]
		}
		r.wg.Add(1)
		go r.loop(q, &r.counters[i], cpu)
	}
	return r
}

func (r *Receiver) loop(q RxQueue, c *RxCounters, cpu int) {
	defer r.wg.Done()
	_ = PinThread(cpu)
	defer runtime.UnlockOSThread()
	h := func(f []byte) { r.arr.Handle(f, clock.Now(), c) }
	for !r.stop.Load() {
		if _, err := q.Poll(h); err != nil {
			r.errMu.Lock()
			if r.err == nil {
				r.err = err
			}
			r.errMu.Unlock()
			return
		}
	}
}

// Stop stops the receive loops.
func (r *Receiver) Stop() { r.stop.Store(true); r.wg.Wait() }

// Counters returns aggregated receive counters.
func (r *Receiver) Counters() RxCounters {
	var t RxCounters
	for i := range r.counters {
		t.Add(r.counters[i].Snapshot())
	}
	return t
}

// Err returns the first receive error.
func (r *Receiver) Err() error { r.errMu.Lock(); defer r.errMu.Unlock(); return r.err }
