package agenttree

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func lines(path string, body []byte) ([][]string, error) {
	if len(body) == 0 {
		return nil, nil
	}
	if body[len(body)-1] != '\n' {
		return nil, fmt.Errorf("%s does not end with a newline: %w", path, ErrMalformed)
	}
	var out [][]string
	for _, line := range strings.Split(string(body[:len(body)-1]), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			return nil, fmt.Errorf("%s has a blank line: %w", path, ErrMalformed)
		}
		out = append(out, fields)
	}
	return out, nil
}

func parseModelList(path string, body []byte) (domain.RouteModelList, error) {
	rows, err := lines(path, body)
	if err != nil {
		return domain.RouteModelList{}, err
	}
	if len(rows) == 0 {
		return domain.RouteModelList{}, fmt.Errorf("%s lists no model: %w", path, ErrMalformed)
	}
	list := domain.RouteModelList{Mode: domain.ModelListMode(rows[0][0])}
	for _, row := range rows {
		if len(row) != 2 {
			return domain.RouteModelList{}, fmt.Errorf("%s line %q is not <allow|deny> <model-id>: %w",
				path, strings.Join(row, " "), ErrMalformed)
		}
		if domain.ModelListMode(row[0]) != list.Mode {
			return domain.RouteModelList{}, fmt.Errorf("%s mixes %s and %s; a list is all allow or all deny: %w",
				path, list.Mode, row[0], ErrMalformed)
		}
		list.Models = append(list.Models, row[1])
	}
	if err := list.Validate(); err != nil {
		return domain.RouteModelList{}, fmt.Errorf("%s: %w", path, errors.Join(ErrMalformed, err))
	}
	return list, nil
}

func renderModelList(list domain.RouteModelList) ([]byte, error) {
	if err := list.Validate(); err != nil {
		return nil, errors.Join(ErrMalformed, err)
	}
	var out bytes.Buffer
	for _, model := range list.Models {
		fmt.Fprintf(&out, "%s %s\n", list.Mode, model)
	}
	return out.Bytes(), nil
}

func parseLineup(body []byte) ([]LineupLine, error) {
	rows, err := lines(lineupPath, body)
	if err != nil {
		return nil, err
	}
	out := make([]LineupLine, 0, len(rows))
	for _, row := range rows {
		if len(row) != 2 {
			return nil, fmt.Errorf("lineup line %q is not <role> <selection>: %w",
				strings.Join(row, " "), ErrMalformed)
		}
		selection, err := domain.ParseLineupSelection(row[1])
		if err != nil {
			return nil, fmt.Errorf("lineup line for %s: %w", row[0], errors.Join(ErrMalformed, err))
		}
		out = append(out, LineupLine{Key: row[0], Selection: selection})
	}
	return out, nil
}

func renderSelection(s domain.LineupSelection) string {
	n := s.Names
	return fmt.Sprintf("%s/%s/%s/%s@%s", n.Enrollment, n.Model, n.Effort, s.PromptName, s.PromptDigest)
}

func renderLineup(lineup []LineupLine) []byte {
	var out bytes.Buffer
	for _, line := range lineup {
		fmt.Fprintf(&out, "%s %s\n", line.Key, renderSelection(line.Selection))
	}
	return out.Bytes()
}

type lockEntry struct {
	Kind   string
	Name   string
	Digest domain.Digest
}

const (
	lockKindAdapter = "adapter"
	lockKindRoute   = "route"
)

var removedLockKinds = []string{"agent", "offer"}

func (t Tree) lockEntries() []lockEntry {
	var entries []lockEntry
	for _, adapter := range t.Adapters {
		entries = append(entries, lockEntry{lockKindAdapter, adapter.Name, adapter.Fragment.Digest})
	}
	for _, route := range t.Routes {
		entries = append(entries, lockEntry{lockKindRoute, route.Name, route.Fragment.Digest})
	}
	slices.SortFunc(entries, func(a, b lockEntry) int {
		return strings.Compare(a.Kind+" "+a.Name, b.Kind+" "+b.Name)
	})
	return entries
}

func parseLock(body []byte) ([]lockEntry, error) {
	rows, err := lines(lockPath, body)
	if err != nil {
		return nil, err
	}
	var entries []lockEntry
	for _, row := range rows {
		if slices.Contains(removedLockKinds, row[0]) {
			return nil, fmt.Errorf("agents.lock line %q: %s: %w", strings.Join(row, " "), migrateFix, ErrMalformed)
		}
		if len(row) != 3 || !contentaddr.Valid(row[2]) {
			return nil, fmt.Errorf("agents.lock line %q is not <kind> <name> <digest>: %w",
				strings.Join(row, " "), ErrMalformed)
		}
		entries = append(entries, lockEntry{row[0], row[1], domain.Digest(row[2])})
	}
	return entries, nil
}

func renderLock(entries []lockEntry) []byte {
	var out bytes.Buffer
	for _, entry := range entries {
		fmt.Fprintf(&out, "%s %s %s\n", entry.Kind, entry.Name, entry.Digest)
	}
	return out.Bytes()
}
