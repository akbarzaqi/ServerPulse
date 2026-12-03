package metrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	Range1h  = "1h"
	Range24h = "24h"
	Range7d  = "7d"

	SourceRaw       = "metrics"
	SourceAggregate = "metrics_1m"
)

var (
	ErrInvalidRange = errors.New("invalid metrics range: must be 1h, 24h, or 7d")
)

// MetricSample represents a single raw telemetry point ingested from a host agent.
type MetricSample struct {
	Time      time.Time `json:"time"`
	ServerID  uuid.UUID `json:"server_id,omitempty"`
	CPU       float64   `json:"cpu"`
	RAM       float64   `json:"ram"`
	Disk      float64   `json:"disk"`
	NetIn     int64     `json:"net_in"`
	NetOut    int64     `json:"net_out"`
	Load1m    float64   `json:"load_1m"`
	UptimeSec int64     `json:"uptime_sec"`
}

// MetricPoint is a unified time-series point returned by metrics range queries.
// For raw queries (1h), values are exact samples and UptimeSec is populated.
// For aggregated queries (24h, 7d), values are 1-minute averages with Min/Max populated.
type MetricPoint struct {
	Time      time.Time `json:"time"`
	CPU       float64   `json:"cpu"`
	CPUMax    *float64  `json:"cpu_max,omitempty"`
	CPUMin    *float64  `json:"cpu_min,omitempty"`
	RAM       float64   `json:"ram"`
	RAMMax    *float64  `json:"ram_max,omitempty"`
	RAMMin    *float64  `json:"ram_min,omitempty"`
	Disk      float64   `json:"disk"`
	DiskMax   *float64  `json:"disk_max,omitempty"`
	DiskMin   *float64  `json:"disk_min,omitempty"`
	NetIn     int64     `json:"net_in"`
	NetInMax  *int64    `json:"net_in_max,omitempty"`
	NetInMin  *int64    `json:"net_in_min,omitempty"`
	NetOut    int64     `json:"net_out"`
	NetOutMax *int64    `json:"net_out_max,omitempty"`
	NetOutMin *int64    `json:"net_out_min,omitempty"`
	Load1m    float64   `json:"load_1m"`
	Load1mMax *float64  `json:"load_1m_max,omitempty"`
	Load1mMin *float64  `json:"load_1m_min,omitempty"`
	UptimeSec *int64    `json:"uptime_sec,omitempty"`
}

// Store defines persistence and time-series query operations for metrics.
type Store interface {
	InsertBatch(ctx context.Context, serverID uuid.UUID, samples []MetricSample) error
	QueryRaw(ctx context.Context, serverID uuid.UUID, since time.Time) ([]MetricPoint, error)
	QueryAggregated(ctx context.Context, serverID uuid.UUID, since time.Time) ([]MetricPoint, error)
}

// PGStore is a TimescaleDB-backed implementation of Store.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore creates a new TimescaleDB metrics store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

var metricColumns = []string{
	"time",
	"server_id",
	"cpu",
	"ram",
	"disk",
	"net_in",
	"net_out",
	"load_1m",
	"uptime_sec",
}

// InsertBatch bulk-inserts metric samples into the TimescaleDB metrics hypertable via COPY.
func (s *PGStore) InsertBatch(ctx context.Context, serverID uuid.UUID, samples []MetricSample) error {
	if s.pool == nil {
		return errors.New("metrics store: nil database pool")
	}
	if len(samples) == 0 {
		return nil
	}

	_, err := s.pool.CopyFrom(
		ctx,
		pgx.Identifier{"metrics"},
		metricColumns,
		pgx.CopyFromSlice(len(samples), func(i int) ([]any, error) {
			sm := samples[i]
			return []any{
				sm.Time.UTC(),
				serverID,
				float32(sm.CPU),
				float32(sm.RAM),
				float32(sm.Disk),
				sm.NetIn,
				sm.NetOut,
				float32(sm.Load1m),
				sm.UptimeSec,
			}, nil
		}),
	)
	if err != nil {
		return fmt.Errorf("metrics store: copy batch: %w", err)
	}
	return nil
}

