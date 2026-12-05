package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"kube-vm/pkg/guestconfig"
	"kube-vm/pkg/guestlog"
	"kube-vm/pkg/memorycrypt"
	"kube-vm/virtio"
	"kube-vm/vmconfig"
)

const consoleHistoryLimit = 500

type consoleHistory struct {
	lines   [][]byte
	partial []byte
}

func (h *consoleHistory) append(p []byte) {
	for len(p) > 0 {
		idx := bytes.IndexByte(p, '\n')
		if idx < 0 {
			h.partial = append(h.partial, p...)
			return
		}

		h.partial = append(h.partial, p[:idx+1]...)
		h.lines = append(h.lines, append([]byte(nil), h.partial...))
		if len(h.lines) > consoleHistoryLimit {
			over := len(h.lines) - consoleHistoryLimit
			copy(h.lines, h.lines[over:])
			h.lines = h.lines[:consoleHistoryLimit]
		}
		h.partial = h.partial[:0]
		p = p[idx+1:]
	}
}

func (h *consoleHistory) snapshot() []byte {
	size := len(h.partial)
	for _, line := range h.lines {
		size += len(line)
	}
	out := make([]byte, 0, size)
	for _, line := range h.lines {
		out = append(out, line...)
	}
	out = append(out, h.partial...)
	return out
}

// Handler exposes the operations that a VM server must implement.
type Handler interface {
	Status(uid string) string
	List() []VMSummary
	Examine(uid string) (VMDetails, error)
	Start(uid string, payload map[string]any) (string, error)
	Connect(uid string) error
	Pause(uid string) error
	Resume(uid string) error
	Save(uid string, path string) error
	Restore(uid string, path string) error
	Shutdown(uid string) error
}

// PauseOptions describes independently opt-in pause behavior.
type PauseOptions struct {
	ToDisk        bool `json:"to_disk"`
	WakeOnNetwork bool `json:"wake_on_network"`
	NoEncryption  bool `json:"no_encryption,omitempty"`
}

// ParsePauseOptions accepts only boolean option values; omitted options are false.
func ParsePauseOptions(payload map[string]any) (PauseOptions, error) {
	var opts PauseOptions
	for key, target := range map[string]*bool{"to_disk": &opts.ToDisk, "wake_on_network": &opts.WakeOnNetwork, "no_encryption": &opts.NoEncryption} {
		if value, present := payload[key]; present {
			b, ok := value.(bool)
			if !ok {
				return PauseOptions{}, fmt.Errorf("%s must be a boolean", key)
			}
			*target = b
		}
	}
	if opts.NoEncryption && !opts.ToDisk {
		return PauseOptions{}, errors.New("no_encryption requires to_disk")
	}
	return opts, nil
}

type pauseOptionsHandler interface {
	PauseWithOptions(uid string, options PauseOptions) error
}

// DiskResizeResult describes a grown copy-on-write disk.
type DiskResizeResult struct {
	UID           string `json:"uid"`
	Disk          int    `json:"disk"`
	Block         string `json:"block"`
	PreviousBytes int64  `json:"previous_bytes"`
	SizeBytes     int64  `json:"size_bytes"`
	// Live reports that a running guest was notified of the new capacity.
	Live bool `json:"live"`
}

// DiskResizeHandler grows a VM's writable copy-on-write disk. disk is a
// zero-based block index, or -1 to select the VM's only CoW disk.
type DiskResizeHandler interface {
	ResizeDisk(uid string, disk int, size int64) (DiskResizeResult, error)
}

