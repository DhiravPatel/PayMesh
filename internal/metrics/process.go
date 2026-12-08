package metrics

import (
	"fmt"
	"runtime"
	rtm "runtime/metrics"
	"time"
)

// ExportProcess adds the Go runtime and process metrics under the names Prometheus clients
// commonly use, so ordinary dashboards and alerts work with PayMesh.
func ExportProcess(r *Registry) {
	start := float64(time.Now().UnixMilli()) / 1000
	r.NewGaugeFunc("go_goroutines", "Goroutines that currently exist.", func() float64 { return float64(runtime.NumGoroutine()) })
	r.NewGaugeFunc("go_memstats_heap_alloc_bytes", "Bytes of heap objects.", func() float64 { return sampleRuntime("/memory/classes/heap/objects:bytes") })
	r.NewGaugeFunc("go_memstats_sys_bytes", "Bytes of memory obtained from the system.", func() float64 { return sampleRuntime("/memory/classes/total:bytes") })
	r.NewCounterFunc("go_gc_cycles_total", "Completed garbage collections.", func() float64 { return sampleRuntime("/gc/cycles/total:gc-cycles") })
	r.NewGaugeFunc("process_start_time_seconds", "Start time of the process, in seconds since the epoch.", func() float64 { return start })
	if _, ok := cpuSeconds(); ok { // not on every platform
		r.NewCounterFunc("process_cpu_seconds_total", "User and system CPU time of the process, in seconds.", func() float64 {
			v, _ := cpuSeconds()
			return v
		})
	}
}

// sampleRuntime reads one integer metric without stopping the world.
func sampleRuntime(name string) float64 {
	s := []rtm.Sample{{Name: name}}
	rtm.Read(s)
	if s[0].Value.Kind() != rtm.KindUint64 {
		return 0
	}
	return float64(s[0].Value.Uint64())
}

// NewCounterFunc declares a counter whose value is read by fn on every scrape. fn must never
// go down while the process runs.
func (r *Registry) NewCounterFunc(name, help string, fn func() float64) {
	f := r.register(name, typeCounter, nil, func() family {
		return &gaugeFunc{desc: desc{name, help, typeCounter, nil}}
	})
	cf, ok := f.(*gaugeFunc)
	if !ok {
		panic(fmt.Sprintf("metrics: %s already declared as a counter vector", name))
	}
	cf.mu.Lock()
	cf.fn = fn
	cf.mu.Unlock()
}
