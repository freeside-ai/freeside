package cleanupprojection

import (
	"maps"
	"regexp"
	"strings"
)

var (
	mermaidStart = regexp.MustCompile("^[ \t]*```[ \t]*mermaid[ \t]*$")
	leftItem     = regexp.MustCompile(`(?:^|, )([^ ,]+) (held: .|ticked but not merged|double-bordered but not merged)`)
	chartClass   = regexp.MustCompile(`^[ \t]*class[ \t]+([a-zA-Z0-9_,-]+)[ \t]+(startable|fenced|owner)[ \t]*;?[ \t]*$`)
	borderedNode = regexp.MustCompile(`^[ \t]*([A-Za-z0-9_-]+)\[\["[^"]*"\]\][ \t]*;?[ \t]*$`)
	listedStart  = regexp.MustCompile(`^((?:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[0-9]+)(?: \([^)]*\))?(?:, |$)`)
)

type reportGuard struct {
	Input
	held map[string]bool
}

func (in reportGuard) validReport(decision, text, report string) bool {
	rest, ok := strings.CutPrefix(report, decision+"; ticked ")
	if !ok || strings.ContainsAny(report, "\r\n") {
		return false
	}
	ticks, rest, ok := strings.Cut(rest, "; double-bordered ")
	if !ok {
		return false
	}
	borders, rest, ok := strings.Cut(rest, "; startable now ")
	if !ok {
		return false
	}
	start, left, hasLeft := strings.Cut(rest, "; left ")
	if start == "" || (hasLeft && left == "") {
		return false
	}
	before, prior, ok := stableLines(in.Text, "")
	if !ok {
		return false
	}
	after, proposed, ok := stableLines(text, start)
	if !ok || len(before) != len(after) {
		return false
	}
	units := map[string]Unit{}
	mergedNodes := map[string]bool{}
	allMerged, anyOpen := true, false
	eligible := map[string]bool{}
	reasons := map[string]bool{}
	waits := map[string]bool{}
	for _, u := range in.Units {
		units[u.Ref] = u
		allMerged = allMerged && u.State == Merged
		anyOpen = anyOpen || u.State == Open
		mergedNodes[u.Node] = u.State == Merged
		delete(prior.startable, u.Node)
		if u.State != Open {
			continue
		}
		if prior.owner[u.Node] {
			reasons["owner-run"] = true
		}
		if prior.fenced[u.Node] {
			reasons["fenced"] = true
		}
		if prior.owner[u.Node] || prior.fenced[u.Node] {
			continue
		}
		if in.held[u.Ref] {
			reasons["held"] = true
			continue
		}
		eligible[u.Ref] = true
		for _, p := range u.StartsAfter {
			if p.State == Merged {
				continue
			}
			delete(eligible, u.Ref)
			ref := p.Key
			if number, local := strings.CutPrefix(ref, in.Repository+"#"); local {
				ref = "#" + number
			}
			waits[ref] = true
		}
	}
	if (start == "all units merged") != allMerged || (start == "no unit is open") != (!allMerged && !anyOpen) {
		return false
	}
	if !in.validMarkers(after, left) {
		return false
	}
	if why, empty := strings.CutPrefix(start, "every open unit "); empty {
		if !validEmptySet(why, reasons, waits) {
			return false
		}
	} else if anyOpen {
		for remaining := start; remaining != ""; {
			match := listedStart.FindStringSubmatch(remaining)
			if match == nil || !eligible[match[1]] {
				return false
			}
			delete(eligible, match[1])
			prior.startable[units[match[1]].Node] = true
			remaining = remaining[len(match[0]):]
		}
	}
	if len(eligible) != 0 || !maps.Equal(prior.startable, proposed.startable) {
		return false
	}
	ticked := map[string]bool{}
	if ticks != "none" {
		for ref := range strings.SplitSeq(ticks, ", ") {
			if ticked[ref] || units[ref].State != Merged {
				return false
			}
			ticked[ref] = true
		}
	}
	bordered := map[string]bool{}
	if borders != "none" {
		for id := range strings.SplitSeq(borders, ", ") {
			if !mergedNodes[id] || bordered[id] {
				return false
			}
			bordered[id] = true
		}
	}
	for i, item := range after {
		line := item.text
		if item == before[i] {
			continue
		}
		if ref, ok := strings.CutPrefix(line, "- [x] "); ok && item.units && before[i].units && before[i].text == "- [ ] "+ref && ticked[strings.TrimSpace(ref)] {
			delete(ticked, strings.TrimSpace(ref))
			continue
		}
		if node := borderedNode.FindStringSubmatch(strings.TrimSuffix(line, "\r")); item.chart && before[i].chart && node != nil && bordered[node[1]] {
			single := strings.Replace(strings.Replace(line, `[["`, `["`, 1), `"]]`, `"]`, 1)
			if single == before[i].text {
				delete(bordered, node[1])
				continue
			}
		}
		return false
	}
	return len(ticked) == 0 && len(bordered) == 0
}

