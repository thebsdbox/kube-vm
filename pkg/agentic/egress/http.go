package egress

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const maxHTTPHead = 64 << 10

func (f *Filter) handleHTTP(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	// Everything read from the client is captured so the upstream receives the
	// original bytes rather than a re-serialized request.
	var raw bytes.Buffer
	req, err := http.ReadRequest(bufio.NewReader(io.TeeReader(io.LimitReader(c, maxHTTPHead), &raw)))
	if err != nil {
		f.log.Debug("egress HTTP request unreadable", "error", err)
		return
	}
	host := req.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	up, allowed := f.connect(kindHTTP, host, "80")
	if up == nil {
		if allowed {
			writeHTTPError(c, "502 Bad Gateway", "kube-vm egress upstream unreachable\n")
		} else {
			writeHTTPError(c, "403 Forbidden", "kube-vm egress policy denied "+host+"\n")
		}
		return
	}
	defer f.untrack(up)
	_ = c.SetDeadline(time.Time{})
	if _, err := up.Write(raw.Bytes()); err != nil {
		return
	}
	splice(c, up)
}

func writeHTTPError(w io.Writer, status, body string) {
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, len(body), body)
}
