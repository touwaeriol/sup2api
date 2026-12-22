package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestInflightPerKey(t *testing.T) {
	srv := httptest.NewServer(newServer().handler())
	defer srv.Close()
	post := func(key string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/messages",
			strings.NewReader(`{"model":"m","stream":true,"metadata":{"mock_delay_ms":300,"mock_chunks":5,"mock_chunk_delay_ms":1}}`))
		req.Header.Set("x-api-key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		if n := strings.Count(string(readAll(t, resp)), "event: content_block_delta"); n != 5 {
			t.Errorf("%d deltas, want 5", n)
		}
	}
	var wg sync.WaitGroup
	for _, k := range []string{"a", "a", "a", "b"} {
		wg.Go(func() { post(k) })
	}
	wg.Wait()
	resp, err := http.Get(srv.URL + "/__inflight?cap=2")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Now, Peak, Requests, Keys int
		MaxPerKey                 int       `json:"max_per_key"`
		OverCap                   []keyPeak `json:"over_cap"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Now != 0 || got.Peak != 4 || got.Requests != 4 || got.Keys != 2 || got.MaxPerKey != 3 ||
		len(got.OverCap) != 1 || got.OverCap[0] != (keyPeak{"a", 3}) {
		t.Fatalf("in flight %+v", got)
	}
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Error(err)
	}
	return b
}
