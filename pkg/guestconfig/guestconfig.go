// Package guestconfig defines the boot configuration that kube-vm serves to
// kube-vm-init over virtio-vsock.
//
// The kernel command line keeps working as before. When a VM is started with
// a guest configuration, kube-vm also appends ginit.config_port=N to the
// command line and answers every guest connection to host CID 2, port N with
// one JSON document (terminated by a newline) before closing the stream. The
// init overlays that document on the values parsed from /proc/cmdline, so it
// can configure networking (DHCP or static addresses), DNS, the hostname, the
// root device and the entrypoint it chroots into without long command lines.
//
// The service lives inside the kube-vm process: no host socket file is
// created, so other host users cannot replace the configuration.
package guestconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	// Version is the document version this package produces.
	Version = 1
	// DefaultPort is the host vsock port (CID 2) serving the configuration.
	DefaultPort = 1026
	// CmdlineKey tells kube-vm-init which host port to fetch from.
	CmdlineKey = "ginit.config_port"
	// MaxBytes bounds one encoded document, including its newline.
	MaxBytes = 64 << 10

	// ModeDHCP acquires an IPv4 lease on the interface.
	ModeDHCP = "dhcp"
	// ModeStatic assigns Addresses and an optional default Gateway.
	ModeStatic = "static"
	// ModeNone brings the interface up without assigning addresses.
	ModeNone = "none"

	maxInterfaces    = 16
	maxAddresses     = 16
	maxNameservers   = 3
	maxSearch        = 6
	maxSearchBytes   = 256
	maxEntrypoint    = 64
	maxEntrypointLen = 4096
	// maxEntrypoints bounds the fallback candidates in Entrypoints.
	maxEntrypoints = 8
	maxParams      = 32
	maxParamValue  = 256
	writeTimeout   = 5 * time.Second
)

// Config is the document served to the guest init.
type Config struct {
	// Version is the schema version; zero is normalized to Version.
	Version int `json:"version"`
	// Hostname is set in the guest and written to the new root's
	// /etc/hostname and /etc/hosts (the cmdline hostname= equivalent).
	Hostname string `json:"hostname,omitempty"`
	// Root is the block device mounted as the new root (newroot=).
	Root string `json:"root,omitempty"`
	// Entrypoint is the program and arguments executed inside the new root
	// (entrypoint=). Arguments are passed verbatim, without shell quoting.
	Entrypoint []string `json:"entrypoint,omitempty"`
	// Entrypoints are fallback commands tried in order when Entrypoint (or
	// the command line entrypoint=) cannot be executed, for example
	// [["/sbin/init"], ["/init"], ["/bin/sh"]]. The init execs the first
	// candidate the kernel accepts; it cannot detect a program that starts
	// and later exits.
	Entrypoints [][]string `json:"entrypoints,omitempty"`
	// Network replaces the cmdline dhcp=/dns= options when present.
	Network *Network `json:"network,omitempty"`
	// Params are additional init key/value options merged over the kernel
	// command line, for example ginit.vtpm or ginit.resize_root.
	Params map[string]string `json:"params,omitempty"`
}

// Network describes guest interface addressing and name resolution.
type Network struct {
	Interfaces  []Interface `json:"interfaces,omitempty"`
	Nameservers []string    `json:"nameservers,omitempty"`
	Search      []string    `json:"search,omitempty"`
}

// Interface configures one guest NIC, selected by MAC when set and otherwise
// by Name.
type Interface struct {
	Name string `json:"name,omitempty"`
	MAC  string `json:"mac,omitempty"`
	// Mode is ModeDHCP, ModeStatic or ModeNone.
	Mode string `json:"mode"`
	// Addresses are CIDR prefixes (for example 192.168.10.5/24); static only.
	Addresses []string `json:"addresses,omitempty"`
	// Gateway is the default route's next hop; static only.
	Gateway string `json:"gateway,omitempty"`
	// MTU is applied when nonzero.
	MTU int `json:"mtu,omitempty"`
}

var (
	ifaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)
	hostLabel        = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	paramKeyPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	// reservedParams have typed fields or are managed by the host.
	reservedParams = map[string]string{
		"hostname":          "use hostname",
		"newroot":           "use root",
		"entrypoint":        "use entrypoint",
		"ginit.entrypoints": "use entrypoints",
		"dns":               "use network.nameservers",
		"dhcp":              "use network.interfaces",
		"ip":                "use network.interfaces",
		CmdlineKey:          "it is managed by kube-vm",
		"ginit.log_port":    "it is managed by kube-vm",
		"ginit.vsock_port":  "it is managed by kube-vm",
	}
)

