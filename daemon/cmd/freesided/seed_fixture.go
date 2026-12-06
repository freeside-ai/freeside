package main

import (
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
)

func parseSeedFixture(cfg config) (seedfixture.Name, error) {
	name, err := seedfixture.Parse(cfg.SeedFixture)
	if err != nil {
		return "", fmt.Errorf("-seed-fixture: %w", err)
	}
	if cfg.Environment != environmentEphemeral {
		return "", fmt.Errorf("-seed-fixture requires -environment %s, not %q", environmentEphemeral, cfg.Environment)
	}
	if cfg.FakeDriverEnabled || cfg.Claude != nil || cfg.Scenario != nil {
		return "", errors.New("-seed-fixture requires -driver disabled")
	}
	return name, nil
}
