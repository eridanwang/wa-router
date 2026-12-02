package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestLoad is the load smoke test: 1,000 requests per second for 60 seconds
// with no errors and no dropped clicks. It takes a minute, so it runs only
// through "./build.sh load", which sets WA_ROUTER_LOAD; WA_ROUTER_LOAD_SECONDS
// changes the duration.
func TestLoad(t *testing.T) {
	if os.Getenv("WA_ROUTER_LOAD") == "" {
		t.Skip("run with ./build.sh load")
	}
	seconds := 60
	if v, err := strconv.Atoi(os.Getenv("WA_ROUTER_LOAD_SECONDS")); err == nil && v > 0 {
		seconds = v
	}
	const rate = 1000
	total := rate * seconds

	e := newEnv(t, false, func(o *options) { o.limitIP, o.limitTotal, o.flushEvery = 1<<30, 1<<30, 0 })
	e.a.now = time.Now
	st := e.addSite("web1", siteInput{message: "Hello"})
	for i, p := range []string{phoneA, phoneB, "12025550103"} {
		e.addNumber(st.id, p, i+1, -1, -1)
	}

	client := &http.Client{
		Transport:     &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 256},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	humans := userAgents[:19]
	var (
		failures   atomic.Int64
		lastCookie atomic.Value // a recent memory cookie, so some visits are Returning
		mu         sync.Mutex
		latencies  = make([]time.Duration, 0, total)
		wg         sync.WaitGroup
	)
	jobs := make(chan int, rate)
	for w := 0; w < 64; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/web1/Hi%20there?src=load", nil)
				req.Header.Set("User-Agent", humans[i%len(humans)].ua)
				req.Header.Set("X-Real-IP", fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255))
				if c, _ := lastCookie.Load().(string); c != "" && i%4 == 3 {
					req.Header.Set("Cookie", c)
				}
				start := time.Now()
				resp, err := client.Do(req)
				d := time.Since(start)
				if err != nil {
					failures.Add(1)
					continue
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusFound {
					failures.Add(1)
				}
				if sc := resp.Header.Get("Set-Cookie"); sc != "" {
					lastCookie.Store(strings.SplitN(sc, ";", 2)[0])
				}
				mu.Lock()
				latencies = append(latencies, d)
				mu.Unlock()
			}
		}()
	}

	start := time.Now()
	tick := time.NewTicker(10 * time.Millisecond)
	for sent := 0; sent < total; {
		<-tick.C
		due := min(total, int(time.Since(start)*rate/time.Second))
		for ; sent < due; sent++ {
			jobs <- sent
		}
	}
	tick.Stop()
	close(jobs)
	wg.Wait()
	elapsed := time.Since(start)
	e.waitAgg(int64(total))
	var rows int
	if err := e.a.store.clicksR.QueryRow(`SELECT COUNT(*) FROM clicks`).Scan(&rows); err != nil {
		t.Fatal(err)
	}

	slices.Sort(latencies)
	pct := func(p float64) time.Duration { return latencies[int(float64(len(latencies)-1)*p)] }
	achieved := float64(total) / elapsed.Seconds()
	t.Logf("%d requests in %v (%.0f per second); latency p50 %v, p99 %v, max %v; click log %d rows",
		total, elapsed.Round(time.Millisecond), achieved, pct(0.5), pct(0.99), pct(1), rows)
	if n := failures.Load(); n != 0 {
		t.Errorf("%d requests failed", n)
	}
	if n := e.a.writer.dropped.Load(); n != 0 {
		t.Errorf("%d clicks dropped", n)
	}
	if n := e.a.writer.failures.Load(); n != 0 {
		t.Errorf("%d write failures", n)
	}
	if rows != total {
		t.Errorf("click log has %d rows, want %d", rows, total)
	}
	if achieved < 0.98*rate {
		t.Errorf("served %.0f requests per second, want %d", achieved, rate)
	}
}
