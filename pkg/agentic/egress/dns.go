package egress

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

const (
	dnsHeaderLen = 12
	dnsTimeout   = 3 * time.Second
	maxUDPQuery  = 4096
	maxDNSMsg    = 65535

	rcodeFormErr  = 1
	rcodeServFail = 2
	rcodeNXDomain = 3
	rcodeNotImp   = 4
)

var errDNSFormat = errors.New("malformed DNS query")

type dnsQuestion struct {
	name string
	end  int // offset just past QTYPE/QCLASS
}

// parseDNSQuery parses the single question of a DNS query.
func parseDNSQuery(msg []byte) (dnsQuestion, error) {
	if len(msg) < dnsHeaderLen || binary.BigEndian.Uint16(msg[4:]) != 1 {
		return dnsQuestion{}, errDNSFormat
	}
	var name strings.Builder
	off := dnsHeaderLen
	for {
		if off >= len(msg) {
			return dnsQuestion{}, errDNSFormat
		}
		l := int(msg[off])
		off++
		if l == 0 {
			break
		}
		// Compression pointers (0xC0) and reserved label types are invalid here.
		if l&0xC0 != 0 || off+l > len(msg) || name.Len()+l > maxNameLen {
			return dnsQuestion{}, errDNSFormat
		}
		label := msg[off : off+l]
		if bytes.IndexByte(label, '.') >= 0 {
			return dnsQuestion{}, errDNSFormat
		}
		if name.Len() > 0 {
			name.WriteByte('.')
		}
		name.Write(bytes.ToLower(label))
		off += l
	}
	if off+4 > len(msg) {
		return dnsQuestion{}, errDNSFormat
	}
	return dnsQuestion{name: name.String(), end: off + 4}, nil
}

// dnsReply builds a response with no records for query, echoing the question
// (msg[12:qEnd]) when qEnd > 12.
func dnsReply(msg []byte, qEnd int, rcode byte) []byte {
	r := make([]byte, qEnd)
	copy(r, msg[:qEnd])
	r[2] = 0x80 | msg[2]&0x79 // QR; keep opcode and RD; clear AA and TC
	r[3] = 0x80 | rcode       // RA
	var qd uint16
	if qEnd > dnsHeaderLen {
		qd = 1
	}
	binary.BigEndian.PutUint16(r[4:], qd)
	clear(r[6:dnsHeaderLen])
	return r
}

// handleDNS returns the response for query, or nil when it should be dropped.
func (f *Filter) handleDNS(query []byte, overTCP bool) []byte {
	if len(query) < dnsHeaderLen || query[2]&0x80 != 0 {
		return nil
	}
	q, err := parseDNSQuery(query)
	if err != nil {
		f.record(kindDNS, "", false, "malformed query")
		return dnsReply(query, dnsHeaderLen, rcodeFormErr)
	}
	if opcode := query[2] >> 3 & 0x0F; opcode != 0 {
		return dnsReply(query, q.end, rcodeNotImp)
	}
	ok, reason := f.currentPolicy().Allows(q.name)
	f.record(kindDNS, q.name, ok, reason)
	if !ok {
		return dnsReply(query, q.end, rcodeNXDomain)
	}
	resp, err := f.forwardDNS(query, overTCP)
	if err != nil {
		f.log.Warn("egress DNS upstreams failed", "name", q.name, "error", err)
		return dnsReply(query, q.end, rcodeServFail)
	}
	return resp
}

func (f *Filter) forwardDNS(query []byte, overTCP bool) ([]byte, error) {
	exchange := exchangeUDP
	if overTCP {
		exchange = exchangeTCP
	}
	var errs []error
	for _, up := range f.upstreams {
		resp, err := exchange(f.ctx, up, query)
		if err == nil {
			return resp, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func dialDNS(ctx context.Context, network, upstream string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, upstream)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(dnsTimeout))
	return c, nil
}

func exchangeUDP(ctx context.Context, upstream string, query []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	c, err := dialDNS(ctx, "udp", upstream)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err := c.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, maxDNSMsg)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		if isReplyTo(buf[:n], query) {
			return bytes.Clone(buf[:n]), nil
		}
	}
}

func exchangeTCP(ctx context.Context, upstream string, query []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	c, err := dialDNS(ctx, "tcp", upstream)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := writeDNSFrame(c, query); err != nil {
		return nil, err
	}
	resp, err := readDNSFrame(c)
	if err != nil {
		return nil, err
	}
	if !isReplyTo(resp, query) {
		return nil, errors.New("mismatched DNS response")
	}
	return resp, nil
}

func isReplyTo(resp, query []byte) bool {
	return len(resp) >= dnsHeaderLen && resp[0] == query[0] && resp[1] == query[1] && resp[2]&0x80 != 0
}

func readDNSFrame(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	msg := make([]byte, binary.BigEndian.Uint16(hdr[:]))
	if _, err := io.ReadFull(r, msg); err != nil {
		return nil, err
	}
	return msg, nil
}

func writeDNSFrame(w io.Writer, msg []byte) error {
	if len(msg) > maxDNSMsg {
		return errors.New("DNS message too large")
	}
	frame := make([]byte, 2+len(msg))
	binary.BigEndian.PutUint16(frame, uint16(len(msg)))
	copy(frame[2:], msg)
	_, err := w.Write(frame)
	return err
}

func (f *Filter) handleDNSTCP(c net.Conn) {
	for {
		_ = c.SetDeadline(time.Now().Add(ioTimeout))
		query, err := readDNSFrame(c)
		if err != nil {
			return
		}
		resp := f.handleDNS(query, true)
		if resp == nil {
			return
		}
		_ = c.SetDeadline(time.Now().Add(ioTimeout))
		if err := writeDNSFrame(c, resp); err != nil {
			return
		}
	}
}

func (f *Filter) serveDNSUDP() {
	defer f.wg.Done()
	buf := make([]byte, maxUDPQuery)
	for {
		n, addr, err := f.dnsUDP.ReadFrom(buf)
		if err != nil {
			if !f.acceptBackoff(kindDNS, err) {
				return
			}
			continue
		}
		select {
		case f.udpSem <- struct{}{}:
		default:
			f.log.Debug("egress DNS query dropped: too many in flight")
			continue
		}
		query := bytes.Clone(buf[:n])
		go func() {
			defer func() { <-f.udpSem }()
			defer f.recoverPanic(kindDNS)
			if resp := f.handleDNS(query, false); resp != nil {
				_, _ = f.dnsUDP.WriteTo(resp, addr)
			}
		}()
	}
}