// ParseDiskResizeOptions reads the optional zero-based "disk" block index
// (default -1, meaning the only CoW disk) and the required "size", given as a
// string such as "10G" or a number of bytes.
func ParseDiskResizeOptions(payload map[string]any) (disk int, size int64, err error) {
	disk = -1
	if value, present := payload["disk"]; present && value != nil {
		var n float64
		switch value := value.(type) {
		case float64:
			n = value
		case int:
			n = float64(value)
		default:
			return 0, 0, errors.New("disk must be a nonnegative block index")
		}
		if n < 0 || n != math.Trunc(n) || n > math.MaxInt32 {
			return 0, 0, errors.New("disk must be a nonnegative block index")
		}
		disk = int(n)
	}
	size, err = vmconfig.ParseDiskSizeValue(payload["size"])
	if err != nil {
		return 0, 0, fmt.Errorf("size: %w", err)
	}
	if size == 0 {
		return 0, 0, errors.New("size is required")
	}
	return disk, size, nil
}

// VMSummary describes a running VM instance.
type VMSummary struct {
	MemoryBalloon virtio.BalloonStatus `json:"memory_balloon"`
	UID           string               `json:"uid"`
	State         string               `json:"state"`
	IPAddress     string               `json:"ip_address,omitempty"`
	UptimeSec     int64                `json:"uptime_sec,omitempty"`
	BaseDisk      string               `json:"base_disk,omitempty"`
}

type VMNIC struct {
	Name      string `json:"name,omitempty"`
	Mode      string `json:"mode,omitempty"`
	RXPackets uint64 `json:"rx_packets,omitempty"`
	RXBytes   uint64 `json:"rx_bytes,omitempty"`
	TXPackets uint64 `json:"tx_packets,omitempty"`
	TXBytes   uint64 `json:"tx_bytes,omitempty"`
}

type VMNetworkInterface struct {
	virtio.NetworkConfig
	NATSubnet  string `json:"nat_subnet,omitempty"`
	NATGateway string `json:"nat_gateway,omitempty"`
	NATGuestIP string `json:"nat_guest_ip,omitempty"`
}

type VMDetails struct {
	MemoryBalloon       virtio.BalloonStatus `json:"memory_balloon"`
	ActivityTimeout     string               `json:"activity_timeout"`
	ActivityDiskTimeout string               `json:"activity_disk_timeout"`
	WakeOnNetwork       bool                 `json:"wake_on_network"`
	UID                 string               `json:"uid,omitempty"`
	State               string               `json:"state,omitempty"`
	StartedAt           string               `json:"started_at,omitempty"`
	UptimeSec           int64                `json:"uptime_sec,omitempty"`
	MemMiB              int                  `json:"mem_mib,omitempty"`
	NumCPU              int                  `json:"num_cpu,omitempty"`
	Firmware            string               `json:"firmware,omitempty"`
	Kernel              string               `json:"kernel,omitempty"`
	UKI                 string               `json:"uki,omitempty"`
	Initrd              string               `json:"initrd,omitempty"`
	ISO                 string               `json:"iso,omitempty"`
	Cmdline             string               `json:"cmdline,omitempty"`
	Tap                 string               `json:"tap,omitempty"`
	NAT                 bool                 `json:"nat,omitempty"`
	VhostNet            bool                 `json:"vhost_net,omitempty"`
	VSOCKCID            uint64               `json:"vsock_cid,omitempty"`
	VSOCKPort           uint32               `json:"vsock_port,omitempty"`
	NATSubnet           string               `json:"nat_subnet,omitempty"`
	NATGateway          string               `json:"nat_gateway,omitempty"`
	NATGuestIP          string               `json:"nat_guest_ip,omitempty"`
	SSHPrivateKey       string               `json:"ssh_private_key,omitempty"`
	SSHPublicKey        string               `json:"ssh_public_key,omitempty"`
	SSHUser             string               `json:"ssh_user,omitempty"`
	Block               []string             `json:"block,omitempty"`
	HostMemBytes        uint64               `json:"host_mem_bytes,omitempty"`
	HostCPUSec          float64              `json:"host_cpu_sec,omitempty"`
	HostCPUPct          float64              `json:"host_cpu_pct,omitempty"`
	LastError           string               `json:"last_error,omitempty"`
	NICs                []VMNIC              `json:"nics,omitempty"`
	NetworkInterfaces   []VMNetworkInterface `json:"network_interfaces,omitempty"`
	Storage             []virtio.BlockStats  `json:"storage,omitempty"`
	GuestConfig         *guestconfig.Config  `json:"guest_config,omitempty"`
	GuestConfigPort     uint32               `json:"guest_config_port,omitempty"`
}

