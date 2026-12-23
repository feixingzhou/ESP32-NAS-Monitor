package main

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	sampleInterval   = time.Second
	heartbeatTimeout = 120 * time.Second
	writeTimeout     = 5 * time.Second
)

// UGOS Pro mounts internal volumes at /volumeN and external disks below
// /mnt/@ext/<disk-id>. Compose exposes only those paths read-only at
// /host/volumes/volumeN and /host/ext. Only paths that are real mount points in
// the mount table are reported, so empty placeholder directories stay offline.
var defaultDiskPaths = []string{
	"auto:/host/volumes/volume[0-9]*",
	"auto:/host/ext",
}

type config struct {
	ListenAddr  string
	Username    string
	Password    string
	ProcRoot    string
	SysRoot     string
	Interface   string
	CPUTempPath string
	FanRPMPath  string
	DiskPaths   []string

	// InfluxDB v2 write side output. All blank means the writer is disabled
	// and the monitor behaves exactly as before.
	InfluxURL    string
	InfluxToken  string
	InfluxOrg    string
	InfluxBucket string
	InfluxHost   string
}

type sample struct {
	Version              int       `json:"v"`
	Time                 time.Time `json:"ts"`
	CPU                  *float64  `json:"cpu"`
	Memory               float64   `json:"mem"`
	CPUTemp              *float64  `json:"cpu_temp"`
	CPUFreqMHz           uint32    `json:"cpu_mhz,omitempty"`
	MemoryTotalBytes     uint64    `json:"mem_total_bytes,omitempty"`
	MemoryAvailableBytes uint64    `json:"mem_available_bytes,omitempty"`
	FanRPM               uint32    `json:"fan_rpm,omitempty"`
	LAN1                 network   `json:"lan1"`
	Disks                []disk    `json:"disks"`
}

type network struct {
	RxBps uint64 `json:"rx_bps"`
	TxBps uint64 `json:"tx_bps"`
}

type disk struct {
	Name           string   `json:"name"`
	UsedPct        *float64 `json:"used_pct"`
	Online         bool     `json:"online"`
	TotalBytes     uint64   `json:"total_bytes,omitempty"`
	AvailableBytes uint64   `json:"available_bytes,omitempty"`
}

type cpuCounters struct {
	Total uint64
	Idle  uint64
}

type netCounters struct {
	Rx uint64
	Tx uint64
}

type sampler struct {
	cfg     config
	lastCPU cpuCounters
	lastNet netCounters
	lastAt  time.Time
	haveOld bool
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	hub := newHub(newSampler(cfg))
	if cfg.InfluxURL != "" && cfg.InfluxToken != "" && cfg.InfluxBucket != "" {
		// Independent, always-on sampler for historical recording. It does not
		// depend on any WebSocket client being connected, so Grafana can show
		// continuous history even when the ESP32 board is not in the NAS app.
		influx := newInfluxWriter(cfg, newSampler(cfg))
		influx.start()
		log.Printf("influxdb writer enabled (bucket=%s org=%s host=%s)", cfg.InfluxBucket, cfg.InfluxOrg, cfg.InfluxHost)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthHandler)
	mux.HandleFunc("GET /api/v1/stream", hub.streamHandler)

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           securityHeaders(auth(cfg, mux)),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       130 * time.Second,
	}
	log.Printf("NAS monitor listening on %s; interface=%s; disk_specs=%d", cfg.ListenAddr, cfg.Interface, len(cfg.DiskPaths))
	log.Fatal(server.ListenAndServe())
}

