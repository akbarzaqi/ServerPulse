package alerts

import "math"

const (
	// AnomalyMinBaselinePoints is the minimum number of historical points required before z-score evaluation.
	AnomalyMinBaselinePoints = 30
	// AnomalyZScoreThreshold is the number of standard deviations above the mean required to trigger.
	AnomalyZScoreThreshold = 3.0
	// AnomalyMinFloorCPURAM is the minimum absolute percentage-point delta above baseline mean for CPU/RAM.
	AnomalyMinFloorCPURAM = 10.0
	// AnomalyMinFloorLoad is the minimum absolute load delta above baseline mean for load_1m.
	AnomalyMinFloorLoad = 0.5
	// AnomalyFlatBaselineZScore is the finite z-score reported when a zero-variance baseline spikes above minFloorDelta.
	AnomalyFlatBaselineZScore = 999.0
)

// DetectAnomaly checks whether current is a statistically significant upward anomaly
// against baseline using a 3-sigma z-score combined with a minimum absolute floor delta
// to prevent false positives on flat/idle servers (e.g. 2.0% -> 4.5% CPU).
func DetectAnomaly(baseline []float64, current float64, minFloorDelta float64) (isAnomaly bool, zScore float64) {
	n := len(baseline)
	if n < AnomalyMinBaselinePoints {
		return false, 0
	}

	var sum float64
	for _, v := range baseline {
		sum += v
	}
	mean := sum / float64(n)

	var sqDiffSum float64
	for _, v := range baseline {
		d := v - mean
		sqDiffSum += d * d
	}
	stdDev := math.Sqrt(sqDiffSum / float64(n))

	delta := current - mean
	if delta < minFloorDelta {
		if stdDev > 0 {
			return false, delta / stdDev
		}
		return false, 0
	}

	if stdDev == 0 {
		if current > mean {
			return true, AnomalyFlatBaselineZScore
		}
		return false, 0
	}

	zScore = delta / stdDev
	isAnomaly = current > mean+AnomalyZScoreThreshold*stdDev && delta >= minFloorDelta
	return isAnomaly, zScore
}
