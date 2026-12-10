package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postJSON(t *testing.T, url string, body any) (*http.Response, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, data
}

func TestServerServesUI(t *testing.T) {
	srv := httptest.NewServer(newServer(serverOptions{}))
	defer srv.Close()

	for path, want := range map[string]string{
		"/":           "logtriage",
		"/app.js":     "renderTriage",
		"/sample.log": "database timeout",
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), want) {
			t.Errorf("GET %s: status %d, body missing %q", path, resp.StatusCode, want)
		}
	}
}

func TestAPITriage(t *testing.T) {
	srv := httptest.NewServer(newServer(serverOptions{}))
	defer srv.Close()

	resp, data := postJSON(t, srv.URL+"/api/triage", map[string]any{"log": sampleLog, "top": 2})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, data)
	}
	var out struct {
		Lines       int            `json:"lines"`
		ByLevel     map[string]int `json:"by_level"`
		TotalGroups int            `json:"total_groups"`
		Groups      []struct {
			Count   int    `json:"count"`
			Pattern string `json:"pattern"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Lines != 7 || out.ByLevel["ERROR"] != 3 || out.TotalGroups != 3 || len(out.Groups) != 2 {
		t.Errorf("unexpected report: %+v", out)
	}
	if out.Groups[0].Pattern != "user <n> not found" || out.Groups[0].Count != 3 {
		t.Errorf("top group = %+v", out.Groups[0])
	}
}

func TestAPITriageRejectsBadInput(t *testing.T) {
	srv := httptest.NewServer(newServer(serverOptions{}))
	defer srv.Close()

	cases := []any{
		map[string]any{"log": ""},
		map[string]any{"log": "x", "min_level": "loud"},
		map[string]any{"log": "x", "unknown_field": 1},
	}
	for _, c := range cases {
		if resp, data := postJSON(t, srv.URL+"/api/triage", c); resp.StatusCode != 400 {
			t.Errorf("%v: status %d, want 400 (%s)", c, resp.StatusCode, data)
		}
	}
}

func TestAPIHealth(t *testing.T) {
	target := newTestServer()
	defer target.Close()
	srv := httptest.NewServer(newServer(serverOptions{}))
	defer srv.Close()

	resp, data := postJSON(t, srv.URL+"/api/health", map[string]any{
		"urls": []string{target.URL + "/ok", "", "# comment", target.URL + "/fail"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, data)
	}
	var out healthResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 2 || out.Healthy != 1 {
		t.Errorf("unexpected health response: %+v", out)
	}
}

func TestAPIHealthBlocksPrivateAddresses(t *testing.T) {
	target := newTestServer() // listens on 127.0.0.1, a loopback address
	defer target.Close()
	srv := httptest.NewServer(newServer(serverOptions{BlockPrivate: true}))
	defer srv.Close()

	resp, data := postJSON(t, srv.URL+"/api/health", map[string]any{
		"urls": []string{target.URL + "/ok", "http://10.0.0.1/", "http://169.254.169.254/latest/meta-data"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, data)
	}
	var out healthResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	for _, r := range out.Results {
		if r.OK || r.Error != errBlockedAddress.Error() {
			t.Errorf("%s should be blocked, got %+v", r.URL, r)
		}
	}
}

func TestAPIHealthRejectsBadInput(t *testing.T) {
	srv := httptest.NewServer(newServer(serverOptions{}))
	defer srv.Close()

	tooMany := make([]string, maxHealthURLs+1)
	for i := range tooMany {
		tooMany[i] = "https://example.com"
	}
	cases := []any{
		map[string]any{"urls": []string{}},
		map[string]any{"urls": []string{"ftp://example.com"}},
		map[string]any{"urls": tooMany},
	}
	for _, c := range cases {
		if resp, data := postJSON(t, srv.URL+"/api/health", c); resp.StatusCode != 400 {
			t.Errorf("status %d, want 400 (%s)", resp.StatusCode, data)
		}
	}
}

func TestParseMinLevel(t *testing.T) {
	for in, want := range map[string]Level{"": LevelWarn, "all": LevelUnknown, "ERROR": LevelError} {
		if got, err := parseMinLevel(in); err != nil || got != want {
			t.Errorf("parseMinLevel(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := parseMinLevel("loud"); err == nil {
		t.Error("expected an error")
	}
}
