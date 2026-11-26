package egress

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"time"
)

const (
	recordTypeHandshake  = 22
	handshakeClientHello = 1
	maxRecordLen         = 1 << 14
	maxClientHello       = 16 << 10
	maxHelloBuffer       = maxClientHello + 1024 // slack for record headers
)

var (
	errNotClientHello = errors.New("not a TLS ClientHello")
	errHelloTooLarge  = errors.New("TLS ClientHello too large")
	errBadSNI         = errors.New("invalid TLS server_name")
)

func (f *Filter) handleTLS(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	hello, sni, err := readClientHello(c)
	if err != nil || sni == "" {
		if len(hello) > 0 {
			f.record(kindTLS, "", false, "ClientHello without SNI")
		}
		return
	}
	up, _ := f.connect(kindTLS, sni, "443")
	if up == nil {
		return
	}
	defer f.untrack(up)
	_ = c.SetDeadline(time.Time{})
	if _, err := up.Write(hello); err != nil {
		return
	}
	splice(c, up)
}

// readClientHello reads from r until a complete ClientHello has been buffered
// and returns all bytes read along with the SNI host name.
func readClientHello(r io.Reader) ([]byte, string, error) {
	buf := make([]byte, 0, 2048)
	for {
		sni, complete, err := parseClientHelloSNI(buf)
		if err != nil {
			return buf, "", err
		}
		if complete {
			return buf, sni, nil
		}
		if len(buf) >= maxHelloBuffer {
			return buf, "", errHelloTooLarge
		}
		if len(buf) == cap(buf) {
			buf = slices.Grow(buf, len(buf))
		}
		n, err := r.Read(buf[len(buf):min(cap(buf), maxHelloBuffer)])
		buf = buf[:len(buf)+n]
		if err != nil && n == 0 {
			return buf, "", err
		}
	}
}

// parseClientHelloSNI parses the TLS records in data. complete is false (with
// a nil error) when more data is needed. sni is "" when the ClientHello has no
// host_name server_name entry.
func parseClientHelloSNI(data []byte) (sni string, complete bool, err error) {
	var hs []byte
	for len(data) > 0 {
		if data[0] != recordTypeHandshake {
			return "", false, errNotClientHello
		}
		if len(data) < 5 {
			return "", false, nil
		}
		n := int(binary.BigEndian.Uint16(data[3:5]))
		if data[1] != 3 || n == 0 || n > maxRecordLen {
			return "", false, errNotClientHello
		}
		if len(data) < 5+n {
			return "", false, nil
		}
		hs = append(hs, data[5:5+n]...)
		data = data[5+n:]
		if hs[0] != handshakeClientHello {
			return "", false, errNotClientHello
		}
		if len(hs) < 4 {
			continue
		}
		mlen := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
		if mlen > maxClientHello {
			return "", false, errHelloTooLarge
		}
		if len(hs) >= 4+mlen {
			sni, err := helloServerName(hs[4 : 4+mlen])
			if err != nil {
				return "", false, err
			}
			return sni, true, nil
		}
	}
	return "", false, nil
}

func helloServerName(b []byte) (string, error) {
	if len(b) < 34 { // legacy_version + random
		return "", errNotClientHello
	}
	b = b[34:]
	var ok bool
	for _, lenBytes := range []int{1, 2, 1} { // session_id, cipher_suites, compression_methods
		if _, b, ok = readVec(b, lenBytes); !ok {
			return "", errNotClientHello
		}
	}
	if len(b) == 0 {
		return "", nil
	}
	exts, _, ok := readVec(b, 2)
	if !ok {
		return "", errNotClientHello
	}
	for len(exts) > 0 {
		if len(exts) < 4 {
			return "", errNotClientHello
		}
		typ := binary.BigEndian.Uint16(exts)
		var data []byte
		if data, exts, ok = readVec(exts[2:], 2); !ok {
			return "", errNotClientHello
		}
		if typ != 0 {
			continue
		}
		list, _, ok := readVec(data, 2)
		if !ok {
			return "", errNotClientHello
		}
		for len(list) > 0 {
			nameType := list[0]
			var name []byte
			if name, list, ok = readVec(list[1:], 2); !ok {
				return "", errNotClientHello
			}
			if nameType == 0 {
				return validSNI(name)
			}
		}
		return "", nil
	}
	return "", nil
}

func validSNI(name []byte) (string, error) {
	s := strings.TrimSuffix(strings.ToLower(string(name)), ".")
	if s == "" || !validHostname(s) {
		return "", errBadSNI
	}
	return s, nil
}

// readVec reads a vector with an n-byte big-endian length prefix.
func readVec(b []byte, n int) (vec, rest []byte, ok bool) {
	if len(b) < n {
		return nil, nil, false
	}
	l := 0
	for _, c := range b[:n] {
		l = l<<8 | int(c)
	}
	b = b[n:]
	if len(b) < l {
		return nil, nil, false
	}
	return b[:l], b[l:], true
}
