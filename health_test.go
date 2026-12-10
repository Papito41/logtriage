package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func newTestServer() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	return httptest.NewServer(mux)
}

func TestCheckAll(t *testing.T) {
	srv := newTestServer()
	defer srv.Close()

	urls := []string{srv.URL + "/ok", srv.URL + "/fail", srv.URL + "/slow", "http://127.0.0.1:1/unreachable"}
	client := &http.Client{Timeout: 5 * time.Second}
	// slow=0 turns off the SLOW check so this test doesn't depend on how fast the machine is.
	res := CheckAll(context.Background(), client, urls, 4, 0)

	if len(res) != 4 {
		t.Fatalf("got %d results", len(res))
	}
	if !res[0].OK || res[0].Status != 200 || res[0].Slow {
		t.Errorf("/ok: %+v", res[0])
	}
	if res[1].OK || res[1].Status != 500 || res[1].Error == "" {
		t.Errorf("/fail: %+v", res[1])
	}
	if !res[2].OK || res[2].Slow {
		t.Errorf("/slow: %+v", res[2])
	}
	if res[3].OK || res[3].Error == "" {
		t.Errorf("unreachable: %+v", res[3])
	}
	for i, r := range res {
		if r.URL != urls[i] {
			t.Errorf("result %d out of order: %s", i, r.URL)
		}
	}
}

func TestCheckAllMarksSlow(t *testing.T) {
	srv := newTestServer()
	defer srv.Close()

	// /slow always takes at least 150ms, so a 100ms threshold must flag it,
	// however fast or slow the machine running the test is.
	client := &http.Client{Timeout: 5 * time.Second}
	res := CheckAll(context.Background(), client, []string{srv.URL + "/slow"}, 1, 100*time.Millisecond)
	if !res[0].OK || !res[0].Slow {
		t.Errorf("/slow: %+v", res[0])
	}
}

func TestRunHealthReportsFailure(t *testing.T) {
	srv := newTestServer()
	defer srv.Close()

	var out bytes.Buffer
	failed, err := runHealth([]string{srv.URL + "/ok"}, &out)
	if err != nil || failed {
		t.Fatalf("healthy run: failed=%v err=%v", failed, err)
	}

	failed, err = runHealth([]string{srv.URL + "/ok", srv.URL + "/fail"}, &out)
	if err != nil || !failed {
		t.Fatalf("unhealthy run: failed=%v err=%v", failed, err)
	}
}

func TestNormalizeURL(t *testing.T) {
	if got := normalizeURL("example.com/health"); got != "https://example.com/health" {
		t.Errorf("got %q", got)
	}
	if got := normalizeURL("http://localhost:8080"); got != "http://localhost:8080" {
		t.Errorf("got %q", got)
	}
}
