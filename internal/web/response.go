package web

import (
	"fmt"
	"strings"
	"time"

	"github.com/Gallileee/pulsewatch/internal/store"
)

// The response-time chart covers a week, up to now, in steps of 3 hours.
const (
	responseStep  = 3 * time.Hour
	responseSteps = 7 * 24 / 3
)

// ResponseView is the response times of a target's good checks over the last week.
type ResponseView struct {
	MedianMs float64 `json:"median_ms"`
	P95Ms    float64 `json:"p95_ms"`
	Checks   int     `json:"checks"`
	// Chart is nil until there are two steps to compare.
	Chart *ResponseChart `json:"-"`
}

// ResponseChart is drawn in a box of Width × Height, stretched to the card. Each step is as wide
// as its three hours, and one without good checks is a gap.
type ResponseChart struct {
	Width, Height int
	Median        string // an SVG path: the median of each step
	Band          string // an SVG path: from the median to the 95th percentile
	TopMs         float64
	Steps         []ResponseStep
}

// ResponseStep is where a step's tooltip goes.
type ResponseStep struct {
	X, Width int
	Label    string
}

// responseView is nil when there was no good check.
func responseView(st *store.Store, id string, now time.Time) *ResponseView {
	from := now.UTC().Truncate(responseStep).Add(-(responseSteps - 1) * responseStep)
	steps := st.Latencies(id, from, responseStep, responseSteps)
	week := store.Latencies{}
	for _, l := range steps {
		week.Merge(l)
	}
	if week.Count() == 0 {
		return nil
	}
	return &ResponseView{MedianMs: round(week.Quantile(0.5), 1), P95Ms: round(week.Quantile(0.95), 1),
		Checks: week.Count(), Chart: responseChart(steps, from)}
}

func responseChart(steps []store.Latencies, from time.Time) *ResponseChart {
	const stepWidth, height = 10, 56
	c := &ResponseChart{Width: stepWidth * len(steps), Height: height}
	median, p95 := make([]float64, len(steps)), make([]float64, len(steps))
	for i, l := range steps {
		if l.Count() == 0 {
			continue
		}
		median[i], p95[i] = l.Quantile(0.5), l.Quantile(0.95)
		c.TopMs = max(c.TopMs, p95[i])
		start := from.Add(time.Duration(i) * responseStep)
		c.Steps = append(c.Steps, ResponseStep{X: i * stepWidth, Width: stepWidth,
			Label: fmt.Sprintf("%s: median %s, 95 %% within %s (%s)", span(start, start.Add(responseStep)),
				Milliseconds(median[i]), Milliseconds(p95[i]), Count(l.Count(), "good check"))})
	}
	if len(c.Steps) < 2 {
		return nil
	}
	y := func(ms float64) float64 { return height - 1 - ms/c.TopMs*(height-2) }
	var line, band strings.Builder
	for i := 0; i < len(steps); i++ {
		if steps[i].Count() == 0 {
			continue
		}
		// A run of steps with data: the line and the band's top go right, its bottom comes back.
		first := i
		for ; i < len(steps) && steps[i].Count() > 0; i++ {
			lineTo, bandTo := "V", "V"
			if i == first {
				lineTo = fmt.Sprintf("M%d ", i*stepWidth)
				bandTo = lineTo
			}
			fmt.Fprintf(&line, "%s%.1f H%d ", lineTo, y(median[i]), (i+1)*stepWidth)
			fmt.Fprintf(&band, "%s%.1f H%d ", bandTo, y(p95[i]), (i+1)*stepWidth)
		}
		for j := i - 1; j >= first; j-- {
			fmt.Fprintf(&band, "V%.1f H%d ", y(median[j]), j*stepWidth)
		}
		band.WriteString("Z ")
	}
	c.Median, c.Band = strings.TrimSpace(line.String()), strings.TrimSpace(band.String())
	return c
}
