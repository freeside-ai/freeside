package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrAdapterGenerationSupplied = errors.New(
	"adapter conformance generation is store-assigned; a record must arrive with generation zero")

const (
	recordAdapterConformanceSQL = `
INSERT INTO adapter_conformance_records
    (adapter_digest, runner_class, launch_stage, outcome, proved_capabilities, proved_at)
VALUES (?, ?, ?, ?, ?, ?)`
	latestAdapterConformanceSQL = `
SELECT id, outcome, proved_capabilities, proved_at
FROM adapter_conformance_records
WHERE adapter_digest = ? AND runner_class = ? AND launch_stage = ? ORDER BY id DESC LIMIT 1`
)

func (tx *InternalTx) RecordAdapterConformance(
	ctx context.Context, record domain.AdapterConformance,
) (uint64, error) {
	if err := record.Validate(); err != nil {
		return 0, fmt.Errorf("record adapter conformance: %w", err)
	}
	if record.Generation != 0 {
		return 0, fmt.Errorf("record adapter conformance for %q: generation %d: %w",
			record.AdapterDigest, record.Generation, ErrAdapterGenerationSupplied)
	}
	capabilities, err := json.Marshal(record.ProvedCapabilities)
	if err != nil {
		return 0, fmt.Errorf("record adapter conformance for %q: %w", record.AdapterDigest, err)
	}
	result, err := tx.tx.ExecContext(ctx, recordAdapterConformanceSQL,
		string(record.AdapterDigest), string(record.RunnerClass), adapterLaunchColumn(record.Launch),
		string(record.Outcome), string(capabilities), formatTime(record.ProvedAt))
	if err != nil {
		return 0, fmt.Errorf("record adapter conformance for %q: %w", record.AdapterDigest, err)
	}
	generation, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("record adapter conformance for %q: %w", record.AdapterDigest, err)
	}
	if generation <= 0 {
		return 0, fmt.Errorf("record adapter conformance for %q: assigned generation %d: %w",
			record.AdapterDigest, generation, domain.ErrNonPositive)
	}
	return uint64(generation), nil
}

func adapterLaunchColumn(launch *domain.StageName) string {
	if launch == nil {
		return ""
	}
	return string(*launch)
}

func (tx *ReadTx) LatestAdapterConformance(
	ctx context.Context, adapterDigest domain.Digest, class domain.RunnerBackendClass, launch *domain.StageName,
) (domain.AdapterConformance, bool, error) {
	row := tx.tx.QueryRowContext(ctx, latestAdapterConformanceSQL,
		string(adapterDigest), string(class), adapterLaunchColumn(launch))
	var (
		id           int64
		outcome      string
		capabilities string
		provedAt     string
	)
	err := row.Scan(&id, &outcome, &capabilities, &provedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.AdapterConformance{}, false, nil
	case err != nil:
		return domain.AdapterConformance{}, false,
			fmt.Errorf("adapter conformance for %q: %w", adapterDigest, err)
	}
	if id <= 0 {
		return domain.AdapterConformance{}, false,
			fmt.Errorf("adapter conformance for %q: row id %d: %w",
				adapterDigest, id, domain.ErrNonPositive)
	}
	var proved domain.LaunchCapabilitySet
	if err := json.Unmarshal([]byte(capabilities), &proved); err != nil {
		return domain.AdapterConformance{}, false,
			fmt.Errorf("adapter conformance for %q capabilities: %w", adapterDigest, err)
	}
	at, err := parseTime(provedAt)
	if err != nil {
		return domain.AdapterConformance{}, false,
			fmt.Errorf("adapter conformance for %q proved_at %q: %w", adapterDigest, provedAt, err)
	}
	record := domain.AdapterConformance{
		AdapterDigest:      adapterDigest,
		RunnerClass:        class,
		Launch:             launch,
		Outcome:            domain.ConformanceOutcome(outcome),
		ProvedCapabilities: proved,
		Generation:         uint64(id),
		ProvedAt:           at,
	}
	if err := record.Validate(); err != nil {
		return domain.AdapterConformance{}, false,
			fmt.Errorf("adapter conformance for %q: %w", adapterDigest, err)
	}
	return record, true, nil
}
