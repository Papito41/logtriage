package main

import (
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// The web UI and the sample log are compiled into the binary, so the whole
// site ships as one file with nothing else to deploy.
//
//go:embed web testdata/app.log
var embedded embed.FS

const (
	maxRequestBytes = 10 << 20 // 10 MB of log text per request
	maxHealthURLs   = 25
)

// serverOptions controls behaviour that differs between local use and a
// public deployment.
type serverOptions struct {
	// BlockPrivate stops the health checker from calling loopback, private
	// and link-local addresses. Turn it on for any public deployment so the
	// site cannot be used to probe the host's internal network (SSRF).
	BlockPrivate bool
}

// newServer wires up the routes. It is separate from runServe so tests can
// exercise the real handlers with httptest.
func newServer(opts serverOptions) http.Handler {
	static, err := fs.Sub(embedded, "web")
	if err != nil {
		panic(err) // only possible if the embed directive is wrong
	}

	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	mux.HandleFunc("GET /sample.log", handleSample)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/triage", handleTriage)
	mux.HandleFunc("POST /api/health", func(w http.ResponseWriter, r *http.Request) {
		handleHealth(w, r, opts)
	})
	return logRequests(mux)
}

// errBlockedAddress is returned when a health check targets a private address
// while BlockPrivate is on.
var errBlockedAddress = errors.New("blocked: private and local addresses cannot be checked from this server")

// publicOnlyDialer refuses connections to non-public IPs. The check runs on the
// resolved IP right before connecting, so DNS tricks and redirects can't
// bypass it.
func publicOnlyDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: timeout,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
				ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
				return errBlockedAddress
			}
			return nil
		},
	}
}

func newHealthClient(timeout time.Duration, blockPrivate bool) *http.Client {
	if !blockPrivate {
		return &http.Client{Timeout: timeout}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // a proxy would hide the real destination from the check
	transport.DialContext = publicOnlyDialer(timeout).DialContext
	return &http.Client{Timeout: timeout, Transport: transport}
}

func handleSample(w http.ResponseWriter, r *http.Request) {
	data, err := embedded.ReadFile("testdata/app.log")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "sample log missing")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(data)
}

type triageRequest struct {
	Log      string `json:"log"`
	MinLevel string `json:"min_level"`
	Top      int    `json:"top"`
}

func handleTriage(w http.ResponseWriter, r *http.Request) {
	var req triageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Log) == "" {
		writeError(w, http.StatusBadRequest, "log is empty: paste some log lines or upload a file")
		return
	}
	minLevel, err := parseMinLevel(req.MinLevel)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	a := NewAnalyzer(minLevel)
	if err := a.AddReader(strings.NewReader(req.Log)); err != nil {
		writeError(w, http.StatusBadRequest, "could not read log: "+err.Error())
		return
	}
	report := a.Report()

	top := req.Top
	if top <= 0 {
		top = 20
	}
	totalGroups := len(report.Groups)
	if len(report.Groups) > top {
		report.Groups = report.Groups[:top]
	}

	writeJSON(w, http.StatusOK, struct {
		jsonReport
		TotalGroups int `json:"total_groups"`
	}{toJSONReport(report), totalGroups})
}

type healthRequest struct {
	URLs      []string `json:"urls"`
	TimeoutMS int      `json:"timeout_ms"`
	SlowMS    int      `json:"slow_ms"`
}

type healthResponse struct {
	Results []CheckResult `json:"results"`
	Total   int           `json:"total"`
	Healthy int           `json:"healthy"`
	Slow    int           `json:"slow"`
}

func handleHealth(w http.ResponseWriter, r *http.Request, opts serverOptions) {
	var req healthRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	var urls []string
	for _, u := range req.URLs {
		u = strings.TrimSpace(u)
		if u == "" || strings.HasPrefix(u, "#") {
			continue
		}
		u = normalizeURL(u)
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("not a valid http(s) URL: %q", u))
			return
		}
		urls = append(urls, u)
	}
	if len(urls) == 0 {
		writeError(w, http.StatusBadRequest, "add at least one URL")
		return
	}
	if len(urls) > maxHealthURLs {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("too many URLs: %d (max %d)", len(urls), maxHealthURLs))
		return
	}

	timeout := clampDuration(req.TimeoutMS, 5000, 500, 15000)
	slow := clampDuration(req.SlowMS, 1000, 0, 15000)

	client := newHealthClient(timeout, opts.BlockPrivate)
	results := CheckAll(r.Context(), client, urls, 8, slow)
	for i := range results {
		if strings.Contains(results[i].Error, errBlockedAddress.Error()) {
			results[i].Error = errBlockedAddress.Error() // hide Go's long wrapped dial error
		}
	}

	resp := healthResponse{Results: results, Total: len(results)}
	for _, res := range results {
		if res.OK {
			resp.Healthy++
		}
		if res.Slow {
			resp.Slow++
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// clampDuration converts milliseconds from the client into a safe duration.
func clampDuration(ms, def, min, max int) time.Duration {
	if ms == 0 {
		ms = def
	}
	if ms < min {
		ms = min
	}
	if ms > max {
		ms = max
	}
	return time.Duration(ms) * time.Millisecond
}

// decodeJSON reads a size-limited JSON body; it writes the error response
// itself and returns false when the body is unusable.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "request too large (max 10 MB)")
		} else {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		}
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// statusRecorder captures the status code so requests can be logged.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
	})
}

func runServe(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	defaultAddr := "localhost:8080"
	if port := os.Getenv("PORT"); port != "" { // set by hosts such as Render
		defaultAddr = ":" + port
	}
	addr := flags.String("addr", defaultAddr, "address to listen on")
	blockPrivate := flags.Bool("block-private", false, "refuse health checks to private/local addresses (use on public deployments)")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: logtriage serve [flags]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           newServer(serverOptions{BlockPrivate: *blockPrivate}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
	}

	shown := *addr
	if strings.HasPrefix(shown, ":") {
		shown = "localhost" + shown
	}
	fmt.Fprintf(out, "logtriage web UI running at http://%s  (press Ctrl+C to stop)\n", shown)

	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
