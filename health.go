package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// CheckResult is the outcome of checking one endpoint.
type CheckResult struct {
	URL       string        `json:"url"`
	Status    int           `json:"status"`
	Latency   time.Duration `json:"-"`
	LatencyMS int64         `json:"latency_ms"`
	OK        bool          `json:"ok"`
	Slow      bool          `json:"slow"`
	Error     string        `json:"error,omitempty"`
}

// CheckAll checks every URL using a fixed pool of worker goroutines and
// returns results in the same order as urls.
func CheckAll(ctx context.Context, client *http.Client, urls []string, concurrency int, slow time.Duration) []CheckResult {
	if concurrency < 1 {
		concurrency = 1
	}
	results := make([]CheckResult, len(urls))
	jobs := make(chan int)

	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = checkOne(ctx, client, urls[i], slow)
			}
		}()
	}
	for i := range urls {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

func checkOne(ctx context.Context, client *http.Client, url string, slow time.Duration) CheckResult {
	res := CheckResult{URL: url}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", "logtriage-health/1.0")

	start := time.Now()
	resp, err := client.Do(req)
	res.Latency = time.Since(start)
	res.LatencyMS = res.Latency.Milliseconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) // drain so connections are reused

	res.Status = resp.StatusCode
	res.OK = resp.StatusCode >= 200 && resp.StatusCode < 400
	res.Slow = slow > 0 && res.Latency > slow
	if !res.OK {
		res.Error = resp.Status
	}
	return res
}

// readURLFile reads one URL per line, skipping blanks and # comments.
func readURLFile(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var urls []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			urls = append(urls, line)
		}
	}
	return urls, sc.Err()
}

func normalizeURL(u string) string {
	if !strings.Contains(u, "://") {
		return "https://" + u
	}
	return u
}

// runHealth returns failed=true when at least one endpoint is unhealthy, so
// the command can be used in scripts and CI pipelines.
func runHealth(args []string, out io.Writer) (failed bool, err error) {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	file := fs.String("file", "", "file with one URL per line (# for comments)")
	timeout := fs.Duration("timeout", 5*time.Second, "timeout per request")
	concurrency := fs.Int("concurrency", 8, "number of checks to run at once")
	slow := fs.Duration("slow", time.Second, "mark responses slower than this as SLOW")
	asJSON := fs.Bool("json", false, "print results as JSON")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: logtriage health [flags] [url ...]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, nil
		}
		return false, err
	}

	urls := fs.Args()
	if *file != "" {
		fromFile, err := readURLFile(*file)
		if err != nil {
			return false, err
		}
		urls = append(urls, fromFile...)
	}
	if len(urls) == 0 {
		return false, errors.New("no URLs given: pass them as arguments or with -file")
	}
	for i, u := range urls {
		urls[i] = normalizeURL(u)
	}

	client := &http.Client{Timeout: *timeout}
	results := CheckAll(context.Background(), client, urls, *concurrency, *slow)

	for _, r := range results {
		if !r.OK {
			failed = true
		}
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return failed, enc.Encode(results)
	}
	return failed, writeHealthTable(out, results)
}

func writeHealthTable(w io.Writer, results []CheckResult) error {
	healthy, slowCount := 0, 0
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RESULT\tSTATUS\tLATENCY\tURL\tDETAIL")
	for _, r := range results {
		result := "OK"
		switch {
		case !r.OK:
			result = "FAIL"
		case r.Slow:
			result = "SLOW"
		}
		if r.OK {
			healthy++
		}
		if r.Slow {
			slowCount++
		}
		status := "-"
		if r.Status != 0 {
			status = fmt.Sprint(r.Status)
		}
		fmt.Fprintf(tw, "%s\t%s\t%dms\t%s\t%s\n", result, status, r.LatencyMS, r.URL, truncate(r.Error, 60))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "\n%d/%d healthy, %d slow\n", healthy, len(results), slowCount)
	return err
}
