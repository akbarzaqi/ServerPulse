// Package collector gathers host metrics via gopsutil.
package collector

import (
	"context"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"

	"github.com/serverpulse/agent/internal/client"
)

// Collector samples host metrics; net_in/net_out are bytes/sec since the previous sample.
type Collector struct {
	lastTime  time.Time
	lastIn    uint64
	lastOut   uint64
	haveNetwk bool
}

// New primes CPU and network counters so the first Collect returns meaningful deltas.
func New() *Collector {
	c := &Collector{}
	_, _ = cpu.Percent(0, false)
	c.readNet(context.Background(), time.Now())
	return c
}

func (c *Collector) readNet(ctx context.Context, now time.Time) (inRate, outRate int64) {
	counters, err := net.IOCountersWithContext(ctx, false)
	if err != nil || len(counters) == 0 {
		return 0, 0
	}
	in, out := counters[0].BytesRecv, counters[0].BytesSent
	if c.haveNetwk {
		if secs := now.Sub(c.lastTime).Seconds(); secs > 0 && in >= c.lastIn && out >= c.lastOut {
			inRate = int64(float64(in-c.lastIn) / secs)
			outRate = int64(float64(out-c.lastOut) / secs)
		}
	}
	c.lastTime, c.lastIn, c.lastOut, c.haveNetwk = now, in, out, true
	return inRate, outRate
}

// Collect returns one sample. Individual probe failures yield zero values rather than errors.
func (c *Collector) Collect(ctx context.Context) client.MetricSample {
	now := time.Now().UTC()
	s := client.MetricSample{Time: now}
	if p, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(p) > 0 {
		s.CPU = p[0]
	}
	if v, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		s.RAM = v.UsedPercent
	}
	if d, err := disk.UsageWithContext(ctx, "/"); err == nil {
		s.Disk = d.UsedPercent
	}
	s.NetIn, s.NetOut = c.readNet(ctx, now)
	if l, err := load.AvgWithContext(ctx); err == nil {
		s.Load1m = l.Load1
	}
	if u, err := host.UptimeWithContext(ctx); err == nil {
		s.UptimeSec = int64(u)
	}
	return s
}