// Request is a JSON request sent over the control socket.
type Request struct {
	Action  string         `json:"action"`
	Payload map[string]any `json:"payload,omitempty"`
}

// Response is sent back over the control socket.
type Response struct {
	MemoryKeys *memorycrypt.Status `json:"memory_keys,omitempty"`
	DiskResize *DiskResizeResult   `json:"disk_resize,omitempty"`
	InitLogs   *guestlog.Snapshot  `json:"init_logs,omitempty"`
	Stats      *StatsSnapshot      `json:"stats,omitempty"`
	Configs    []map[string]any    `json:"configs,omitempty"`
	Config     map[string]any      `json:"config,omitempty"`
	OK         bool                `json:"ok"`
	UID        string              `json:"uid,omitempty"`
	State      string              `json:"state,omitempty"`
	VMs        []VMSummary         `json:"vms,omitempty"`
	VM         *VMDetails          `json:"vm,omitempty"`
	Data       json.RawMessage     `json:"data,omitempty"`
	Message    string              `json:"message,omitempty"`
	Error      string              `json:"error,omitempty"`
}

// Dial sends a request to the server at socketPath and decodes the response.
func Dial(socketPath, action string, payload map[string]any) (Response, error) {
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()

	if err := json.NewEncoder(conn).Encode(Request{Action: action, Payload: payload}); err != nil {
		return Response{}, err
	}

	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, err
	}

	return resp, nil
}

// Serve accepts requests on a Unix socket and dispatches them to the handler.
func Serve(ctx context.Context, socketPath string, handler Handler) error {
	if socketPath == "" {
		return errors.New("control: socket path is empty")
	}

	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("control: remove existing socket %q: %w", socketPath, err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("control: listen %q: %w", socketPath, err)
	}

	if err := os.Chmod(socketPath, 0o660); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return fmt.Errorf("control: chmod %q: %w", socketPath, err)
	}

	go func() {
		<-ctx.Done()
		_ = ln.Close()
		_ = os.Remove(socketPath)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				return fmt.Errorf("control: accept: %w", err)
			}
		}

		go handleConn(conn, handler)
	}
}

func handleConn(conn net.Conn, handler Handler) {
	defer conn.Close()

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		slog.Warn("Control request rejected: invalid JSON", "error", err)
		_ = sendResponse(conn, Response{OK: false, Error: "invalid request"})
		return
	}

	uid := uidFromPayload(req.Payload)
	slog.Debug("Control request received", "action", req.Action, "vm", uid)
	resp := handleRequest(req, handler)
	if !resp.OK && resp.Error != "" && !strings.EqualFold(req.Action, "memory-keys") {
		slog.Warn("Control request failed", "action", req.Action, "vm", uid, "error", resp.Error)
	}
	_ = sendResponse(conn, resp)
}