// FromPayload decodes an optional guest configuration from a control or web
// payload value: nil, a JSON object, or a string holding one. Unknown fields
// are rejected. The result is validated and normalized.
func FromPayload(value any) (*Config, error) {
	if value == nil {
		return nil, nil
	}
	var raw []byte
	switch v := value.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, nil
		}
		raw = []byte(v)
	case json.RawMessage:
		raw = v
	case []byte:
		raw = v
	default:
		var err error
		if raw, err = json.Marshal(v); err != nil {
			return nil, fmt.Errorf("guest_config: %w", err)
		}
	}
	return Decode(bytes.NewReader(raw))
}

// LoadFile reads and validates a guest configuration JSON file.
func LoadFile(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("guest_config: %w", err)
	}
	defer f.Close()
	return Decode(f)
}

// Decode reads exactly one JSON object, rejecting unknown fields, and
// returns it validated and normalized.
func Decode(r io.Reader) (*Config, error) {
	dec := json.NewDecoder(io.LimitReader(r, MaxBytes+1))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("guest_config must be a JSON object: %w", err)
	}
	if dec.More() {
		return nil, errors.New("guest_config must be one JSON object")
	}
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Normalize validates c in place, trimming values, canonicalizing modes, MAC
// and IP addresses, and filling the version.
func (c *Config) Normalize() error {
	if c == nil {
		return nil
	}
	if c.Version == 0 {
		c.Version = Version
	}
	if c.Version != Version {
		return fmt.Errorf("guest_config: unsupported version %d (supported: %d)", c.Version, Version)
	}
	c.Hostname = strings.TrimSpace(c.Hostname)
	if c.Hostname != "" && !validHostname(c.Hostname, 64) {
		return fmt.Errorf("guest_config: invalid hostname %q", c.Hostname)
	}
	c.Root = strings.TrimSpace(c.Root)
	if c.Root != "" && (!strings.HasPrefix(c.Root, "/") || path.Clean(c.Root) != c.Root || c.Root == "/" || hasSpaceOrControl(c.Root)) {
		return fmt.Errorf("guest_config: root must be an absolute device path such as /dev/vda, got %q", c.Root)
	}
	if err := validateEntrypoint(c.Entrypoint); err != nil {
		return err
	}
	if len(c.Entrypoint) == 0 {
		c.Entrypoint = nil
	}
	if len(c.Entrypoints) > maxEntrypoints {
		return fmt.Errorf("guest_config: at most %d fallback entrypoints are allowed", maxEntrypoints)
	}
	var fallbacks [][]string
	for _, argv := range c.Entrypoints {
		if len(argv) == 0 {
			continue
		}
		if err := validateEntrypoint(argv); err != nil {
			return err
		}
		fallbacks = append(fallbacks, argv)
	}
	c.Entrypoints = fallbacks
	if c.Network != nil {
		if err := c.Network.normalize(); err != nil {
			return err
		}
		if c.Network.Interfaces == nil && c.Network.Nameservers == nil && c.Network.Search == nil {
			c.Network = nil
		}
	}
	if err := validateParams(c.Params); err != nil {
		return err
	}
	if len(c.Params) == 0 {
		c.Params = nil
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("guest_config: %w", err)
	}
	if len(encoded)+1 > MaxBytes {
		return fmt.Errorf("guest_config: encoded document exceeds %d bytes", MaxBytes)
	}
	return nil
}

func validateEntrypoint(args []string) error {
	if len(args) == 0 {
		return nil
	}
	if len(args) > maxEntrypoint {
		return fmt.Errorf("guest_config: entrypoint has more than %d arguments", maxEntrypoint)
	}
	total := 0
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return errors.New("guest_config: entrypoint arguments must not contain NUL bytes")
		}
		total += len(arg) + 1
	}
	if total > maxEntrypointLen {
		return fmt.Errorf("guest_config: entrypoint exceeds %d bytes", maxEntrypointLen)
	}
	if !strings.HasPrefix(args[0], "/") || hasSpaceOrControl(args[0]) {
		return fmt.Errorf("guest_config: entrypoint program must be an absolute path, got %q", args[0])
	}
	return nil
}