func loadConfig() (config, error) {
	cfg := config{
		ListenAddr:  envOr("LISTEN_ADDR", ":8080"),
		Username:    os.Getenv("NAS_MONITOR_USER"),
		Password:    os.Getenv("NAS_MONITOR_PASSWORD"),
		ProcRoot:    envOr("HOST_PROC", "/host/proc"),
		SysRoot:     envOr("HOST_SYS", "/host/sys"),
		Interface:   envOr("NETWORK_INTERFACE", "eth0"),
		CPUTempPath: os.Getenv("CPU_TEMP_PATH"),
		FanRPMPath:  os.Getenv("FAN_RPM_PATH"),
	}
	if cfg.Username == "" || cfg.Password == "" {
		return cfg, errors.New("NAS_MONITOR_USER and NAS_MONITOR_PASSWORD must be set")
	}
	for _, path := range strings.Split(os.Getenv("DISK_PATHS"), ",") {
		if trimmed := strings.TrimSpace(path); trimmed != "" {
			cfg.DiskPaths = append(cfg.DiskPaths, trimmed)
		}
	}
	if len(cfg.DiskPaths) == 0 {
		cfg.DiskPaths = append(cfg.DiskPaths, defaultDiskPaths...)
	}
	if len(cfg.DiskPaths) > 6 {
		return cfg, fmt.Errorf("DISK_PATHS must contain 1 to 6 mounted paths or auto:<parent> entries, got %d", len(cfg.DiskPaths))
	}
	cfg.InfluxURL = os.Getenv("INFLUXDB_URL")
	cfg.InfluxToken = os.Getenv("INFLUXDB_TOKEN")
	cfg.InfluxOrg = envOr("INFLUXDB_ORG", "home")
	cfg.InfluxBucket = os.Getenv("INFLUXDB_BUCKET")
	cfg.InfluxHost = strings.TrimSpace(os.Getenv("NAS_INFLUX_HOST"))
	if cfg.InfluxURL != "" && cfg.InfluxToken != "" && cfg.InfluxBucket != "" && cfg.InfluxHost == "" {
		return cfg, errors.New("NAS_INFLUX_HOST must be set when InfluxDB history writing is enabled; use a stable NAS name, not a container hostname")
	}
	return cfg, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func auth(cfg config, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		username, password, ok := r.BasicAuth()
		validUser := subtle.ConstantTimeCompare([]byte(username), []byte(cfg.Username)) == 1
		validPassword := subtle.ConstantTimeCompare([]byte(password), []byte(cfg.Password)) == 1
		if !ok || !validUser || !validPassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="ESP32 NAS Monitor"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type client struct {
	conn     *websocket.Conn
	lastSeen time.Time
}

type hub struct {
	mu       sync.Mutex
	clients  map[*client]struct{}
	sampler  *sampler
	upgrader websocket.Upgrader
}

func newHub(s *sampler) *hub {
	return &hub{
		clients: map[*client]struct{}{},
		sampler: s,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  256,
			WriteBufferSize: 512,
			CheckOrigin:     func(_ *http.Request) bool { return true }, // Basic auth + TLS enforced by reverse proxy.
		},
	}
}

func (h *hub) streamHandler(w http.ResponseWriter, r *http.Request) {
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("websocket upgrade: %v", err)
		return
	}
	client := &client{conn: conn, lastSeen: time.Now()}
	h.add(client)
	defer func() {
		h.remove(client)
		_ = conn.Close()
	}()

	conn.SetReadLimit(256)
	_ = conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
	conn.SetPongHandler(func(string) error {
		h.touch(client)
		return conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
	})

	for {
		_, message, readErr := conn.ReadMessage()
		if readErr != nil {
			return
		}
		var command struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(message, &command) == nil && command.Type == "heartbeat" {
			h.touch(client)
			_ = conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
		}
	}
}

func (h *hub) add(c *client) {
	h.mu.Lock()
	wasEmpty := len(h.clients) == 0
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	if wasEmpty {
		h.sampler.reset()
		go h.runSampler()
	}
	log.Printf("client connected; active=%d", h.count())
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
	log.Printf("client disconnected; active=%d", h.count())
}

func (h *hub) touch(c *client) {
	h.mu.Lock()
	if _, active := h.clients[c]; active {
		c.lastSeen = time.Now()
	}
	h.mu.Unlock()
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *hub) runSampler() {
	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	for range ticker.C {
		h.mu.Lock()
		if len(h.clients) == 0 {
			h.mu.Unlock()
			return
		}
		snapshot := make([]*client, 0, len(h.clients))
		now := time.Now()
		for c := range h.clients {
			if now.Sub(c.lastSeen) > heartbeatTimeout {
				delete(h.clients, c)
				_ = c.conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "heartbeat timeout"), now.Add(writeTimeout))
				_ = c.conn.Close()
				continue
			}
			snapshot = append(snapshot, c)
		}
		h.mu.Unlock()

		if len(snapshot) == 0 {
			return
		}
		data := h.sampler.read()
		for _, c := range snapshot {
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := c.conn.WriteJSON(data); err != nil {
				_ = c.conn.Close()
			}
		}
	}
}

func newSampler(cfg config) *sampler { return &sampler{cfg: cfg} }

func (s *sampler) reset() {
	s.haveOld = false
	s.lastAt = time.Time{}
}