func handleRequest(req Request, handler Handler) Response {
	action := strings.ToLower(req.Action)
	uid := uidFromPayload(req.Payload)

	switch action {
	case "memory-keys":
		operation, _ := req.Payload["operation"].(string)
		switch operation {
		case "status", "generate", "import", "activate":
		default:
			return Response{Error: "memory-keys operation must be status, generate, import, or activate"}
		}
		status, err := memorycrypt.Default.Manage(operation, req.Payload)
		if err != nil {
			// Key management errors may describe key material; log only the operation.
			if operation != "status" {
				slog.Warn("Memory key operation failed", "operation", operation)
			}
			return Response{Error: err.Error()}
		}
		if operation != "status" {
			slog.Info("Memory key operation completed", "operation", operation)
		}
		return Response{OK: true, MemoryKeys: &status}
	case "stats":
		provider, ok := handler.(interface{ Statistics() StatsSnapshot })
		if !ok {
			return Response{Error: "statistics are not supported by this daemon; upgrade kube-vm"}
		}
		snapshot := provider.Statistics()
		return Response{OK: true, Stats: &snapshot}
	case "agent":
		agents, ok := handler.(AgentHandler)
		if !ok {
			return Response{Error: "agentic sessions are not supported by this daemon; upgrade kube-vm"}
		}
		op, _ := req.Payload["op"].(string)
		actor, _ := req.Payload["actor"].(string)
		result, err := agents.Agent(actor, op, req.Payload)
		if err != nil {
			return Response{Error: err.Error()}
		}
		data, err := json.Marshal(result)
		if err != nil {
			return Response{Error: "agent response could not be encoded"}
		}
		return Response{OK: true, Data: data}
	case "configs-list", "config-save", "config-delete", "config-promote":
		catalog, ok := handler.(ConfigHandler)
		if !ok {
			return Response{Error: "configuration catalog is not supported by this daemon"}
		}
		switch action {
		case "configs-list":
			return Response{OK: true, Configs: catalog.Configs()}
		case "config-save":
			item, err := catalog.SaveConfig(req.Payload)
			if err != nil {
				return Response{Error: err.Error()}
			}
			return Response{OK: true, Config: item}
		case "config-promote":
			id, _ := req.Payload["id"].(string)
			item, err := catalog.PromoteConfig(id)
			if err != nil {
				return Response{Error: err.Error()}
			}
			return Response{OK: true, Config: item}
		default:
			id, _ := req.Payload["id"].(string)
			if err := catalog.DeleteConfig(id); err != nil {
				return Response{Error: err.Error()}
			}
			return Response{OK: true}
		}

	case "", "status":
		return Response{OK: true, UID: uid, State: handler.Status(uid), Message: "vm instance is available"}

	case "list":
		vms := handler.List()
		return Response{OK: true, VMs: vms, State: handler.Status(""), Message: "vm instances listed"}

	case "init-logs":
		return handleInitLogs(uid, req.Payload, handler)

	case "examine":
		vm, err := handler.Examine(uid)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: vm.UID, State: vm.State, VM: &vm, Message: "vm instance details"}

	case "start":
		startUID, err := handler.Start(uid, req.Payload)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: startUID, State: handler.Status(startUID), Message: "vm instance started"}

	case "connect":
		if err := handler.Connect(uid); err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid), Message: "connected to vm instance"}

	case "protect-memory":
		h, ok := handler.(interface{ ProtectMemory(string) error })
		if !ok {
			return Response{Error: "memory protection is not supported by this daemon; upgrade kube-vm"}
		}
		if err := h.ProtectMemory(uid); err != nil {
			return Response{Error: err.Error()}
		}
		return Response{OK: true, UID: uid}

	case "disk-resize":
		h, ok := handler.(DiskResizeHandler)
		if !ok {
			return Response{Error: "disk resizing is not supported by this daemon; upgrade kube-vm"}
		}
		if uid == "" {
			return Response{Error: "disk-resize action requires a uid"}
		}
		disk, size, err := ParseDiskResizeOptions(req.Payload)
		if err != nil {
			return Response{Error: err.Error()}
		}
		result, err := h.ResizeDisk(uid, disk, size)
		if err != nil {
			return Response{Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid), DiskResize: &result, Message: "vm disk resized"}

	case "pause":
		opts, err := ParsePauseOptions(req.Payload)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		if h, ok := handler.(pauseOptionsHandler); ok {
			err = h.PauseWithOptions(uid, opts)
		} else if opts.ToDisk || opts.WakeOnNetwork || opts.NoEncryption {
			err = errors.New("pause options not implemented")
		} else {
			err = handler.Pause(uid)
		}
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid), Message: "vm instance paused"}

	case "activity-timeout":
		if _, present := req.Payload["activity_timeout"]; !present {
			return Response{Error: "activity_timeout is required"}
		}
		options, err := ParseActivityOptions(req.Payload)
		if err != nil {
			return Response{Error: err.Error()}
		}
		if h, ok := handler.(activityOptionsHandler); ok {
			err = h.SetActivityOptions(uid, options)
		} else if h, ok := handler.(activityTimeoutHandler); ok && options.DiskTimeout == 0 && req.Payload["wake_on_network"] == nil {
			err = h.SetActivityTimeout(uid, options.Timeout)
		} else {
			return Response{Error: "activity timeout is not supported by this daemon"}
		}
		if err != nil {
			return Response{Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid)}

	case "resume":
		if err := handler.Resume(uid); err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid), Message: "vm instance resumed"}

	case "save":
		path := ""
		if req.Payload != nil {
			if p, ok := req.Payload["path"]; ok {
				if s, ok := p.(string); ok {
					path = s
				}
			}
		}
		if path == "" {
			return Response{OK: false, Error: "save action requires a path payload"}
		}
		opts, err := ParseSnapshotOptions(req.Payload)
		if err != nil {
			return Response{Error: err.Error()}
		}
		if h, ok := handler.(SaveOptionsHandler); ok {
			err = h.SaveWithOptions(uid, path, opts)
		} else if opts.NoEncryption {
			err = errors.New("save options not implemented")
		} else {
			err = handler.Save(uid, path)
		}
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid), Message: "vm state saved"}

	case "restore":
		path := ""
		if req.Payload != nil {
			if p, ok := req.Payload["path"]; ok {
				if s, ok := p.(string); ok {
					path = s
				}
			}
		}
		if path == "" {
			return Response{OK: false, Error: "restore action requires a path payload"}
		}
		opts, err := ParseSnapshotOptions(req.Payload)
		if err != nil {
			return Response{Error: err.Error()}
		}
		if h, ok := handler.(RestoreOptionsHandler); ok {
			err = h.RestoreWithOptions(uid, path, opts)
		} else if opts.NoEncryption {
			err = errors.New("restore options not implemented")
		} else {
			err = handler.Restore(uid, path)
		}
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: handler.Status(uid), Message: "vm state restored"}

	case "delete":
		if uid == "" {
			return Response{Error: "delete action requires a uid"}
		}
		h, ok := handler.(interface{ Delete(string) error })
		if !ok {
			return Response{Error: "VM deletion is not supported by this daemon; upgrade kube-vm"}
		}
		if err := h.Delete(uid); err != nil {
			return Response{Error: err.Error()}
		}
		return Response{OK: true, UID: uid, Message: "stopped VM deleted"}

	case "shutdown":
		if err := handler.Shutdown(uid); err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return Response{OK: true, UID: uid, State: "stopped", Message: "vm shutdown requested"}

	default:
		return Response{OK: false, Error: fmt.Sprintf("unknown action %q", req.Action)}
	}
}