func validateParams(params map[string]string) error {
	if len(params) > maxParams {
		return fmt.Errorf("guest_config: at most %d params are allowed", maxParams)
	}
	for key, value := range params {
		if !paramKeyPattern.MatchString(key) {
			return fmt.Errorf("guest_config: invalid param name %q", key)
		}
		if why, reserved := reservedParams[key]; reserved {
			return fmt.Errorf("guest_config: param %q is not allowed (%s)", key, why)
		}
		if len(value) > maxParamValue || hasControl(value) {
			return fmt.Errorf("guest_config: param %q value must be at most %d printable bytes", key, maxParamValue)
		}
	}
	return nil
}

func (n *Network) normalize() error {
	if len(n.Interfaces) > maxInterfaces {
		return fmt.Errorf("guest_config: at most %d network interfaces are allowed", maxInterfaces)
	}
	names, macs := map[string]bool{}, map[string]bool{}
	for i := range n.Interfaces {
		if err := n.Interfaces[i].normalize(); err != nil {
			return fmt.Errorf("guest_config: network interface %d: %w", i+1, err)
		}
		iface := n.Interfaces[i]
		if iface.Name != "" {
			if names[iface.Name] {
				return fmt.Errorf("guest_config: network interface %d duplicates name %q", i+1, iface.Name)
			}
			names[iface.Name] = true
		}
		if iface.MAC != "" {
			if macs[iface.MAC] {
				return fmt.Errorf("guest_config: network interface %d duplicates MAC %s", i+1, iface.MAC)
			}
			macs[iface.MAC] = true
		}
	}
	if len(n.Interfaces) == 0 {
		n.Interfaces = nil
	}
	if len(n.Nameservers) > maxNameservers {
		return fmt.Errorf("guest_config: at most %d nameservers are allowed", maxNameservers)
	}
	for i, server := range n.Nameservers {
		addr, err := netip.ParseAddr(strings.TrimSpace(server))
		if err != nil || addr.Zone() != "" {
			return fmt.Errorf("guest_config: invalid nameserver %q", server)
		}
		n.Nameservers[i] = addr.String()
	}
	if len(n.Nameservers) == 0 {
		n.Nameservers = nil
	}
	if len(n.Search) > maxSearch {
		return fmt.Errorf("guest_config: at most %d search domains are allowed", maxSearch)
	}
	total := 0
	for i, domain := range n.Search {
		domain = strings.TrimSuffix(strings.TrimSpace(domain), ".")
		if !validHostname(domain, 253) {
			return fmt.Errorf("guest_config: invalid search domain %q", n.Search[i])
		}
		n.Search[i] = domain
		total += len(domain) + 1
	}
	if total > maxSearchBytes {
		return fmt.Errorf("guest_config: search domains exceed %d bytes", maxSearchBytes)
	}
	if len(n.Search) == 0 {
		n.Search = nil
	}
	return nil
}

func (i *Interface) normalize() error {
	i.Name = strings.TrimSpace(i.Name)
	i.MAC = strings.TrimSpace(i.MAC)
	i.Mode = strings.ToLower(strings.TrimSpace(i.Mode))
	i.Gateway = strings.TrimSpace(i.Gateway)
	if i.Name == "" && i.MAC == "" {
		return errors.New("name or mac is required")
	}
	if i.Name != "" && (!ifaceNamePattern.MatchString(i.Name) || i.Name == "." || i.Name == "..") {
		return fmt.Errorf("invalid interface name %q", i.Name)
	}
	if i.MAC != "" {
		hw, err := net.ParseMAC(i.MAC)
		if err != nil || len(hw) != 6 {
			return fmt.Errorf("invalid MAC %q", i.MAC)
		}
		i.MAC = hw.String()
	}
	if i.MTU != 0 && (i.MTU < 68 || i.MTU > 65535) {
		return fmt.Errorf("mtu must be between 68 and 65535, got %d", i.MTU)
	}
	switch i.Mode {
	case ModeDHCP, ModeNone:
		if len(i.Addresses) != 0 || i.Gateway != "" {
			return fmt.Errorf("addresses and gateway require mode %q", ModeStatic)
		}
		i.Addresses = nil
		return nil
	case ModeStatic:
	default:
		return fmt.Errorf("mode must be %q, %q or %q, got %q", ModeDHCP, ModeStatic, ModeNone, i.Mode)
	}
	if len(i.Addresses) == 0 {
		return errors.New("static mode requires at least one address")
	}
	if len(i.Addresses) > maxAddresses {
		return fmt.Errorf("at most %d addresses are allowed", maxAddresses)
	}
	var v4, v6 bool
	for j, raw := range i.Addresses {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil || prefix.Addr().Zone() != "" || prefix.Addr().Is4In6() {
			return fmt.Errorf("invalid address %q (use CIDR notation such as 192.168.10.5/24)", raw)
		}
		v4 = v4 || prefix.Addr().Is4()
		v6 = v6 || prefix.Addr().Is6()
		i.Addresses[j] = prefix.String()
	}
	if i.Gateway != "" {
		gw, err := netip.ParseAddr(i.Gateway)
		if err != nil || gw.Zone() != "" || gw.Is4In6() {
			return fmt.Errorf("invalid gateway %q", i.Gateway)
		}
		if gw.Is4() && !v4 || gw.Is6() && !v6 {
			return fmt.Errorf("gateway %s has no address of the same family", gw)
		}
		i.Gateway = gw.String()
	}
	return nil
}

