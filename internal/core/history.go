package core

import (
	"path/filepath"
	"time"
)

type HistoryPoint struct {
	At      string  `json:"at"`
	Percent float64 `json:"percent"`
}

type historySample struct {
	At      int64   `json:"at"`
	Percent float64 `json:"percent"`
}

type historyData map[string]map[string][]historySample

const (
	historyKeep      = 8 * 24 * time.Hour
	historyMinGap    = 30 * time.Minute
	historyMaxPoints = 48
	historyLockWait  = 2 * time.Second
	sessionPeriod    = 5 * time.Hour
	weeklyPeriod     = 7 * 24 * time.Hour
)

func (c *Config) historyFile() string { return filepath.Join(c.Dir, "usage-history.json") }
func (c *Config) historyLock() string { return filepath.Join(c.Dir, "usage-history.lock") }

func windowPeriod(w Window) time.Duration {
	if w.Group == "session" {
		return sessionPeriod
	}
	return weeklyPeriod
}

func (c *Config) readHistory() historyData {
	out := historyData{}
	if _, err := readJSONFile(c.historyFile(), &out); err != nil {
		return historyData{}
	}
	return out
}

func appendHistory(data historyData, key string, windows []Window, fetchedAt, now time.Time) bool {
	changed := false
	at := fetchedAt.UnixMilli()
	cutoff := now.Add(-historyKeep).UnixMilli()
	for _, w := range windows {
		if !w.Known {
			continue
		}
		samples := data[key][w.Key]
		if n := len(samples); n > 0 {
			last := samples[n-1]
			if at <= last.At || (last.Percent == w.Percent && at-last.At < historyMinGap.Milliseconds()) {
				continue
			}
		}
		samples = append(samples, historySample{At: at, Percent: w.Percent})
		first := 0
		for first < len(samples)-1 && samples[first].At < cutoff {
			first++
		}
		if data[key] == nil {
			data[key] = map[string][]historySample{}
		}
		data[key][w.Key] = samples[first:]
		changed = true
	}
	return changed
}

func (c *Config) recordHistory(results []*Result, now time.Time) {
	var data historyData
	record := func() error {
		data = c.readHistory()
		changed := false
		for _, res := range results {
			if res == nil || res.Record == nil || res.FetchedAt == 0 || len(res.Usage) == 0 {
				continue
			}
			windows := NormalizeWindows(res.Usage, now)
			if appendHistory(data, res.Record.StoreKey(), windows, time.UnixMilli(res.FetchedAt), now) {
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return writePrivateJSON(c.historyFile(), data)
	}
	if err := withFileLockTimeout(c.historyLock(), historyLockWait, record); err != nil || data == nil {
		data = c.readHistory()
	}
	for _, res := range results {
		if res != nil && res.Record != nil {
			res.history = data[res.Record.StoreKey()]
		}
	}
}

func attachHistory(windows []Window, samples map[string][]historySample, now time.Time) []Window {
	out := make([]Window, len(windows))
	copy(out, windows)
	for i, w := range out {
		reset, ok := w.ResetTime()
		if !ok {
			continue
		}
		opened := reset.Add(-windowPeriod(w))
		out[i].OpenedAt = opened.UTC().Format(time.RFC3339)
		var points []HistoryPoint
		for _, s := range samples[w.Key] {
			if s.At < opened.UnixMilli() || s.At > now.UnixMilli() {
				continue
			}
			points = append(points, HistoryPoint{At: time.UnixMilli(s.At).UTC().Format(time.RFC3339), Percent: s.Percent})
		}
		out[i].History = thinHistory(points, historyMaxPoints)
	}
	return out
}

func thinHistory(points []HistoryPoint, limit int) []HistoryPoint {
	if len(points) <= limit {
		return points
	}
	out := make([]HistoryPoint, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, points[i*(len(points)-1)/(limit-1)])
	}
	return out
}

func WindowsWithHistory(res *Result, now time.Time) []Window {
	return attachHistory(NormalizeWindows(res.Usage, now), res.history, now)
}
