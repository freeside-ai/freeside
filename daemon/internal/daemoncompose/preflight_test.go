package daemoncompose

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

func mustRoutedReviewProvider(client domain.HarnessClientKind) reviewjournal.RoutedReviewProvider {
	provider, ok := reviewjournal.LookupRoutedReviewProvider(client)
	if !ok {
		panic("no routed review provider for " + string(client))
	}
	return provider
}
