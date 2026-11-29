package webui

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/thebsdbox/kube-vm-builder/pkg/frontend"
	"github.com/thebsdbox/kube-vm-builder/pkg/protocol"
)

func builderEnabled(socket, token string) bool {
	return strings.TrimSpace(token) != "" && socket != "" && filepath.IsAbs(socket)
}

func builderUIHandler(socket, token string) http.Handler {
	assets := http.StripPrefix("/builder", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !frontend.ServeAsset(w, r, true) {
			http.NotFound(w, r)
		}
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !builderEnabled(socket, token) {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/builder" {
			http.Redirect(w, r, "/builder/", http.StatusMovedPermanently)
			return
		}
		assets.ServeHTTP(w, r)
	})
}

// Only the operator-selected Unix socket is reachable; neither request headers
// nor request paths can select a host, credential, or local file.
func builderHandler(socket, token string) http.Handler {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
		},
		ResponseHeaderTimeout: 30 * time.Second,
		DisableKeepAlives:     true,
	}
	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = &url.URL{Scheme: "http", Host: "builder", Path: strings.TrimPrefix(p.In.URL.Path, "/api/v1/builder")}
			p.Out.Host = "builder"
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del("X-Auth-Token")
			p.Out.Header.Del("Proxy-Authorization")
			p.Out.Header.Del("Cookie")
			p.Out.Header.Del("Origin")
			p.Out.Header.Del("Referer")
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Location")
			r.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "builder unavailable", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !builderEnabled(socket, token) {
			http.NotFound(w, r)
			return
		}
		// Do not use the VM console polling auth exception for builder requests.
		if !authorized(r, token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != r.Host || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/builder")
		valid := r.Method == http.MethodPost && path == "/api/operate"
		if r.Method == http.MethodGet && strings.HasPrefix(path, "/api/artifacts/") {
			_, valid = protocol.ArtifactBase(strings.TrimPrefix(path, "/api/artifacts/"))
		}
		if !valid || r.URL.RawPath != "" || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, protocol.MaxRequestBytes)
		proxy.ServeHTTP(w, r)
	})
}
