package cordon

import (
	"strconv"
	"strings"
)

func checkProbeReport(spec probeSpec, output []byte, exitCode int) (probeFound, error) {
	const report = "probe report"
	expected := spec.checks()
	if len(expected) == 0 && !spec.Detach {
		return probeFound{}, failure(report, "the spec has no checks")
	}
	known := make(map[string]bool, len(expected))
	for _, c := range expected {
		known[c] = true
	}
	seen := make(map[string]int, len(expected))
	var found probeFound
	for line := range strings.Lines(string(output)) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "  (") && strings.HasSuffix(line, ")") {
			continue
		}
		if name, ok := strings.CutPrefix(line, "ok "); ok && known[name] {
			seen[name]++
			continue
		}
		if rest, ok := strings.CutPrefix(line, "FAIL "); ok {
			if name, detail, _ := strings.Cut(rest, ": "); known[name] {
				return probeFound{}, failure(name, "%s", detail)
			}
		}
		if rest, ok := strings.CutPrefix(line, "detached "); ok && spec.Detach && found.detached == nil {
			if d, ok := parseDetached(rest); ok {
				found.detached = &d
				continue
			}
		}
		if rest, ok := strings.CutPrefix(line, "pixel "); ok && spec.Desktop != nil && found.pixel == nil {
			if c, ok := parsePixel(rest); ok {
				found.pixel = &c
				continue
			}
		}
		return probeFound{}, failure(report, "unexpected line %q", line)
	}
	for _, c := range expected {
		if seen[c] != 1 {
			return probeFound{}, failure(c, "the report proves it %d times, want once", seen[c])
		}
	}
	if spec.Desktop != nil && found.pixel == nil {
		return probeFound{}, failure(checkCapture, "the probe printed no pixel")
	}
	if spec.Detach && found.detached == nil {
		return probeFound{}, failure(checkDetached, "the probe named no detached process")
	}
	if exitCode != 0 {
		return probeFound{}, failure(report, "the probe exited %d with every check ok", exitCode)
	}
	return found, nil
}

type probeFound struct {
	detached *probeStandIn
	pixel    *rgb
}

const checkDetached = "detached process ended"

func parseDetached(rest string) (probeStandIn, bool) {
	pidText, startText, ok := strings.Cut(rest, " ")
	if !ok {
		return probeStandIn{}, false
	}
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 1 || strconv.Itoa(pid) != pidText {
		return probeStandIn{}, false
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start <= 0 || strconv.FormatInt(start, 10) != startText {
		return probeStandIn{}, false
	}
	return probeStandIn{Pid: pid, Start: start}, true
}

func parsePixel(rest string) (rgb, bool) {
	var c rgb
	parts := strings.Split(rest, " ")
	if len(parts) != len(c) {
		return rgb{}, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > 255 || strconv.Itoa(n) != part {
			return rgb{}, false
		}
		c[i] = n
	}
	return c, true
}