func (in reportGuard) validMarkers(lines []trackerLine, left string) bool {
	ticks, borders := map[string]bool{}, map[string]bool{}
	for _, line := range lines {
		if line.units && (strings.HasPrefix(line.text, "- [x] ") || strings.HasPrefix(line.text, "- [X] ")) {
			ticks[strings.TrimSpace(line.text[6:])] = true
		}
		if line.chart {
			if m := borderedNode.FindStringSubmatch(strings.TrimSuffix(line.text, "\r")); m != nil {
				borders[m[1]] = true
			}
		}
	}
	var expected []string
	for _, u := range in.Units {
		if u.State == Merged {
			if !ticks[u.Ref] || !borders[u.Node] {
				return false
			}
			continue
		}
		if ticks[u.Ref] {
			expected = append(expected, u.Ref+" ticked but not merged")
		}
		if borders[u.Node] {
			expected = append(expected, u.Node+" double-bordered but not merged")
		}
		if in.held[u.Ref] {
			expected = append(expected, u.Ref+" held: ")
		}
	}
	items := leftItem.FindAllStringSubmatchIndex(left, -1)
	if len(items) != len(expected) || len(items) == 0 && left != "" {
		return false
	}
	for i, want := range expected {
		end := len(left)
		if i+1 < len(items) {
			end = items[i+1][0]
		}
		if i == 0 && items[i][0] != 0 {
			return false
		}
		actual := left[items[i][2]:end]
		if strings.HasSuffix(want, " held: ") {
			if !strings.HasPrefix(actual, want) || len(actual) == len(want) {
				return false
			}
		} else if actual != want {
			return false
		}
	}
	return true
}

func validEmptySet(why string, expected, allowed map[string]bool) bool {
	reasons, waits, waiting := strings.Cut(why, "waits on ")
	if waiting != (len(allowed) > 0) {
		return false
	}
	if waiting {
		for ref := range strings.SplitSeq(waits, ", ") {
			if !allowed[ref] {
				return false
			}
			delete(allowed, ref)
		}
		if len(allowed) != 0 {
			return false
		}
		if reasons == "" {
			return len(expected) == 0
		}
	}
	list, ok := strings.CutPrefix(reasons, "is ")
	if !ok || list == "" {
		return false
	}
	if waiting {
		list, ok = strings.CutSuffix(list, " or ")
		if !ok {
			return false
		}
		list = strings.TrimSuffix(list, ",")
	}
	list = strings.NewReplacer(", or ", ", ", " or ", ", ").Replace(list)
	for reason := range strings.SplitSeq(list, ", ") {
		if !expected[reason] {
			return false
		}
		delete(expected, reason)
	}
	return len(expected) == 0
}

type trackerLine struct {
	text         string
	units, chart bool
}

type classes struct {
	startable, owner, fenced map[string]bool
}

func stableLines(text, start string) ([]trackerLine, classes, bool) {
	chart := classes{map[string]bool{}, map[string]bool{}, map[string]bool{}}
	var result []trackerLine
	units, inside, finished := false, false, false
	seenUnits, seenStatus := false, false
	status, bullet, continuation := false, false, false
	for line := range strings.SplitSeq(text, "\n") {
		body := strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(body, "## ") {
			status = !seenStatus && strings.TrimSpace(body) == "## Status"
			seenStatus = seenStatus || status
			units = !seenUnits && strings.TrimSpace(body) == "## Units"
			seenUnits = seenUnits || units
			inside = false
		}
		if status && !finished && !inside && mermaidStart.MatchString(body) {
			inside = true
		}
		if inside && strings.TrimSpace(body) == "```" {
			inside = false
			finished = true
		}
		if match := chartClass.FindStringSubmatch(body); inside && match != nil {
			for node := range strings.SplitSeq(match[1], ",") {
				switch match[2] {
				case "startable":
					chart.startable[node] = true
				case "owner":
					chart.owner[node] = true
				case "fenced":
					chart.fenced[node] = true
				}
			}
			if match[2] == "startable" {
				continue
			}
		}
		if status && !inside && !bullet && strings.HasPrefix(body, "- **Startable now:**") {
			if start != "" && body != "- **Startable now:** "+start+"." {
				return nil, chart, false
			}
			result = append(result, trackerLine{text: "- **Startable now:**" + strings.TrimPrefix(line, body)})
			bullet = true
			continuation = start == ""
			continue
		}
		if continuation && strings.TrimLeft(body, " \t") != body && strings.TrimSpace(body) != "" {
			continue
		}
		continuation = false
		result = append(result, trackerLine{line, units, inside})
	}
	return result, chart, bullet
}
