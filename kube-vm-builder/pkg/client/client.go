// Package client contains no Docker or mounting dependencies.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kube-vm-builder/pkg/protocol"
)

type Client struct {
	http      *http.Client
	transport *http.Transport
}

func New(socket string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", socket)
		},
		ResponseHeaderTimeout: 30 * time.Second,
	}
	return &Client{http: &http.Client{Transport: transport}, transport: transport}
}
func (c *Client) Close() { c.transport.CloseIdleConnections() }

func (c *Client) Operate(ctx context.Context, request protocol.Request, log io.Writer) (protocol.Event, error) {
	var result protocol.Event
	body, err := json.Marshal(request)
	if err != nil {
		return result, err
	}
	if len(body) > protocol.MaxRequestBytes {
		return result, fmt.Errorf("request exceeds 1 MiB limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://builder/api/operate", bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return result, fmt.Errorf("builder HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	terminal := false
	for scanner.Scan() {
		var event protocol.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return result, fmt.Errorf("invalid builder event: %w", err)
		}
		if terminal {
			return result, fmt.Errorf("unexpected event after terminal result")
		}
		switch event.Type {
		case "log":
			if log != nil {
				if _, err := io.WriteString(log, event.Message); err != nil {
					return result, err
				}
			}
		case "result":
			result = event
			terminal = true
		case "error":
			return result, fmt.Errorf("builder: %s", event.Message)
		default:
			return result, fmt.Errorf("unknown builder event")
		}
	}
	if err := scanner.Err(); err != nil {
		return result, err
	}
	if !terminal {
		return result, fmt.Errorf("builder stream ended without a terminal result")
	}
	return result, nil
}

// Download writes only on the client, refuses overwrites, and removes partial files.
func (c *Client) Download(ctx context.Context, name, directory string) (err error) {
	if _, valid := protocol.ArtifactBase(name); !valid {
		return fmt.Errorf("invalid artifact name")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://builder/api/artifacts/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("artifact download: HTTP %d", res.StatusCode)
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	path := filepath.Join(directory, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	if _, err = io.Copy(f, res.Body); err != nil {
		return err
	}
	return f.Sync()
}
