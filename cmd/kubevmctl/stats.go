package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/guptarohit/asciigraph"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"kube-vm/control"
	"kube-vm/virtio"
)

type statsMetric struct {
	name, title, unit string
	keys, labels []string
}

var statsMetrics = []statsMetric{
	{"cpu", "Host CPU", "%", []string{"cpu"}, []string{"Host CPU"}},
	{"memory", "Memory", "bytes", []string{"memory"}, []string{"Memory"}},
	{"network", "Network throughput", "bytes/s", []string{"rx", "tx"}, []string{"RX", "TX"}},
	{"packets", "Network packet rate", "packets/s", []string{"rxPackets", "txPackets"}, []string{"RX", "TX"}},
	{"throughput", "Storage throughput", "bytes/s", []string{"read", "write"}, []string{"Read", "Write"}},
	{"iops", "Storage IOPS", "ops/s", []string{"iops"}, []string{"Completed I/O"}},
	{"latency", "Storage average latency", "ms", []string{"latency"}, []string{"Average latency"}},
	{"pending", "Storage pending requests", "requests", []string{"pending"}, []string{"Pending"}},
	{"errors", "Storage errors / second", "errors/s", []string{"errors"}, []string{"Failed requests"}},
	{"runtime", "Daemon runtime", "count", []string{"goroutines", "objects"}, []string{"Go routines", "Heap objects"}},
	{"heap", "Daemon heap allocation", "bytes", []string{"heap"}, []string{"Heap alloc"}},
	{"balloon", "Guest memory balloon", "bytes", []string{"target", "actual", "available"}, []string{"Target", "Actual", "Available"}},
}

type statsPoint struct {
	label, identity string
	values map[string]float64
	latencyNS, latencyOps uint64
}

type statsSample struct {
	at time.Time
	snapshot control.StatsSnapshot
	points map[string]*statsPoint
}

type statsHistory struct {
	samples []statsSample
	limit int
	window time.Duration
}

func newStatsPoint(label, identity string) *statsPoint {
	return &statsPoint{label: label, identity: identity, values: make(map[string]float64)}
}

