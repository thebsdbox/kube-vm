package virtio

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"kube-vm/virtio/virtq"
)

const (
	BalloonPageSize      = 4096
	balloonMustTellHost  = 1 << 0
	balloonStatsVQ       = 1 << 1
	balloonDeflateOnOOM  = 1 << 2
	balloonStatAvailable = 6
)

// BalloonStatus reports effective guest capacity, not host RSS.
type BalloonStatus struct {
	Enabled         bool      `json:"enabled"`
	Ready           bool      `json:"ready"`
	MinMemory       uint64    `json:"min_memory"`
	TargetMemory    uint64    `json:"target_memory"`
	ActualMemory    uint64    `json:"actual_memory"`
	AvailableMemory uint64    `json:"available_memory"`
	StatsUpdatedAt  time.Time `json:"stats_updated_at"`
	Error           string    `json:"error,omitempty"`
}

// BalloonDevice uses fixed 4 KiB guest PFNs, independent of host page size.
// MemAt and Discard run under the transport's guest-memory access gate.
type BalloonDevice struct {
	MemorySize uint64
	Minimum    uint64
	MemAt      func(uint64, int) ([]byte, error)
	Discard    func(uint64, int) error

	mu        sync.Mutex
	target    uint32
	actual    uint32
	ready     bool
	available uint64
	updated   time.Time
	lastErr   string
	pages     map[uint32]struct{}
	notify    func() error
}

func (d *BalloonDevice) NewHandler() (DeviceHandler, error) {
	if d.MemorySize == 0 || d.MemorySize%BalloonPageSize != 0 ||
		d.MemorySize/BalloonPageSize > uint64(^uint32(0)) ||
		d.Minimum == 0 || d.Minimum > d.MemorySize || d.Minimum%BalloonPageSize != 0 ||
		d.MemAt == nil || d.Discard == nil {
		return nil, errors.New("invalid balloon memory configuration")
	}
	d.mu.Lock()
	d.pages = make(map[uint32]struct{})
	d.mu.Unlock()
	return &balloonHandler{dev: d, stop: make(chan struct{})}, nil
}

func (d *BalloonDevice) Status() BalloonStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return BalloonStatus{
		Enabled: true, Ready: d.ready, MinMemory: d.Minimum,
		TargetMemory:    d.MemorySize - uint64(d.target)*BalloonPageSize,
		ActualMemory:    d.MemorySize - uint64(d.actual)*BalloonPageSize,
		AvailableMemory: d.available, StatsUpdatedAt: d.updated, Error: d.lastErr,
	}
}

func (d *BalloonDevice) SetTarget(memory uint64) error {
	if memory < d.Minimum || memory > d.MemorySize || memory%BalloonPageSize != 0 {
		return fmt.Errorf("balloon target must be page aligned and between %d and %d bytes", d.Minimum, d.MemorySize)
	}
	d.mu.Lock()
	if !d.ready || d.notify == nil {
		d.mu.Unlock()
		return errors.New("guest balloon driver is not ready")
	}
	if d.lastErr != "" {
		err := errors.New(d.lastErr)
		d.mu.Unlock()
		return err
	}
	d.target = uint32((d.MemorySize - memory) / BalloonPageSize)
	notify := d.notify
	d.mu.Unlock()
	if err := notify(); err != nil {
		d.recordError(err)
		return err
	}
	return nil
}

func (d *BalloonDevice) recordError(err error) {
	d.mu.Lock()
	d.lastErr = err.Error()
	d.mu.Unlock()
}

// Reclaim restores physical reclamation after RAM has been copied back from disk.
// The caller must quiesce CPUs and device I/O.
func (d *BalloonDevice) Reclaim() error {
	d.mu.Lock()
	pages := make([]uint32, 0, len(d.pages))
	for p := range d.pages {
		pages = append(pages, p)
	}
	d.mu.Unlock()
	err := balloonPageRanges(pages, func(first uint32, count int) error {
		return d.Discard(uint64(first)*BalloonPageSize, count*BalloonPageSize)
	})
	if err != nil {
		d.recordError(err)
		return fmt.Errorf("reclaim balloon pages: %w", err)
	}
	return nil
}

func balloonPageRanges(pages []uint32, fn func(uint32, int) error) error {
	sort.Slice(pages, func(i, j int) bool { return pages[i] < pages[j] })
	for i := 0; i < len(pages); {
		first, last := pages[i], pages[i]
		i++
		for i < len(pages) && uint64(pages[i]) <= uint64(last)+1 {
			last = pages[i]
			i++
		}
		if err := fn(first, int(uint64(last)-uint64(first)+1)); err != nil {
			return err
		}
	}
	return nil
}

