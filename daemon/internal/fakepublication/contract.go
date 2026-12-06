package fakepublication

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const taskKind = "engine.fake_publication"

func ReadyItemID(runID domain.RunID) domain.ItemID { return terminalItemID("ready", runID) }

func BlockedItemID(runID domain.RunID) domain.ItemID { return terminalItemID("blocked", runID) }

func terminalItemID(kind string, runID domain.RunID) domain.ItemID {
	sum := sha256.Sum256([]byte(taskKind + "\x00" + kind + "\x00" + string(runID)))
	return domain.ItemID("fake-publication-" + kind + "-" + hex.EncodeToString(sum[:]))
}