func (h *statsHistory) record(snapshot control.StatsSnapshot, at time.Time) {
	if len(h.samples) > 0 && !at.After(h.samples[len(h.samples)-1].at) { return }
	var previous *statsSample
	if len(h.samples) > 0 { previous = &h.samples[len(h.samples)-1] }
	sample := statsSample{at: at, snapshot: snapshot, points: make(map[string]*statsPoint)}
	d := snapshot.Daemon
	all := newStatsPoint("Server / all VMs", d.StartedAt)
	all.values = map[string]float64{"cpu": d.HostCPUPct, "memory": float64(d.RSSBytes), "goroutines": float64(d.GoRoutines), "objects": float64(d.HeapObjects), "heap": float64(d.HeapAllocBytes)}
	sample.points["all"] = all
	oldVMs := make(map[string]control.VMDetails)
	seconds := 0.0
	if previous != nil {
		seconds = at.Sub(previous.at).Seconds()
		for _, vm := range previous.snapshot.VMs { oldVMs[vm.UID] = vm }
	}
	for _, vm := range snapshot.VMs {
		key := "vm:" + vm.UID
		point := newStatsPoint("VM " + vm.UID, vm.StartedAt)
		point.values["cpu"], point.values["memory"] = vm.HostCPUPct, float64(vm.HostMemBytes)
		b := vm.MemoryBalloon
		if b.Enabled && b.Ready && b.Error == "" {
			point.values["target"], point.values["actual"] = float64(b.TargetMemory), float64(b.ActualMemory)
			if !b.StatsUpdatedAt.IsZero() && at.Sub(b.StatsUpdatedAt) >= 0 && at.Sub(b.StatsUpdatedAt) < 15*time.Second { point.values["available"] = float64(b.AvailableMemory) }
		}
		sample.points[key] = point
		old, exists := oldVMs[vm.UID]
		valid := exists && old.StartedAt == vm.StartedAt && seconds > 0 && seconds <= 20
		for i, nic := range vm.NICs {
			p := newStatsPoint(fmt.Sprintf("VM %s / NIC %d: %s (%s)", vm.UID, i+1, nic.Name, nic.Mode), vm.StartedAt+"/"+nic.Name+"/"+nic.Mode)
			if valid && i < len(old.NICs) {
				o := old.NICs[i]
				if nic.Name == o.Name && nic.Mode == o.Mode && nic.RXBytes >= o.RXBytes && nic.TXBytes >= o.TXBytes && nic.RXPackets >= o.RXPackets && nic.TXPackets >= o.TXPackets {
					p.values["rx"], p.values["tx"] = float64(nic.RXBytes-o.RXBytes)/seconds, float64(nic.TXBytes-o.TXBytes)/seconds
					p.values["rxPackets"], p.values["txPackets"] = float64(nic.RXPackets-o.RXPackets)/seconds, float64(nic.TXPackets-o.TXPackets)/seconds
				}
			}
			sample.points[fmt.Sprintf("%s:nic:%d", key, i)] = p
			mergeStatsPoint(point, p); mergeStatsPoint(all, p)
		}
		for i, disk := range vm.Storage {
			p := newStatsPoint(fmt.Sprintf("VM %s / disk %d: %s", vm.UID, i+1, disk.Spec), vm.StartedAt+"/"+disk.Spec)
			p.values["pending"] = math.Max(0, float64(disk.InFlight))
			if valid && i < len(old.Storage) {
				o := old.Storage[i]
				if disk.Spec == o.Spec && disk.ReadBytes >= o.ReadBytes && disk.WriteBytes >= o.WriteBytes && disk.CompletedOps >= o.CompletedOps && disk.Errors >= o.Errors && disk.IOTimeNS >= o.IOTimeNS {
					p.values["read"], p.values["write"] = float64(disk.ReadBytes-o.ReadBytes)/seconds, float64(disk.WriteBytes-o.WriteBytes)/seconds
					p.values["iops"], p.values["errors"] = float64(disk.CompletedOps-o.CompletedOps)/seconds, float64(disk.Errors-o.Errors)/seconds
					p.latencyNS, p.latencyOps = disk.IOTimeNS-o.IOTimeNS, disk.CompletedOps-o.CompletedOps
					p.values["latency"] = 0
					if p.latencyOps > 0 { p.values["latency"] = float64(p.latencyNS)/float64(p.latencyOps)/1e6 }
				}
			}
			sample.points[fmt.Sprintf("%s:disk:%d", key, i)] = p
			mergeStatsPoint(point, p); mergeStatsPoint(all, p)
		}
	}
	h.samples = append(h.samples, sample)
	for len(h.samples) > 1 && ((h.limit > 0 && len(h.samples) > h.limit) || (h.window > 0 && at.Sub(h.samples[0].at) > h.window)) { h.samples = h.samples[1:] }
}

func mergeStatsPoint(target, p *statsPoint) {
	for _, k := range []string{"read", "write", "iops", "errors", "pending", "rx", "tx", "rxPackets", "txPackets"} {
		if v, ok := p.values[k]; ok { target.values[k] += v }
	}
	if _, ok := p.values["latency"]; ok {
		target.latencyNS += p.latencyNS; target.latencyOps += p.latencyOps
		target.values["latency"] = 0
		if target.latencyOps > 0 { target.values["latency"] = float64(target.latencyNS)/float64(target.latencyOps)/1e6 }
	}
}

func fetchStats() (control.StatsSnapshot, error) {
	resp, err := controlDial(socketPath, "stats", nil)
	if err != nil { return control.StatsSnapshot{}, err }
	if !resp.OK { return control.StatsSnapshot{}, fmt.Errorf("daemon statistics: %s", resp.Error) }
	if resp.Stats == nil { return control.StatsSnapshot{}, fmt.Errorf("daemon returned no statistics snapshot") }
	return *resp.Stats, nil
}