func (s *sampler) read() sample {
	now := time.Now().UTC()
	currentCPU, cpuOK := readCPU(filepath.Join(s.cfg.ProcRoot, "stat"))
	currentNet, netOK := readNetwork(filepath.Join(s.cfg.SysRoot, "class/net", s.cfg.Interface))
	memory, memoryTotal, memoryAvailable := readMemory(filepath.Join(s.cfg.ProcRoot, "meminfo"))
	result := sample{Version: 2, Time: now, Memory: memory,
		CPUTemp:          readCPUTemp(s.cfg.SysRoot, s.cfg.CPUTempPath),
		CPUFreqMHz:       readCPUFrequency(filepath.Join(s.cfg.ProcRoot, "cpuinfo")),
		MemoryTotalBytes: memoryTotal, MemoryAvailableBytes: memoryAvailable,
		FanRPM: readFanRPM(s.cfg.ProcRoot, s.cfg.SysRoot, s.cfg.FanRPMPath)}
	result.Disks = readDisks(s.cfg.DiskPaths, s.cfg.ProcRoot)
	if s.haveOld && cpuOK {
		if total := currentCPU.Total - s.lastCPU.Total; total > 0 {
			value := float64(total-(currentCPU.Idle-s.lastCPU.Idle)) * 100 / float64(total)
			result.CPU = &value
		}
	}
	if s.haveOld && netOK {
		elapsed := now.Sub(s.lastAt).Seconds()
		if elapsed > 0 {
			result.LAN1.RxBps = uint64(float64(currentNet.Rx-s.lastNet.Rx) / elapsed)
			result.LAN1.TxBps = uint64(float64(currentNet.Tx-s.lastNet.Tx) / elapsed)
		}
	}
	if cpuOK {
		s.lastCPU = currentCPU
	}
	if netOK {
		s.lastNet = currentNet
	}
	s.lastAt, s.haveOld = now, true
	return result
}

func readCPU(path string) (cpuCounters, bool) {
	file, err := os.Open(path)
	if err != nil {
		return cpuCounters{}, false
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		return cpuCounters{}, false
	}
	fields := strings.Fields(scanner.Text())
	if len(fields) < 6 || fields[0] != "cpu" {
		return cpuCounters{}, false
	}
	var values []uint64
	for _, field := range fields[1:] {
		value, parseErr := strconv.ParseUint(field, 10, 64)
		if parseErr != nil {
			return cpuCounters{}, false
		}
		values = append(values, value)
	}
	var total uint64
	for _, value := range values {
		total += value
	}
	return cpuCounters{Total: total, Idle: values[3] + values[4]}, true
}

func readMemory(path string) (float64, uint64, uint64) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0, 0
	}
	defer file.Close()
	var total, free, buffers, cached, available uint64
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		value, _ := strconv.ParseUint(fields[1], 10, 64)
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			total = value
		case "MemFree":
			free = value
		case "Buffers":
			buffers = value
		case "Cached":
			cached = value
		case "MemAvailable":
			available = value
		}
	}
	if total == 0 {
		return 0, 0, 0
	}
	// Match the NAS dashboard's conventional "application memory" display:
	// page cache and block buffers are reclaimable and are therefore excluded.
	// This intentionally differs from Total - MemAvailable (memory pressure).
	if available == 0 {
		available = free + buffers + cached
	}
	if free+buffers+cached >= total {
		return 0, total * 1024, available * 1024
	}
	return float64(total-free-buffers-cached) * 100 / float64(total), total * 1024, available * 1024
}

func readCPUFrequency(path string) uint32 {
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.SplitN(scanner.Text(), ":", 2)
		if len(fields) != 2 || !strings.Contains(strings.ToLower(fields[0]), "cpu mhz") {
			continue
		}
		mhz, parseErr := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64)
		if parseErr == nil && mhz > 0 {
			return uint32(mhz + 0.5)
		}
	}
	return 0
}

func readFanRPM(procRoot, sysRoot, explicitPath string) uint32 {
	if explicitPath != "" {
		value, err := readUint(explicitPath)
		if err == nil && value > 0 {
			return uint32(value)
		}
		return 0
	}

	// UGOS's hwmonitor daemon exposes the actual tachometer through this
	// vendor procfs node, even on models where /sys/class/hwmon has no fan*_input.
	// Its current format is: "sysfan1 speed:1138".
	if content, err := os.ReadFile(filepath.Join(procRoot, "it86", "fan")); err == nil {
		for _, field := range strings.Fields(string(content)) {
			if !strings.HasPrefix(field, "speed:") {
				continue
			}
			value, parseErr := strconv.ParseUint(strings.TrimPrefix(field, "speed:"), 10, 32)
			if parseErr == nil && value > 0 {
				return uint32(value)
			}
		}
	}

	// Retain the standard Linux fallback for other NAS hardware.
	paths, _ := filepath.Glob(filepath.Join(sysRoot, "class/hwmon/hwmon*/fan*_input"))
	for _, path := range paths {
		value, err := readUint(path)
		if err == nil && value > 0 {
			return uint32(value)
		}
	}
	return 0
}