// ConfigHandler exposes the same daemon-owned catalog as the web API. It is
// optional so handlers which only control a single VM remain compatible.
type ConfigHandler interface {
	Configs() []map[string]any
	SaveConfig(map[string]any) (map[string]any, error)
	DeleteConfig(string) error
	PromoteConfig(string) (map[string]any, error)
}

// AgentHandler serves agentic session operations. actor is the
// client-reported user and is advisory: socket permissions control access.
type AgentHandler interface {
	Agent(actor, op string, payload map[string]any) (any, error)
}

func uidFromPayload(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if uid, ok := payload["uid"]; ok {
		if s, ok := uid.(string); ok {
			return s
		}
	}
	return ""
}

func sendResponse(conn net.Conn, resp Response) error {
	enc := json.NewEncoder(conn)
	return enc.Encode(resp)
}

// ConsoleSession is a simple proxy for a VM console that can be attached over a Unix socket.
type ConsoleSession struct {
	mu      sync.Mutex
	cond    *sync.Cond
	writeMu sync.Mutex
	conns   []net.Conn
	active  net.Conn
	closed  bool
	dropped bool
	onClose func()
	history consoleHistory
	log     *slog.Logger
}

func NewConsoleSession() *ConsoleSession {
	s := &ConsoleSession{}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// SetLogger attaches a logger, typically scoped to the owning VM, for console
// attach and detach events.
func (s *ConsoleSession) SetLogger(log *slog.Logger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = log
}

func (s *ConsoleSession) logger() *slog.Logger {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loggerLocked()
}

func (s *ConsoleSession) loggerLocked() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

func (s *ConsoleSession) SetConn(conn net.Conn) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.conns = append(s.conns, conn)
	s.active = conn
	s.dropped = false
	history := s.history.snapshot()
	clients := len(s.conns)
	log := s.loggerLocked()
	s.cond.Broadcast()
	s.mu.Unlock()

	log.Info("Console client attached", "clients", clients)
	if len(history) == 0 {
		return
	}
	if _, err := writeAll(conn, history); err != nil && isConsoleConnError(err) {
		s.removeConn(conn)
		log.Info("Console client detached", "during", "history replay", "error", err)
		_ = conn.Close()
	}
}

