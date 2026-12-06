package cordon

import "github.com/freeside-ai/freeside/daemon/internal/domain"

func askNoPrograms() {
	programsFor = func(Config, domain.RunnerBackendClass) []string { return nil }
}