func readCPUTemp(sysRoot, explicitPath string) *float64 {
	if explicitPath != "" {
		if value, err := os.ReadFile(explicitPath); err == nil {
			if millidegrees, err := strconv.ParseFloat(strings.TrimSpace(string(value)), 64); err == nil && millidegrees > 0 {
				celsius := millidegrees / 1000
				return &celsius
			}
		}
	}
	// Intel NAS models commonly expose CPU temperature through coretemp hwmon.
	// Prefer it over generic thermal zones, which may represent a chassis or
	// storage sensor (the source of the previously reported 27.8 C value).
	hwmonNames, err := filepath.Glob(filepath.Join(sysRoot, "class/hwmon/hwmon*/name"))
	if err == nil {
		for _, namePath := range hwmonNames {
			name, readErr := os.ReadFile(namePath)
			if readErr != nil || !strings.Contains(strings.ToLower(string(name)), "coretemp") {
				continue
			}
			value, readErr := os.ReadFile(filepath.Join(filepath.Dir(namePath), "temp1_input"))
			if readErr != nil {
				continue
			}
			if millidegrees, parseErr := strconv.ParseFloat(strings.TrimSpace(string(value)), 64); parseErr == nil && millidegrees > 0 {
				celsius := millidegrees / 1000
				return &celsius
			}
		}
	}
	zones, err := filepath.Glob(filepath.Join(sysRoot, "class/thermal/thermal_zone*/temp"))
	if err != nil {
		return nil
	}
	for _, path := range zones {
		value, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		millidegrees, err := strconv.ParseFloat(strings.TrimSpace(string(value)), 64)
		if err == nil && millidegrees > 0 {
			celsius := millidegrees / 1000
			return &celsius
		}
	}
	return nil
}

func readNetwork(path string) (netCounters, bool) {
	rx, rxErr := readUint(filepath.Join(path, "statistics/rx_bytes"))
	tx, txErr := readUint(filepath.Join(path, "statistics/tx_bytes"))
	return netCounters{Rx: rx, Tx: tx}, rxErr == nil && txErr == nil
}

func readUint(path string) (uint64, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(contents)), 10, 64)
}

func readDisks(paths []string, procRoot string) []disk {
	mounts, err := readMounts("/proc/self/mountinfo")
	if err != nil {
		// Never report a parent filesystem when mount identity is unknown.
		mounts = nil
	}
	// A bind of an unmounted directory is itself a mount in the container.
	// Match its filesystem root against real host mounts before accepting it.
	hostMounts, hostErr := readMounts(filepath.Join(procRoot, "1/mountinfo"))
	if hostErr != nil {
		mounts = nil
	} else {
		mounts = verifyHostMounts(mounts, hostMounts)
	}
	paths = resolveDiskPaths(paths, mounts)
	result := make([]disk, 0, len(paths))
	for index, path := range paths {
		entry := disk{Name: fmt.Sprintf("disk%d", index+1)}
		var stat os.FileInfo
		stat, err := os.Stat(path)
		if err == nil && stat.IsDir() && isDiskMount(path, mounts) {
			var fs syscallStatfs
			if fs.read(path) == nil && fs.blocks > 0 {
				used := float64(fs.blocks-fs.bavail) * 100 / float64(fs.blocks)
				entry.UsedPct, entry.Online = &used, true
				entry.TotalBytes = fs.blocks * fs.blockSize
				entry.AvailableBytes = fs.bavail * fs.blockSize
			}
		}
		result = append(result, entry)
	}
	return result
}

// syscallStatfs keeps the platform-specific syscall detail out of the collector logic.
type syscallStatfs struct{ blocks, bavail, blockSize uint64 }

func (s *syscallStatfs) read(path string) error {
	var stat unixStatfs
	if err := stat.read(path); err != nil {
		return err
	}
	s.blocks, s.bavail, s.blockSize = stat.blocks, stat.bavail, stat.blockSize
	return nil
}