func (s *ConsoleSession) SetOnClose(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onClose = fn
}

func (s *ConsoleSession) Close() error {
	s.writeMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.writeMu.Unlock()
		return nil
	}
	s.closed = true
	s.loggerLocked().Debug("Console session closing")
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
	s.active = nil
	fn := s.onClose
	s.onClose = nil
	s.cond.Broadcast()
	s.mu.Unlock()
	s.writeMu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (s *ConsoleSession) Read(p []byte) (int, error) {
	for {
		s.mu.Lock()
		for !s.closed && s.active == nil {
			s.cond.Wait()
		}
		if s.closed && s.active == nil {
			s.mu.Unlock()
			return 0, io.EOF
		}
		conn := s.active
		s.mu.Unlock()
		if conn != nil {
			n, err := conn.Read(p)
			if err != nil && (errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EBADF) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)) {
				s.removeConn(conn)
				s.logger().Info("Console client detached", "during", "read", "error", err)
				continue
			}
			return n, err
		}
	}
}

func (s *ConsoleSession) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, io.EOF
	}
	s.history.append(p)
	conns := append([]net.Conn(nil), s.conns...)
	if len(conns) == 0 {
		if !s.dropped {
			s.dropped = true
			s.loggerLocked().Debug("No console client attached; buffering console output")
		}
		s.mu.Unlock()
		return len(p), nil
	}
	s.mu.Unlock()

	failed := make([]net.Conn, 0)
	for _, conn := range conns {
		if _, err := writeAll(conn, p); err != nil {
			if isConsoleConnError(err) {
				failed = append(failed, conn)
				continue
			}
			return len(p), err
		}
	}
	for _, conn := range failed {
		s.removeConn(conn)
		_ = conn.Close()
		s.logger().Info("Console client detached", "during", "write")
	}
	return len(p), nil
}

func (s *ConsoleSession) removeConn(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := s.conns[:0]
	for _, current := range s.conns {
		if current != conn {
			filtered = append(filtered, current)
		}
	}
	s.conns = filtered
	if s.active == conn {
		s.active = nil
	}
	if len(s.conns) == 0 {
		s.dropped = false
	}
	s.cond.Broadcast()
}

func isConsoleConnError(err error) bool {
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, os.ErrClosed) ||
		errors.Is(err, syscall.EBADF) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET)
}

func writeAll(w io.Writer, p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n, err := w.Write(p[written:])
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func ServeConsole(ctx context.Context, socketPath string, session *ConsoleSession) error {
	if socketPath == "" {
		return errors.New("control: console socket path is empty")
	}

	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("control: remove existing console socket %q: %w", socketPath, err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("control: listen console socket %q: %w", socketPath, err)
	}

	if err := os.Chmod(socketPath, 0o660); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return fmt.Errorf("control: chmod console socket %q: %w", socketPath, err)
	}

	session.logger().Debug("Console server listening", "socket", socketPath)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
		_ = os.Remove(socketPath)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				return fmt.Errorf("control: accept console socket: %w", err)
			}
		}

		session.SetConn(conn)
		go func(c net.Conn) {
			<-ctx.Done()
			_ = c.Close()
		}(conn)
	}
}
