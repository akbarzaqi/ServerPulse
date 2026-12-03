package alerts

import (
	"sort"
	"time"
)

const (
	// PredictionMinPoints is the minimum number of disk samples required for OLS regression.
	PredictionMinPoints = 2
	// PredictionMinSpan is the minimum time span required when fewer than 6 points are provided.
	PredictionMinSpan = 6 * time.Hour
	// PredictionTargetFull is the 100% disk exhaustion target.
	PredictionTargetFull = 100.0
	// PredictionTargetWarning is the 95% disk exhaustion warning target.
	PredictionTargetWarning = 95.0
)

// DiskPoint represents a timestamped disk usage percentage sample.
type DiskPoint struct {
	Time        time.Time
	DiskPercent float64
}

// PredictDiskExhaustion fits an ordinary least squares (OLS) linear trend to disk usage points
// and returns the estimated days until 100% disk full along with the growth slope (% per day).
// Returns nil ETA if there are insufficient points/span or if the slope is flat/negative (m <= 0).
func PredictDiskExhaustion(points []DiskPoint) (etaDays *float64, slopePerDay float64) {
	return PredictDiskExhaustionTo(points, PredictionTargetFull)
}

// PredictDiskExhaustionTo computes the OLS linear regression ETA in days until targetPercent is reached.
func PredictDiskExhaustionTo(points []DiskPoint, targetPercent float64) (etaDays *float64, slopePerDay float64) {
	if len(points) < PredictionMinPoints {
		return nil, 0
	}

	sorted := make([]DiskPoint, len(points))
	copy(sorted, points)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Time.Before(sorted[j].Time)
	})

	span := sorted[len(sorted)-1].Time.Sub(sorted[0].Time)
	if span <= 0 {
		return nil, 0
	}
	if span < PredictionMinSpan && len(sorted) < 6 {
		return nil, 0
	}

	t0 := sorted[0].Time
	n := float64(len(sorted))
	var sumX, sumY, sumXY, sumX2 float64
	for _, pt := range sorted {
		x := pt.Time.Sub(t0).Hours() / 24.0
		y := pt.DiskPercent
		sumX += x
		sumY += y
		sumXY += x * y
		sumX2 += x * x
	}

	denom := n*sumX2 - sumX*sumX
	if denom == 0 {
		return nil, 0
	}

	slope := (n*sumXY - sumX*sumY) / denom
	if slope <= 0 {
		return nil, slope
	}

	current := sorted[len(sorted)-1].DiskPercent
	if current >= targetPercent {
		zero := 0.0
		return &zero, slope
	}

	eta := (targetPercent - current) / slope
	return &eta, slope
}