type balloonHandler struct {
	dev  *BalloonDevice
	wg   sync.WaitGroup
	stop chan struct{}
	once sync.Once
}

func (*balloonHandler) GetType() DeviceID { return BalloonDeviceID }
func (*balloonHandler) GetFeatures() uint64 {
	return balloonMustTellHost | balloonStatsVQ | balloonDeflateOnOOM
}
func (*balloonHandler) RequiredFeatures() uint64 {
	// Linux's balloon driver explicitly disables indirect descriptors.
	return RequiredFeatures &^ FIndirectDesc
}
func (h *balloonHandler) SetConfigNotifier(notify func() error) {
	h.dev.mu.Lock()
	h.dev.notify = notify
	h.dev.mu.Unlock()
}
func (h *balloonHandler) Ready(features uint64) error {
	if features&balloonStatsVQ == 0 || features&balloonMustTellHost == 0 {
		return errors.New("balloon driver must negotiate statistics and host acknowledgement")
	}
	h.dev.mu.Lock()
	h.dev.ready = true
	h.dev.mu.Unlock()
	return nil
}

func (h *balloonHandler) ReadConfig(p []byte, off int) error {
	if off < 0 || off > 8 || len(p) > 8-off {
		return errors.New("invalid balloon config read")
	}
	var cfg [8]byte
	h.dev.mu.Lock()
	binary.LittleEndian.PutUint32(cfg[:4], h.dev.target)
	binary.LittleEndian.PutUint32(cfg[4:], h.dev.actual)
	h.dev.mu.Unlock()
	copy(p, cfg[off:])
	return nil
}
func (h *balloonHandler) WriteConfig(p []byte, off int) error {
	if off != 4 || len(p) != 4 {
		return errors.New("only balloon actual pages are writable")
	}
	actual := binary.LittleEndian.Uint32(p)
	if uint64(actual)*BalloonPageSize > h.dev.MemorySize {
		return errors.New("balloon actual pages exceed guest RAM")
	}
	h.dev.mu.Lock()
	h.dev.actual = actual
	h.dev.mu.Unlock()
	return nil
}

func (h *balloonHandler) QueueReady(n int, q *virtq.Queue, notify <-chan struct{}) error {
	if n < 0 || n > 2 {
		return fmt.Errorf("unsupported balloon queue %d", n)
	}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		var tick <-chan time.Time
		if n == 2 {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			tick = ticker.C
		}
		for {
			select {
			case <-h.stop:
				return
			case _, ok := <-notify:
				if !ok {
					return
				}
				if n == 2 {
					// Return the stats buffer only at the polling interval.
					continue
				}
			case <-tick:
			}
			if err := h.handleQueue(n, q); err != nil {
				h.dev.recordError(err)
				slog.Error("virtio-balloon queue handling failed", "queue", n, "error", err)
				return
			}
		}
	}()
	return nil
}

func (h *balloonHandler) handleQueue(n int, q *virtq.Queue) error {
	return q.WithAccess(func() error {
		h.dev.mu.Lock()
		ready := h.dev.ready
		h.dev.mu.Unlock()
		if !ready {
			return nil
		}
		return h.drain(n, q)
	})
}

func (h *balloonHandler) drain(n int, q *virtq.Queue) error {
	for {
		c, err := q.Next()
		if err != nil || c == nil {
			return err
		}
		var data []byte
		for i, desc := range c.Desc {
			if desc.IsWO() {
				return errors.New("balloon buffer must be device readable")
			}
			buf, err := c.Buf(i)
			if err != nil {
				return err
			}
			if len(buf) > 1<<20-len(data) {
				return errors.New("balloon request exceeds 1 MiB")
			}
			data = append(data, buf...)
		}
		if n == 2 {
			err = h.stats(data)
		} else {
			err = h.changePages(data, n == 0)
		}
		if err != nil {
			return err
		}
		if err := c.Release(0); err != nil {
			return err
		}
		if n == 2 {
			return nil
		}
	}
}

