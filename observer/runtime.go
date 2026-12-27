package observer

import (
	"context"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

const runtimeHistoryLen = 60

// RuntimePoint is a single sampled snapshot of Go runtime and engine metrics.
type RuntimePoint struct {
	Time          time.Time
	HeapAlloc     uint64
	HeapInuse     uint64
	HeapIdle      uint64
	HeapSys       uint64
	StackInuse    uint64
	Sys           uint64
	TotalAlloc    uint64
	HeapObjects   uint64
	NumGoroutine  int
	NumGC         uint32
	LastGCPauseNs uint64
	GCCPUFraction float64
	ActiveSockets int
	ReqPerSec     float64
}

// ModuleDep describes a module dependency reported by runtime/debug.ReadBuildInfo.
type ModuleDep struct {
	Path    string
	Version string
	Replace string
}

// BuildSetting is a key/value build setting from runtime/debug.ReadBuildInfo.
type BuildSetting struct {
	Key   string
	Value string
}

// BuildInfo captures static process and build metadata.
type BuildInfo struct {
	GoVersion  string
	ModulePath string
	Version    string
	GOOS       string
	GOARCH     string
	NumCPU     int
	GOMAXPROCS int
	Deps       []ModuleDep
	Settings   []BuildSetting
}

type runtimeSampler struct {
	startedAt time.Time
	interval  time.Duration
	metrics   func() (activeSockets int, reqPerSec float64)
	buildInfo BuildInfo

	mu      sync.RWMutex
	history [runtimeHistoryLen]RuntimePoint
	head    int
	count   int
}

func newRuntimeSampler(
	ctx context.Context,
	interval time.Duration,
	metrics func() (activeSockets int, reqPerSec float64),
) *runtimeSampler {
	if interval < 250*time.Millisecond {
		interval = 250 * time.Millisecond
	}
	rs := &runtimeSampler{
		startedAt: time.Now(),
		interval:  interval,
		metrics:   metrics,
		buildInfo: readBuildInfo(),
	}
	// Take an initial sample synchronously so first HTTP GET has real data.
	rs.sample()

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				rs.sample()
			}
		}
	}()
	return rs
}

func (rs *runtimeSampler) sample() RuntimePoint {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	var lastPause uint64
	if ms.NumGC > 0 {
		lastPause = ms.PauseNs[(ms.NumGC+255)%256]
	}
	var activeSockets int
	var reqPerSec float64
	if rs.metrics != nil {
		activeSockets, reqPerSec = rs.metrics()
	}

	pt := RuntimePoint{
		Time:          time.Now(),
		HeapAlloc:     ms.HeapAlloc,
		HeapInuse:     ms.HeapInuse,
		HeapIdle:      ms.HeapIdle,
		HeapSys:       ms.HeapSys,
		StackInuse:    ms.StackInuse,
		Sys:           ms.Sys,
		TotalAlloc:    ms.TotalAlloc,
		HeapObjects:   ms.HeapObjects,
		NumGoroutine:  runtime.NumGoroutine(),
		NumGC:         ms.NumGC,
		LastGCPauseNs: lastPause,
		GCCPUFraction: ms.GCCPUFraction,
		ActiveSockets: activeSockets,
		ReqPerSec:     reqPerSec,
	}

	rs.mu.Lock()
	rs.history[rs.head] = pt
	rs.head = (rs.head + 1) % runtimeHistoryLen
	if rs.count < runtimeHistoryLen {
		rs.count++
	}
	rs.mu.Unlock()
	return pt
}

func (rs *runtimeSampler) Latest() RuntimePoint {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	if rs.count == 0 {
		return RuntimePoint{}
	}
	idx := (rs.head - 1 + runtimeHistoryLen) % runtimeHistoryLen
	return rs.history[idx]
}

func (rs *runtimeSampler) History() []RuntimePoint {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	out := make([]RuntimePoint, rs.count)
	start := (rs.head - rs.count + runtimeHistoryLen) % runtimeHistoryLen
	for i := range rs.count {
		out[i] = rs.history[(start+i)%runtimeHistoryLen]
	}
	return out
}

func (rs *runtimeSampler) Uptime() time.Duration {
	return time.Since(rs.startedAt)
}

func (rs *runtimeSampler) BuildInfo() BuildInfo {
	return rs.buildInfo
}

func (rs *runtimeSampler) TriggerGC() int64 {
	before := rs.Latest().HeapAlloc
	runtime.GC()
	after := rs.sample().HeapAlloc
	return int64(before) - int64(after)
}

func readBuildInfo() BuildInfo {
	info := BuildInfo{
		GoVersion:  runtime.Version(),
		GOOS:       runtime.GOOS,
		GOARCH:     runtime.GOARCH,
		NumCPU:     runtime.NumCPU(),
		GOMAXPROCS: runtime.GOMAXPROCS(0),
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	info.GoVersion = bi.GoVersion
	info.ModulePath = bi.Main.Path
	info.Version = bi.Main.Version
	info.Deps = make([]ModuleDep, len(bi.Deps))
	for i, d := range bi.Deps {
		dep := ModuleDep{Path: d.Path, Version: d.Version}
		if d.Replace != nil {
			dep.Replace = d.Replace.Path
			if d.Replace.Version != "" {
				dep.Replace += "@" + d.Replace.Version
			}
		}
		info.Deps[i] = dep
	}
	info.Settings = make([]BuildSetting, len(bi.Settings))
	for i, s := range bi.Settings {
		info.Settings[i] = BuildSetting{Key: s.Key, Value: s.Value}
	}
	return info
}