func newStatsCmd() *cobra.Command {
	var interval, window time.Duration
	var history, samples, width, height int
	var once, watch, sources bool
	var source, metric string
	cmd := &cobra.Command{
		Use: "stats [uid]", Short: "Live statistics dashboard with web-style utilization history",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if interval <= 0 || window <= 0 || history < 2 || samples < 0 || width < 0 || (width > 0 && width < 30) || height < 2 || height > 30 { return fmt.Errorf("invalid statistics options: positive interval/window, history >= 2, samples >= 0, width >= 30 (or 0), height 2..30 required") }
			if once && watch { return fmt.Errorf("--once and --watch cannot be combined") }
			metrics, err := selectStatsMetrics(metric)
			if err != nil { return err }
			out := cmd.OutOrStdout()
			tty := false
			if f, ok := out.(*os.File); ok { tty = term.IsTerminal(int(f.Fd())) }
			live := (tty || watch || samples > 1) && !once && !sources
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			h := statsHistory{limit: history, window: window}
			target := uid
			if len(args) > 0 { target = args[0] }
			selected := source
			if selected != "all" && target != "" { return fmt.Errorf("use either a VM UID or --source, not both") }
			alternate := false
			defer func() { if alternate { fmt.Fprint(out, "\x1b[?25h\x1b[?1049l") } }()
			var keys <-chan byte
			var closeKeyboard func()
			page := 0
			defer func() { if closeKeyboard != nil { closeKeyboard() } }()
			for count := 0; ; count++ {
				if ctx.Err() != nil { return nil }
				snapshot, err := fetchStats()
				if err != nil { return err }
				if count == 0 && target != "" {
					matches := []string{}
					for _, vm := range snapshot.VMs { if vm.UID == target { matches = []string{vm.UID}; break }; if strings.HasPrefix(vm.UID, target) { matches = append(matches, vm.UID) } }
					if len(matches) != 1 { return fmt.Errorf("VM UID %q must match exactly one VM (matched %d)", target, len(matches)) }
					selected = "vm:" + matches[0]
				}
				h.record(snapshot, time.Now())
				if sources {
					keys := []string{}; for key := range h.samples[0].points { keys = append(keys, key) }; sort.Strings(keys)
					for _, key := range keys { fmt.Fprintf(out, "%s\t%s\n", key, statsText(h.samples[0].points[key].label)) }; return nil
				}
				if count == 0 && h.samples[0].points[selected] == nil { return fmt.Errorf("unknown statistics source %q; use --sources", selected) }
				columns, rows := width, 40
				if columns == 0 { columns = 100 }
				if f, ok := out.(*os.File); ok && tty { if w, r, e := term.GetSize(int(f.Fd())); e == nil { if width == 0 { columns = w }; rows = r } }
				if live && tty && count == 0 && cmd.InOrStdin() == os.Stdin { keys, closeKeyboard = statsKeyboard(ctx) }
				visible := metrics
				pages := 1
				if live && tty {
					filtered := []statsMetric{}
					for _, m := range metrics { if selected != "all" && (m.name == "runtime" || m.name == "heap") { continue }; if selected == "all" && m.name == "balloon" { continue }; filtered = append(filtered, m) }
					perPage := maxStatsInt(1, (rows-13)/(height+8))
					if columns >= 110 { perPage *= 2 }
					pages = maxStatsInt(1, (len(filtered)+perPage-1)/perPage)
					page = (page%pages+pages)%pages
					start := page*perPage; end := start+perPage; if end > len(filtered) { end = len(filtered) }
					visible = filtered[start:end]
				}
				// Leave a row for navigation and a row for the cursor to avoid scrolling.
				frame := renderStatsDashboard(&h, selected, visible, columns, height, live && tty, rows-2)
				if live && tty { frame += fmt.Sprintf("Page %d/%d | n/p: graphs  s: next source  q/Ctrl+C: quit\n", page+1, pages) }
				if closeKeyboard != nil { frame = strings.ReplaceAll(frame, "\n", "\r\n") }
				if live && tty {
					if !alternate { fmt.Fprint(out, "\x1b[?1049h\x1b[?25l"); alternate = true }
					fmt.Fprint(out, "\x1b[H\x1b[2J")
				}
				if _, err := io.WriteString(out, frame); err != nil { return err }
				if !live || (samples > 0 && count+1 >= samples) { return nil }
				timer := time.NewTimer(interval)
				select {
				case <-ctx.Done(): timer.Stop(); return nil
				case key := <-keys:
					timer.Stop()
					// Navigation uses the same timed-history model as normal refreshes.
					switch key {
					case 'q', 3: return nil
					case 'n', ' ': page++
					case 'p': page--
					case 's':
						sourceKeys := []string{}; for key := range h.samples[len(h.samples)-1].points { sourceKeys = append(sourceKeys, key) }; sort.Strings(sourceKeys)
						for i, key := range sourceKeys { if key == selected { selected = sourceKeys[(i+1)%len(sourceKeys)]; break } }; page = 0
					}
				case <-timer.C:
				}
			}
		},
	}
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "refresh interval (web dashboard default: 5s)")
	cmd.Flags().DurationVar(&window, "window", 15*time.Minute, "history time window")
	cmd.Flags().IntVar(&history, "history", 720, "maximum retained live samples")
	cmd.Flags().IntVar(&samples, "samples", 0, "exit after this many refreshes; 0 watches indefinitely in a terminal")
	cmd.Flags().BoolVar(&once, "once", false, "print one snapshot without terminal control codes")
	cmd.Flags().BoolVar(&watch, "watch", false, "keep refreshing even when output is redirected")
	cmd.Flags().BoolVar(&sources, "sources", false, "list fleet, VM, disk and NIC source identifiers")
	cmd.Flags().StringVar(&source, "source", "all", "history source: all, vm:UID, vm:UID:disk:INDEX, vm:UID:nic:INDEX")
	cmd.Flags().StringVar(&metric, "metric", "all", "comma-separated metrics: cpu,memory,network,packets,throughput,iops,latency,pending,errors,runtime,heap,balloon")
	cmd.Flags().IntVar(&width, "width", 0, "dashboard width; 0 detects terminal size")
	cmd.Flags().IntVar(&height, "height", 4, "line graph height")
	return cmd
}