func (h *balloonHandler) changePages(data []byte, inflate bool) error {
	if len(data)%4 != 0 {
		return errors.New("balloon PFN buffer is not a multiple of 4 bytes")
	}
	pages := make([]uint32, len(data)/4)
	for i := range pages {
		pages[i] = binary.LittleEndian.Uint32(data[i*4:])
		if _, err := h.dev.MemAt(uint64(pages[i])*BalloonPageSize, BalloonPageSize); err != nil {
			return fmt.Errorf("invalid balloon PFN %d: %w", pages[i], err)
		}
	}
	return balloonPageRanges(pages, func(first uint32, count int) error {
		if inflate {
			if err := h.dev.Discard(uint64(first)*BalloonPageSize, count*BalloonPageSize); err != nil {
				return fmt.Errorf("discard balloon PFN %d: %w", first, err)
			}
		}
		h.dev.mu.Lock()
		for i := 0; i < count; i++ {
			p := first + uint32(i)
			if inflate {
				h.dev.pages[p] = struct{}{}
			} else {
				delete(h.dev.pages, p)
			}
		}
		h.dev.mu.Unlock()
		return nil
	})
}

func (h *balloonHandler) stats(data []byte) error {
	if len(data)%10 != 0 {
		return errors.New("balloon statistics are not packed 10-byte entries")
	}
	for len(data) != 0 {
		tag := binary.LittleEndian.Uint16(data)
		value := binary.LittleEndian.Uint64(data[2:])
		if tag == balloonStatAvailable && value != ^uint64(0) {
			if value > h.dev.MemorySize {
				return errors.New("balloon available memory exceeds configured RAM")
			}
			h.dev.mu.Lock()
			h.dev.available = value
			h.dev.updated = time.Now().UTC()
			h.dev.mu.Unlock()
		}
		data = data[10:]
	}
	return nil
}

func (h *balloonHandler) ResetQueues() error {
	h.once.Do(func() { close(h.stop) })
	h.wg.Wait()
	h.stop = make(chan struct{})
	h.once = sync.Once{}
	h.dev.mu.Lock()
	h.dev.target, h.dev.actual = 0, 0
	h.dev.ready, h.dev.available = false, 0
	h.dev.updated, h.dev.lastErr = time.Time{}, ""
	h.dev.pages = make(map[uint32]struct{})
	h.dev.mu.Unlock()
	return nil
}
func (h *balloonHandler) Close() error {
	h.once.Do(func() { close(h.stop) })
	h.wg.Wait()
	h.dev.mu.Lock()
	h.dev.ready = false
	h.dev.mu.Unlock()
	return nil
}

type balloonSnapshot struct {
	Version uint32
	Target  uint32
	Actual  uint32
	Pages   []uint32
}

func (h *balloonHandler) SnapshotHandlerState() []byte {
	h.dev.mu.Lock()
	defer h.dev.mu.Unlock()
	s := balloonSnapshot{Version: 1, Target: h.dev.target, Actual: h.dev.actual}
	for p := range h.dev.pages {
		s.Pages = append(s.Pages, p)
	}
	sort.Slice(s.Pages, func(i, j int) bool { return s.Pages[i] < s.Pages[j] })
	data, _ := json.Marshal(s)
	return data
}
func (h *balloonHandler) ValidateHandlerState(data []byte) error {
	var s balloonSnapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.Version != 1 || uint64(s.Target)*BalloonPageSize > h.dev.MemorySize-h.dev.Minimum ||
		uint64(s.Actual)*BalloonPageSize > h.dev.MemorySize || uint64(len(s.Pages))*BalloonPageSize > h.dev.MemorySize {
		return errors.New("invalid balloon snapshot counts")
	}
	for i, p := range s.Pages {
		if i > 0 && p <= s.Pages[i-1] {
			return errors.New("balloon snapshot PFNs are duplicated or unordered")
		}
		if _, err := h.dev.MemAt(uint64(p)*BalloonPageSize, BalloonPageSize); err != nil {
			return fmt.Errorf("invalid balloon snapshot PFN: %w", err)
		}
	}
	return nil
}
func (h *balloonHandler) RestoreHandlerState(data []byte) error {
	if err := h.ValidateHandlerState(data); err != nil {
		return err
	}
	var s balloonSnapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	h.dev.mu.Lock()
	h.dev.target, h.dev.actual = s.Target, s.Actual
	h.dev.available, h.dev.updated = 0, time.Time{}
	h.dev.pages = make(map[uint32]struct{}, len(s.Pages))
	for _, p := range s.Pages {
		h.dev.pages[p] = struct{}{}
	}
	h.dev.mu.Unlock()
	return h.dev.Reclaim()
}
