package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// influxWriter forwards samples to an InfluxDB v2 write endpoint as a
// best-effort, non-blocking side effect. It keeps its own sampler so that
// historical recording runs independently of any WebSocket client, and it
// never blocks the sample loop: if a write is still pending, the newest
// sample replaces the buffered one instead of queuing up.
type influxWriter struct {
	sampler *sampler
	url     string
	token   string
	org     string
	bucket  string
	host    string
	client  *http.Client
	queue   chan sample
}

func newInfluxWriter(cfg config, s *sampler) *influxWriter {
	base := strings.TrimRight(cfg.InfluxURL, "/")
	return &influxWriter{
		sampler: s,
		url:     base + "/api/v2/write",
		token:   cfg.InfluxToken,
		org:     cfg.InfluxOrg,
		bucket:  cfg.InfluxBucket,
		host:    cfg.InfluxHost,
		client:  &http.Client{Timeout: 5 * time.Second},
		queue:   make(chan sample, 1),
	}
}

// start launches the sampler ticker and the drain worker. The ticker reads a
// fresh sample every interval (maintaining its own delta state) and offers it
// to the queue; the worker performs the network write off the hot path.
func (w *influxWriter) start() {
	go w.tick()
	go w.drain()
}

func (w *influxWriter) tick() {
	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	for range ticker.C {
		s := w.sampler.read()
		select {
		case w.queue <- s:
		default:
			// Previous sample still unwritten; drop this one rather than block.
		}
	}
}

func (w *influxWriter) drain() {
	for s := range w.queue {
		if body := buildLineProtocol(s, w.host); body != "" {
			w.write(body)
		}
	}
}

func (w *influxWriter) write(body string) {
	endpoint := fmt.Sprintf("%s?org=%s&bucket=%s", w.url, url.QueryEscape(w.org), url.QueryEscape(w.bucket))
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBufferString(body))
	if err != nil {
		log.Printf("influx: build request: %v", err)
		return
	}
	req.Header.Set("Authorization", "Token "+w.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := w.client.Do(req)
	if err != nil {
		// Transient outage, auth problem, or unreachable host: log and move on.
		// Nothing is retried; the next tick will try again.
		log.Printf("influx: write failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("influx: unexpected status %d", resp.StatusCode)
	}
}

// buildLineProtocol renders the sample as InfluxDB line protocol. Points use a
// single measurement "nas_metrics"; system-level fields carry a host tag, while
// per-disk fields also carry a disk tag so each volume plots as its own series.
func buildLineProtocol(s sample, host string) string {
	ts := strconv.FormatInt(s.Time.UnixNano(), 10)
	hostTag := escapeTag(host)

	var sysFields []string
	addF := func(name string, v *float64) {
		if v != nil {
			sysFields = append(sysFields, fmt.Sprintf("%s=%g", name, *v))
		}
	}
	addU := func(name string, v uint64) {
		if v != 0 {
			sysFields = append(sysFields, fmt.Sprintf("%s=%di", name, v))
		}
	}
	addF("cpu", s.CPU)
	sysFields = append(sysFields, fmt.Sprintf("mem=%g", s.Memory))
	addF("cpu_temp", s.CPUTemp)
	addU("cpu_mhz", uint64(s.CPUFreqMHz))
	addU("mem_total_bytes", s.MemoryTotalBytes)
	addU("mem_available_bytes", s.MemoryAvailableBytes)
	addU("fan_rpm", uint64(s.FanRPM))
	addU("lan1_rx_bps", s.LAN1.RxBps)
	addU("lan1_tx_bps", s.LAN1.TxBps)

	var lines []string
	if len(sysFields) > 0 {
		lines = append(lines, fmt.Sprintf("nas_metrics,host=%s %s %s", hostTag, strings.Join(sysFields, ","), ts))
	}

	for _, d := range s.Disks {
		var df []string
		if d.UsedPct != nil {
			df = append(df, fmt.Sprintf("used_pct=%g", *d.UsedPct))
		}
		df = append(df, fmt.Sprintf("online=%t", d.Online))
		if d.TotalBytes != 0 {
			df = append(df, fmt.Sprintf("total_bytes=%di", d.TotalBytes))
		}
		if d.AvailableBytes != 0 {
			df = append(df, fmt.Sprintf("available_bytes=%di", d.AvailableBytes))
		}
		if len(df) > 0 {
			lines = append(lines, fmt.Sprintf("nas_metrics,host=%s,disk=%s %s %s", hostTag, escapeTag(d.Name), strings.Join(df, ","), ts))
		}
	}

	return strings.Join(lines, "\n")
}

// escapeTag keeps tag values valid: commas, spaces, and equals are not allowed.
func escapeTag(s string) string {
	return strings.NewReplacer(",", "_", " ", "_", "=", "_").Replace(s)
}
