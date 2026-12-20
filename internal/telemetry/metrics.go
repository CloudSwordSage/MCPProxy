package telemetry

import (
	"sync"

	"github.com/shirou/gopsutil/v4/process"
)

const transportStdio = "stdio"

type sampledProcess struct {
	pid     int32
	proc    *process.Process
	sampled bool
}

// MetricsSampler samples CPU and memory for running stdio processes. HTTP
// upstreams and non-running instances always report nil metrics.
type MetricsSampler struct {
	mu    sync.Mutex
	procs map[string]*sampledProcess
}

// NewMetricsSampler creates an empty sampler.
func NewMetricsSampler() *MetricsSampler {
	return &MetricsSampler{procs: make(map[string]*sampledProcess)}
}

// Fill returns copies of instances with CPU/memory metrics populated for
// running stdio processes and cleared elsewhere.
func (m *MetricsSampler) Fill(instances []InstanceSnapshot) []InstanceSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]InstanceSnapshot, len(instances))
	active := make(map[string]struct{}, len(instances))
	for i, instance := range instances {
		out[i] = instance
		out[i].CPUPercent = nil
		out[i].MemoryBytes = nil
		if instance.Transport != transportStdio || instance.State != StateRunning || instance.PID == nil {
			continue
		}
		active[instance.Name] = struct{}{}
		m.fillOne(&out[i])
	}
	for name := range m.procs {
		if _, ok := active[name]; !ok {
			delete(m.procs, name)
		}
	}
	return out
}

func (m *MetricsSampler) fillOne(instance *InstanceSnapshot) {
	pid := int32(*instance.PID)
	entry := m.procs[instance.Name]
	if entry == nil || entry.pid != pid {
		proc, err := process.NewProcess(pid)
		if err != nil {
			delete(m.procs, instance.Name)
			return
		}
		entry = &sampledProcess{pid: pid, proc: proc}
		m.procs[instance.Name] = entry
	}
	memInfo, err := entry.proc.MemoryInfo()
	if err != nil {
		delete(m.procs, instance.Name)
		return
	}
	rss := memInfo.RSS
	instance.MemoryBytes = &rss
	if !entry.sampled {
		entry.sampled = true
		return
	}
	percent, err := entry.proc.Percent(0)
	if err != nil {
		return
	}
	instance.CPUPercent = &percent
}