func selectStatsMetrics(names string) ([]statsMetric, error) {
	if names == "all" { return statsMetrics, nil }
	result := []statsMetric{}
	for _, name := range strings.Split(names, ",") {
		found := false
		for _, m := range statsMetrics { if m.name == strings.TrimSpace(name) { result = append(result, m); found = true; break } }
		if !found { return nil, fmt.Errorf("unknown statistics metric %q", name) }
	}
	return result, nil
}

func statsText(s string) string {
	return strings.Map(func(r rune) rune { if unicode.IsControl(r) { return ' ' }; return r }, s)
}

func statsBytes(value float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for value >= 1024 && i < len(units)-1 { value /= 1024; i++ }
	return fmt.Sprintf("%.1f %s", value, units[i])
}

func statsValue(v float64, unit string) string {
	if math.IsNaN(v) || math.IsInf(v, 0) { return "n/a" }
	if unit == "bytes" { return statsBytes(v) }
	if unit == "bytes/s" { return statsBytes(v) + "/s" }
	return fmt.Sprintf("%.1f %s", v, unit)
}

func renderStatsChart(h *statsHistory, source string, metric statsMetric, width, height int, color bool) string {
	data := make([][]float64, len(metric.keys))
	latest := h.samples[len(h.samples)-1]
	current := latest.points[source]
	any := false
	for i, key := range metric.keys {
		for _, sample := range h.samples {
			v := math.NaN()
			if p := sample.points[source]; p != nil && current != nil && p.identity == current.identity { if value, ok := p.values[key]; ok && !math.IsNaN(value) && !math.IsInf(value, 0) { v = value; any = true } }
			data[i] = append(data[i], v)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n", metric.title)
	for i, key := range metric.keys {
		v := math.NaN(); if current != nil { if n, ok := current.values[key]; ok { v = n } }
		if i > 0 { out.WriteString(" | ") }; fmt.Fprintf(&out, "%s: %s", metric.labels[i], statsValue(v, metric.unit))
	}
	out.WriteString("\n")
	if !any { out.WriteString("  Waiting for samples / metric unavailable\n"); return out.String() }
	// One snapshot is a point, not an invented history. PlotMany supports NaN gaps.
	opts := []asciigraph.Option{asciigraph.Height(height), asciigraph.LowerBound(0), asciigraph.Precision(1), asciigraph.SeriesLegends(metric.labels...), asciigraph.YAxisValueFormatter(func(v float64) string { return statsValue(v, metric.unit) })}
	if len(h.samples) > 1 { opts = append(opts, asciigraph.Width(maxStatsInt(10, width-22))) }
	if metric.unit == "%" { opts = append(opts, asciigraph.UpperBound(100)) }
	if color { opts = append(opts, asciigraph.SeriesColors(asciigraph.Cyan, asciigraph.Yellow, asciigraph.Green)) }
	if !color { opts = append(opts, asciigraph.SeriesChars(asciigraph.DefaultCharSet, asciigraph.CreateCharSet("+"), asciigraph.CreateCharSet("*"))) }
	plot := asciigraph.PlotMany(data, opts...)
	// Legends always emit an SGR reset, even without series colours.
	if !color { plot = statsStripANSI(plot) }
	out.WriteString(plot); out.WriteString("\n")
	fmt.Fprintf(&out, "  %s -> %s (%d samples)\n", h.samples[0].at.Format("15:04:05"), latest.at.Format("15:04:05"), len(h.samples))
	return out.String()
}

func maxStatsInt(a, b int) int { if a > b { return a }; return b }

func renderStatsDashboard(h *statsHistory, source string, metrics []statsMetric, width, height int, color bool, terminalRows ...int) string {
	latest := h.samples[len(h.samples)-1]; d := latest.snapshot.Daemon
	var out strings.Builder
	fmt.Fprintf(&out, "KUBE-VM  |  STATISTICS  |  %s\n", latest.at.Format("15:04:05"))
	fmt.Fprintf(&out, "State: %s  Uptime: %s  VMs: %d  Global CPU: %.1f%%\n", statsText(d.State), (time.Duration(d.UptimeSec)*time.Second).String(), d.VMTotal, d.HostCPUPct)
	fmt.Fprintf(&out, "Daemon RSS: %s  Go routines: %d  Heap: %s  Objects: %d\n", statsBytes(float64(d.RSSBytes)), d.GoRoutines, statsBytes(float64(d.HeapAllocBytes)), d.HeapObjects)
	label := source; if p := latest.points[source]; p != nil { label = p.label }
	fmt.Fprintf(&out, "History: %s  |  window %s  |  Ctrl+C to exit\n\n", statsText(label), h.window)
	// Sources and metrics mirror the web history explorer; two columns on wide screens.
	panelWidth := width; columns := 1
	if width >= 110 { columns = 2; panelWidth = (width-3)/2 }
	panels := []string{}
	for _, m := range metrics {
		if source != "all" && (m.name == "runtime" || m.name == "heap") { continue }
		if m.name == "balloon" && source == "all" { continue }
		panels = append(panels, renderStatsChart(h, source, m, panelWidth, height, color))
	}
	for i := 0; i < len(panels); i += columns {
		if columns == 1 || i+1 >= len(panels) { out.WriteString(panels[i]); out.WriteString("\n"); continue }
		a, b := strings.Split(strings.TrimRight(panels[i], "\n"), "\n"), strings.Split(strings.TrimRight(panels[i+1], "\n"), "\n")
		for row := 0; row < maxStatsInt(len(a), len(b)); row++ {
			left, right := "", ""; if row < len(a) { left = a[row] }; if row < len(b) { right = b[row] }
			fmt.Fprintf(&out, "%s%s | %s\n", left, strings.Repeat(" ", maxStatsInt(0, panelWidth-statsVisibleWidth(left))), right)
		}; out.WriteString("\n")
	}
	out.WriteString("INSTANCES\n")
	var table strings.Builder
	tw := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "UID\tSTATE\tvCPU\tCPU\tMEMORY\tUPTIME\tGUEST IP")
	for _, vm := range latest.snapshot.VMs {
		if source != "all" && source != "vm:"+vm.UID && !strings.HasPrefix(source, "vm:"+vm.UID+":") { continue }
		fmt.Fprintf(tw, "%s\t%s\t%d\t%.1f%%\t%s\t%ds\t%s\n", statsText(vm.UID), statsText(vm.State), vm.NumCPU, vm.HostCPUPct, statsBytes(float64(vm.HostMemBytes)), vm.UptimeSec, statsText(vm.NATGuestIP))
	}; tw.Flush()
	formattedTable := colorInstanceStates(table.String(), color)
	if color && len(terminalRows) > 0 {
		remaining := terminalRows[0] - statsScreenRows(out.String(), width)
		lines := strings.Split(strings.TrimSuffix(formattedTable, "\n"), "\n")
		for i, line := range lines {
			cost := statsScreenRows(line+"\n", width)
			// Reserve an overflow notice only if more table rows remain.
			reserve := 0
			if i+1 < len(lines) { reserve = 1 }
			if cost+reserve > remaining {
				if remaining > 0 {
					missing := len(lines)-i
					if i == 0 { missing-- } // The column header is not an instance.
					fmt.Fprintf(&out, "... %d more; use --once\n", missing)
				}
				break
			}
			out.WriteString(line+"\n")
			remaining -= cost
		}
	} else {
		out.WriteString(formattedTable)
	}
	if len(latest.snapshot.VMs) == 0 { out.WriteString("No VMs; daemon statistics remain live.\n") }
	for _, vm := range latest.snapshot.VMs {
		if color { break } // Device details remain available in the plain snapshot view.
		if source == "all" || (source != "vm:"+vm.UID && !strings.HasPrefix(source, "vm:"+vm.UID+":")) { continue }
		b := vm.MemoryBalloon
		if b.Enabled { fmt.Fprintf(&out, "Balloon: ready=%t min=%s target=%s actual=%s available=%s updated=%s error=%s\n", b.Ready, statsBytes(float64(b.MinMemory)), statsBytes(float64(b.TargetMemory)), statsBytes(float64(b.ActualMemory)), statsBytes(float64(b.AvailableMemory)), b.StatsUpdatedAt.Format(time.RFC3339), statsText(b.Error)) }
		for _, n := range vm.NICs { fmt.Fprintf(&out, "NIC %s (%s): RX %s / %d packets | TX %s / %d packets\n", statsText(n.Name), statsText(n.Mode), statsBytes(float64(n.RXBytes)), n.RXPackets, statsBytes(float64(n.TXBytes)), n.TXPackets) }
		for i, disk := range vm.Storage { renderStatsDisk(&out, i, disk) }
		if vm.LastError != "" { fmt.Fprintf(&out, "VM error: %s\n", statsText(vm.LastError)) }
	}
	return out.String()
}

func renderStatsDisk(w io.Writer, index int, d virtio.BlockStats) {
	avg := 0.0; if d.CompletedOps > 0 { avg = float64(d.IOTimeNS)/float64(d.CompletedOps)/1e6 }
	fmt.Fprintf(w, "Disk %d (%s, read-only=%t, capacity=%s): read=%s/%d ops write=%s/%d ops flush=%d pending=%d errors=%d latency avg=%.2fms max=%.2fms\n", index+1, statsText(d.Spec), d.ReadOnly, statsBytes(float64(d.CapacityBytes)), statsBytes(float64(d.ReadBytes)), d.ReadOps, statsBytes(float64(d.WriteBytes)), d.WriteOps, d.FlushOps, d.InFlight, d.Errors, avg, float64(d.MaxIOTimeNS)/1e6)
}

// Count physical terminal rows, including wrapping and blank lines.
func statsScreenRows(text string, width int) int {
	if text == "" { return 0 }
	rows := 0
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		rows += maxStatsInt(1, (statsVisibleWidth(line)+maxStatsInt(1, width)-1)/maxStatsInt(1, width))
	}
	return rows
}

func statsVisibleWidth(s string) int {
	// ANSI sequences from series colours occupy no terminal columns.
	return utf8.RuneCountInString(statsStripANSI(s))
}

func statsStripANSI(s string) string {
	var plain bytes.Buffer
	for i := 0; i < len(s); {
		if s[i] == 27 && i+1 < len(s) && s[i+1] == '[' { i += 2; for i < len(s) && !(s[i] >= '@' && s[i] <= '~') { i++ }; if i < len(s) { i++ }; continue }
		r, n := utf8.DecodeRuneInString(s[i:]); plain.WriteRune(r); i += n
	}
	return plain.String()
}

// A separate terminal descriptor lets cleanup interrupt the keyboard reader.
func statsKeyboard(ctx context.Context) (<-chan byte, func()) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil { return nil, nil }
	state, err := term.MakeRaw(int(f.Fd()))
	if err != nil { f.Close(); return nil, nil }
	keys := make(chan byte, 1)
	go func() {
		var buf [1]byte
		for { if _, err := f.Read(buf[:]); err != nil { return }; select { case keys <- buf[0]: case <-ctx.Done(): return } }
	}()
	return keys, func() { term.Restore(int(f.Fd()), state); f.Close() }
}