package availability

import (
	"slices"
	"time"
)

type span struct{ start, end time.Time }

func (s span) empty() bool { return !s.end.After(s.start) }

func unionOf(spans []span) []span {
	sorted := make([]span, 0, len(spans))
	for _, s := range spans {
		if !s.empty() {
			sorted = append(sorted, s)
		}
	}
	slices.SortFunc(sorted, func(a, b span) int { return a.start.Compare(b.start) })
	var out []span
	for _, s := range sorted {
		if n := len(out); n > 0 && !s.start.After(out[n-1].end) {
			if s.end.After(out[n-1].end) {
				out[n-1].end = s.end
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func clipTo(spans []span, bound span) []span {
	var out []span
	for _, s := range spans {
		c := span{start: latest(s.start, bound.start), end: earliest(s.end, bound.end)}
		if !c.empty() {
			out = append(out, c)
		}
	}
	return out
}

func subtract(from, remove []span) []span {
	remove = unionOf(remove)
	var out []span
	for _, s := range unionOf(from) {
		rest := s
		for _, r := range remove {
			if !r.end.After(rest.start) || !r.start.Before(rest.end) {
				continue
			}
			if r.start.After(rest.start) {
				out = append(out, span{start: rest.start, end: r.start})
			}
			rest.start = r.end
			if rest.empty() {
				break
			}
		}
		if !rest.empty() {
			out = append(out, rest)
		}
	}
	return out
}

func seconds(spans []span) int64 {
	var total time.Duration
	for _, s := range unionOf(spans) {
		total += s.end.Sub(s.start)
	}
	return int64(total / time.Second)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