// QueryRaw reads raw metric samples from the metrics hypertable (used for 1h range).
func (s *PGStore) QueryRaw(ctx context.Context, serverID uuid.UUID, since time.Time) ([]MetricPoint, error) {
	if s.pool == nil {
		return nil, errors.New("metrics store: nil database pool")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT time, cpu, ram, disk, net_in, net_out, load_1m, uptime_sec
		FROM metrics
		WHERE server_id = $1 AND time >= $2
		ORDER BY time ASC
	`, serverID, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("metrics store: query raw: %w", err)
	}
	defer rows.Close()

	points := make([]MetricPoint, 0)
	for rows.Next() {
		var (
			pt     MetricPoint
			uptime int64
		)
		if err := rows.Scan(
			&pt.Time,
			&pt.CPU,
			&pt.RAM,
			&pt.Disk,
			&pt.NetIn,
			&pt.NetOut,
			&pt.Load1m,
			&uptime,
		); err != nil {
			return nil, fmt.Errorf("metrics store: scan raw row: %w", err)
		}
		pt.UptimeSec = &uptime
		points = append(points, pt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("metrics store: raw rows: %w", err)
	}
	return points, nil
}

// QueryAggregated reads 1-minute rollup buckets from the metrics_1m continuous aggregate (used for 24h and 7d ranges).
func (s *PGStore) QueryAggregated(ctx context.Context, serverID uuid.UUID, since time.Time) ([]MetricPoint, error) {
	if s.pool == nil {
		return nil, errors.New("metrics store: nil database pool")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT
			bucket,
			cpu_avg, cpu_max, cpu_min,
			ram_avg, ram_max, ram_min,
			disk_avg, disk_max, disk_min,
			COALESCE(ROUND(net_in_avg)::bigint, 0), net_in_max, net_in_min,
			COALESCE(ROUND(net_out_avg)::bigint, 0), net_out_max, net_out_min,
			load_1m_avg, load_1m_max, load_1m_min
		FROM metrics_1m
		WHERE server_id = $1 AND bucket >= $2
		ORDER BY bucket ASC
	`, serverID, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("metrics store: query aggregated: %w", err)
	}
	defer rows.Close()

	points := make([]MetricPoint, 0)
	for rows.Next() {
		var (
			pt        MetricPoint
			cpuMax    float64
			cpuMin    float64
			ramMax    float64
			ramMin    float64
			diskMax   float64
			diskMin   float64
			netInMax  int64
			netInMin  int64
			netOutMax int64
			netOutMin int64
			loadMax   float64
			loadMin   float64
		)
		if err := rows.Scan(
			&pt.Time,
			&pt.CPU, &cpuMax, &cpuMin,
			&pt.RAM, &ramMax, &ramMin,
			&pt.Disk, &diskMax, &diskMin,
			&pt.NetIn, &netInMax, &netInMin,
			&pt.NetOut, &netOutMax, &netOutMin,
			&pt.Load1m, &loadMax, &loadMin,
		); err != nil {
			return nil, fmt.Errorf("metrics store: scan aggregated row: %w", err)
		}
		pt.CPUMax, pt.CPUMin = &cpuMax, &cpuMin
		pt.RAMMax, pt.RAMMin = &ramMax, &ramMin
		pt.DiskMax, pt.DiskMin = &diskMax, &diskMin
		pt.NetInMax, pt.NetInMin = &netInMax, &netInMin
		pt.NetOutMax, pt.NetOutMin = &netOutMax, &netOutMin
		pt.Load1mMax, pt.Load1mMin = &loadMax, &loadMin
		points = append(points, pt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("metrics store: aggregated rows: %w", err)
	}
	return points, nil
}

// MemoryStore is a concurrency-safe in-memory Store for unit tests.
type MemoryStore struct {
	mu                sync.RWMutex
	samples           map[uuid.UUID][]MetricSample
	rawQueryCount     int
	aggQueryCount     int
}

// NewMemoryStore creates an empty in-memory metrics Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		samples: make(map[uuid.UUID][]MetricSample),
	}
}

// RawQueryCount returns the number of times QueryRaw was invoked.
func (m *MemoryStore) RawQueryCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rawQueryCount
}

// AggregatedQueryCount returns the number of times QueryAggregated was invoked.
func (m *MemoryStore) AggregatedQueryCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.aggQueryCount
}

func (m *MemoryStore) InsertBatch(_ context.Context, serverID uuid.UUID, samples []MetricSample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sm := range samples {
		cp := sm
		cp.ServerID = serverID
		cp.Time = sm.Time.UTC()
		m.samples[serverID] = append(m.samples[serverID], cp)
	}
	return nil
}

func (m *MemoryStore) QueryRaw(_ context.Context, serverID uuid.UUID, since time.Time) ([]MetricPoint, error) {
	m.mu.Lock()
	m.rawQueryCount++
	list := m.samples[serverID]
	copied := make([]MetricSample, 0, len(list))
	for _, sm := range list {
		if !sm.Time.Before(since.UTC()) {
			copied = append(copied, sm)
		}
	}
	m.mu.Unlock()

	sort.Slice(copied, func(i, j int) bool {
		return copied[i].Time.Before(copied[j].Time)
	})

	points := make([]MetricPoint, 0, len(copied))
	for _, sm := range copied {
		uptime := sm.UptimeSec
		points = append(points, MetricPoint{
			Time:      sm.Time,
			CPU:       sm.CPU,
			RAM:       sm.RAM,
			Disk:      sm.Disk,
			NetIn:     sm.NetIn,
			NetOut:    sm.NetOut,
			Load1m:    sm.Load1m,
			UptimeSec: &uptime,
		})
	}
	return points, nil
}