func validHostname(name string, max int) bool {
	if name == "" || len(name) > max {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

func hasSpaceOrControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
}

// Encode returns the newline-terminated document served to the guest.
func Encode(c *Config) ([]byte, error) {
	if c == nil {
		return nil, errors.New("guest_config: nil configuration")
	}
	clone := c.Clone()
	if err := clone.Normalize(); err != nil {
		return nil, err
	}
	doc, err := json.Marshal(clone)
	if err != nil {
		return nil, err
	}
	return append(doc, '\n'), nil
}

// Clone returns a deep copy of c.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := *c
	out.Entrypoint = append([]string(nil), c.Entrypoint...)
	if c.Entrypoints != nil {
		out.Entrypoints = make([][]string, len(c.Entrypoints))
		for i, argv := range c.Entrypoints {
			out.Entrypoints[i] = append([]string(nil), argv...)
		}
	}
	if c.Params != nil {
		out.Params = make(map[string]string, len(c.Params))
		for k, v := range c.Params {
			out.Params[k] = v
		}
	}
	if c.Network != nil {
		network := *c.Network
		network.Nameservers = append([]string(nil), c.Network.Nameservers...)
		network.Search = append([]string(nil), c.Network.Search...)
		if c.Network.Interfaces != nil {
			network.Interfaces = make([]Interface, len(c.Network.Interfaces))
			for i, iface := range c.Network.Interfaces {
				iface.Addresses = append([]string(nil), iface.Addresses...)
				network.Interfaces[i] = iface
			}
		}
		out.Network = &network
	}
	return &out
}

// HasStaticAddresses reports whether any interface assigns static
// addresses, which collide when one configuration starts several VMs.
func (c *Config) HasStaticAddresses() bool {
	if c == nil || c.Network == nil {
		return false
	}
	for _, iface := range c.Network.Interfaces {
		if iface.Mode == ModeStatic && len(iface.Addresses) > 0 {
			return true
		}
	}
	return false
}

// HasNonDHCPInterfaces reports whether any interface is configured with a
// mode other than DHCP.
func (c *Config) HasNonDHCPInterfaces() bool {
	if c == nil || c.Network == nil {
		return false
	}
	for _, iface := range c.Network.Interfaces {
		if iface.Mode != ModeDHCP {
			return true
		}
	}
	return false
}

// ForInstance returns a copy for one of several VMs started from the same
// configuration. A hostname gets "-suffix" appended to its first label so
// instances stay distinguishable; static addresses are rejected because
// every instance would claim them.
func (c *Config) ForInstance(suffix string) (*Config, error) {
	if c == nil {
		return nil, nil
	}
	if c.HasStaticAddresses() {
		return nil, errors.New("guest_config: static addresses cannot be shared by several VMs; configure each instance separately")
	}
	out := c.Clone()
	if out.Hostname != "" && suffix != "" {
		first, rest, _ := strings.Cut(out.Hostname, ".")
		out.Hostname = first + "-" + suffix
		if rest != "" {
			out.Hostname += "." + rest
		}
	}
	if err := out.Normalize(); err != nil {
		return nil, err
	}
	return out, nil
}

// Service returns a vsock host service that writes the encoded document to
// each guest connection and closes it. The guest may fetch it repeatedly.
func Service(c *Config) (func(net.Conn), error) {
	doc, err := Encode(c)
	if err != nil {
		return nil, err
	}
	return func(conn net.Conn) {
		defer conn.Close()
		_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		_, _ = conn.Write(doc)
	}, nil
}
