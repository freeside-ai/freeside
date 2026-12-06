package main

import (
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
)

func scenarioFromFlags(execution executionMode, name string) (*daemoncompose.Scenario, error) {
	if execution != executionScenario {
		if name != "" {
			return nil, errors.New("-scenario requires -driver scenario")
		}
		return nil, nil
	}
	if name == "" {
		return nil, errors.New("-driver scenario requires -scenario NAME (see -list-scenarios)")
	}
	played, err := daemoncompose.LookupScenario(name)
	if err != nil {
		return nil, err
	}
	return &played, nil
}