func (m *MemoryStore) QueryAggregated(_ context.Context, serverID uuid.UUID, since time.Time) ([]MetricPoint, error) {
	m.mu.Lock()
	m.aggQueryCount++
	list := m.samples[serverID]
	filtered := make([]MetricSample, 0, len(list))
	for _, sm := range list {
		if !sm.Time.Before(since.UTC()) {
			filtered = append(filtered, sm)
		}
	}
	m.mu.Unlock()

	type bucketAcc struct {
		bucket    time.Time
		count     int
		cpuSum    float64
		cpuMax    float64
		cpuMin    float64
		ramSum    float64
		ramMax    float64
		ramMin    float64
		diskSum   float64
		diskMax   float64
		diskMin   float64
		netInSum  int64
		netInMax  int64
		netInMin  int64
		netOutSum int64
		netOutMax int64
		netOutMin int64
		loadSum   float64
		loadMax   float64
		loadMin   float64
	}

	buckets := make(map[time.Time]*bucketAcc)
	for _, sm := range filtered {
		b := sm.Time.UTC().Truncate(time.Minute)
		acc, ok := buckets[b]
		if !ok {
			buckets[b] = &bucketAcc{
				bucket:    b,
				count:     1,
				cpuSum:    sm.CPU,
				cpuMax:    sm.CPU,
				cpuMin:    sm.CPU,
				ramSum:    sm.RAM,
				ramMax:    sm.RAM,
				ramMin:    sm.RAM,
				diskSum:   sm.Disk,
				diskMax:   sm.Disk,
				diskMin:   sm.Disk,
				netInSum:  sm.NetIn,
				netInMax:  sm.NetIn,
				netInMin:  sm.NetIn,
				netOutSum: sm.NetOut,
				netOutMax: sm.NetOut,
				netOutMin: sm.NetOut,
				loadSum:   sm.Load1m,
				loadMax:   sm.Load1m,
				loadMin:   sm.Load1m,
			}
			continue
		}
		acc.count++
		acc.cpuSum += sm.CPU
		acc.cpuMax = math.Max(acc.cpuMax, sm.CPU)
		acc.cpuMin = math.Min(acc.cpuMin, sm.CPU)
		acc.ramSum += sm.RAM
		acc.ramMax = math.Max(acc.ramMax, sm.RAM)
		acc.ramMin = math.Min(acc.ramMin, sm.RAM)
		acc.diskSum += sm.Disk
		acc.diskMax = math.Max(acc.diskMax, sm.Disk)
		acc.diskMin = math.Min(acc.diskMin, sm.Disk)
		acc.netInSum += sm.NetIn
		if sm.NetIn > acc.netInMax {
			acc.netInMax = sm.NetIn
		}
		if sm.NetIn < acc.netInMin {
			acc.netInMin = sm.NetIn
		}
		acc.netOutSum += sm.NetOut
		if sm.NetOut > acc.netOutMax {
			acc.netOutMax = sm.NetOut
		}
		if sm.NetOut < acc.netOutMin {
			acc.netOutMin = sm.NetOut
		}
		acc.loadSum += sm.Load1m
		acc.loadMax = math.Max(acc.loadMax, sm.Load1m)
		acc.loadMin = math.Min(acc.loadMin, sm.Load1m)
	}

	keys := make([]time.Time, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].Before(keys[j])
	})

	points := make([]MetricPoint, 0, len(keys))
	for _, k := range keys {
		acc := buckets[k]
		n := float64(acc.count)
		cpuMax, cpuMin := acc.cpuMax, acc.cpuMin
		ramMax, ramMin := acc.ramMax, acc.ramMin
		diskMax, diskMin := acc.diskMax, acc.diskMin
		netInMax, netInMin := acc.netInMax, acc.netInMin
		netOutMax, netOutMin := acc.netOutMax, acc.netOutMin
		loadMax, loadMin := acc.loadMax, acc.loadMin

		points = append(points, MetricPoint{
			Time:      acc.bucket,
			CPU:       acc.cpuSum / n,
			CPUMax:    &cpuMax,
			CPUMin:    &cpuMin,
			RAM:       acc.ramSum / n,
			RAMMax:    &ramMax,
			RAMMin:    &ramMin,
			Disk:      acc.diskSum / n,
			DiskMax:   &diskMax,
			DiskMin:   &diskMin,
			NetIn:     int64(math.Round(float64(acc.netInSum) / n)),
			NetInMax:  &netInMax,
			NetInMin:  &netInMin,
			NetOut:    int64(math.Round(float64(acc.netOutSum) / n)),
			NetOutMax: &netOutMax,
			NetOutMin: &netOutMin,
			Load1m:    acc.loadSum / n,
			Load1mMax: &loadMax,
			Load1mMin: &loadMin,
		})
	}
	return points, nil
}
