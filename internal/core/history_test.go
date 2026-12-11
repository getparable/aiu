package core

import (
	"testing"
	"time"
)

func TestAppendHistory(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	window := func(percent float64) []Window {
		return []Window{{Key: "weekly_all", Group: "weekly", Percent: percent, Known: true}}
	}
	tests := []struct {
		name    string
		seed    []historySample
		windows []Window
		at      time.Time
		want    []float64
	}{
		{"first reading", nil, window(10), base, []float64{10}},
		{"changed percent", []historySample{{At: base.UnixMilli(), Percent: 10}}, window(12), base.Add(5 * time.Minute), []float64{10, 12}},
		{"unchanged soon after", []historySample{{At: base.UnixMilli(), Percent: 10}}, window(10), base.Add(5 * time.Minute), []float64{10}},
		{"unchanged after the gap", []historySample{{At: base.UnixMilli(), Percent: 10}}, window(10), base.Add(31 * time.Minute), []float64{10, 10}},
		{"same reading served from cache", []historySample{{At: base.UnixMilli(), Percent: 10}}, window(12), base, []float64{10}},
		{"unknown percent", nil, []Window{{Key: "weekly_all", Group: "weekly"}}, base, nil},
		{"old samples pruned", []historySample{{At: base.Add(-9 * 24 * time.Hour).UnixMilli(), Percent: 90}, {At: base.Add(-time.Hour).UnixMilli(), Percent: 5}}, window(6), base, []float64{5, 6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := historyData{}
			if tt.seed != nil {
				data["a"] = map[string][]historySample{"weekly_all": tt.seed}
			}
			appendHistory(data, "a", tt.windows, tt.at, tt.at)
			got := data["a"]["weekly_all"]
			if len(got) != len(tt.want) {
				t.Fatalf("samples = %v, want percents %v", got, tt.want)
			}
			for i, s := range got {
				if s.Percent != tt.want[i] {
					t.Fatalf("samples = %v, want percents %v", got, tt.want)
				}
			}
		})
	}
}

func TestAppendHistoryKeepsAccountsApart(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	data := historyData{}
	appendHistory(data, "a", []Window{{Key: "weekly_all", Percent: 10, Known: true}}, now, now)
	appendHistory(data, "b", []Window{{Key: "weekly_all", Percent: 70, Known: true}}, now, now)
	if a, b := data["a"]["weekly_all"], data["b"]["weekly_all"]; len(a) != 1 || len(b) != 1 || a[0].Percent != 10 || b[0].Percent != 70 {
		t.Fatalf("a = %v, b = %v", a, b)
	}
}

func TestAttachHistory(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	reset := now.Add(5 * 24 * time.Hour)
	opened := reset.Add(-weeklyPeriod)
	samples := map[string][]historySample{"weekly_all": {
		{At: opened.Add(-time.Hour).UnixMilli(), Percent: 95},
		{At: opened.Add(time.Hour).UnixMilli(), Percent: 2},
		{At: now.Add(-time.Minute).UnixMilli(), Percent: 20},
	}}
	windows := []Window{
		{Key: "weekly_all", Group: "weekly", Percent: 20, Known: true, ResetsAt: reset.Format(time.RFC3339)},
		{Key: "idle", Group: "session", Known: true},
	}
	got := attachHistory(windows, samples, now)
	if got[0].OpenedAt != opened.Format(time.RFC3339) {
		t.Fatalf("openedAt = %q, want %q", got[0].OpenedAt, opened.Format(time.RFC3339))
	}
	if len(got[0].History) != 2 || got[0].History[0].Percent != 2 || got[0].History[1].Percent != 20 {
		t.Fatalf("history = %v, want the two samples inside the current window", got[0].History)
	}
	if got[1].OpenedAt != "" || got[1].History != nil {
		t.Fatalf("window without a reset got history: %+v", got[1])
	}
	if windows[0].History != nil {
		t.Fatal("attachHistory changed its input")
	}
}

func TestThinHistoryKeepsEnds(t *testing.T) {
	points := make([]HistoryPoint, 500)
	for i := range points {
		points[i].Percent = float64(i)
	}
	got := thinHistory(points, historyMaxPoints)
	if len(got) != historyMaxPoints || got[0].Percent != 0 || got[len(got)-1].Percent != 499 {
		t.Fatalf("len = %d, first = %v, last = %v", len(got), got[0], got[len(got)-1])
	}
}
