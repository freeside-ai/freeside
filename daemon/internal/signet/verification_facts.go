package signet

import (
	"context"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// RunVerificationFacts is where one verification of a run ran its recipe
// (#3627): each command's room and placement, and the class the verdict is
// shown under.
type RunVerificationFacts struct {
	InvocationID domain.InvocationID `json:"invocation_id"`
	// IsolationClass is the uncordoned class when any command ran as an
	// uncordoned check, and otherwise cordoned_host_process when any ran as a
	// cordoned one, since the verdict is then no stronger than that check.
	// Otherwise it is the class every placed command shares, and
	// nil when no command recorded a placement or the placed commands ran
	// under different classes; Commands shows each.
	IsolationClass *domain.RunnerBackendClass `json:"isolation_class"`
	Commands       []VerificationCommandFacts `json:"commands"`
}

// VerificationCommandFacts is where one recipe command ran: its index in the
// recipe, the room the recipe named, and the class and host of that room,
// both nil for a command that recorded no placement.
type VerificationCommandFacts struct {
	Ordinal         int                        `json:"ordinal"`
	Room            string                     `json:"room"`
	IsolationClass  *domain.RunnerBackendClass `json:"isolation_class"`
	ExecutionHostID *domain.ExecutionHostID    `json:"execution_host_id"`
}

// runVerificationFacts reads every verification of a run from its recorded
// commands, one entry per verification in the order its first command was
// recorded, each entry's commands in recipe order. Every value is the
// record's; nothing is re-derived from the recipe.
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

// verdictClass is the class a verification's verdict is shown under; see
// RunVerificationFacts.IsolationClass.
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
