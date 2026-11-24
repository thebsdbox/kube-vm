package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

//go:embed static
var staticFiles embed.FS

// uiContentSecurityPolicy restricts the single-page application to same-origin
// scripts, styles and frames (guest web ports are proxied under /vm-port/).
const uiContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'self'"

func staticAsset(name string) ([]byte, error) {
	return staticFiles.ReadFile(path.Join("static", name))
}

func setUIHeaders(w http.ResponseWriter, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
}

// renderIndex injects server capabilities into the application shell.
func renderIndex(builder, switchEnabled, authRequired bool) ([]byte, error) {
	page, err := staticAsset("index.html")
	if err != nil {
		return nil, err
	}
	html := strings.NewReplacer(
		"__BUILDER_ENABLED__", strconv.FormatBool(builder),
		"__SWITCH_ENABLED__", strconv.FormatBool(switchEnabled),
		"__AUTH_REQUIRED__", strconv.FormatBool(authRequired),
	).Replace(string(page))
	return []byte(html), nil
}

func uiAssetHandler() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/assets/", http.FileServer(http.FS(sub)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/assets/")
		if name == "" || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".html") {
			http.NotFound(w, r)
			return
		}
		if _, err := fs.Stat(sub, name); err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
}
