package signet

import (
	"context"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type RunVerificationFacts struct {
	InvocationID   domain.InvocationID        `json:"invocation_id"`
	IsolationClass *domain.RunnerBackendClass `json:"isolation_class"`
	Commands       []VerificationCommandFacts `json:"commands"`
}

type VerificationCommandFacts struct {
	Ordinal         int                        `json:"ordinal"`
	Room            string                     `json:"room"`
	IsolationClass  *domain.RunnerBackendClass `json:"isolation_class"`
	ExecutionHostID *domain.ExecutionHostID    `json:"execution_host_id"`
}

func runVerificationFacts(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) ([]RunVerificationFacts, error) {
	commands, err := tx.ListRunVerificationCommands(ctx, runID)
	if err != nil {
		return nil, err
	}
	var facts []RunVerificationFacts
	index := map[domain.InvocationID]int{}
	for _, command := range commands {
		i, ok := index[command.InvocationID]
		if !ok {
			i = len(facts)
			index[command.InvocationID] = i
			facts = append(facts, RunVerificationFacts{InvocationID: command.InvocationID})
		}
		facts[i].Commands = append(facts[i].Commands, VerificationCommandFacts{
			Ordinal: command.Ordinal, Room: command.Room,
			IsolationClass: command.IsolationClass, ExecutionHostID: command.ExecutionHostID,
		})
	}
	for i := range facts {
		slices.SortFunc(facts[i].Commands, func(a, b VerificationCommandFacts) int { return a.Ordinal - b.Ordinal })
		facts[i].IsolationClass = verdictClass(facts[i].Commands)
	}
	return facts, nil
}

func verdictClass(commands []VerificationCommandFacts) *domain.RunnerBackendClass {
	var shared *domain.RunnerBackendClass
	mixed, cordoned := false, false
	for _, command := range commands {
		switch {
		case command.IsolationClass == nil:
		case *command.IsolationClass == domain.BackendCordonedHostProcess:
			cordoned = true
		case command.IsolationClass.Uncordoned():
			return command.IsolationClass
		case shared == nil:
			shared = command.IsolationClass
		case *shared != *command.IsolationClass:
			mixed = true
		}
	}
	if cordoned {
		return new(domain.BackendCordonedHostProcess)
	}
	if mixed {
		return nil
	}
	return shared
}
