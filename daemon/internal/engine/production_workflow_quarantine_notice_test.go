package engine

import "testing"

func TestProductionQuarantineNoticeForAcceptsOnlyItsOwnRowClassReason(t *testing.T) {
	t.Parallel()
	for prefix, own := range map[string]string{
		productionTaskMarkerQuarantinePrefix: productionQuarantineTaskMarker,
		productionTaskQuarantinePrefix:       productionQuarantineUnreadableTask,
		productionMarkerQuarantinePrefix:     productionQuarantineUnreadable,
	} {
		if !productionQuarantineNoticeFor(prefix, own) {
			t.Errorf("%s refuses its own reason %q", prefix, own)
		}
		for _, foreign := range []string{
			productionQuarantineTaskMarker, productionQuarantineUnreadableTask, productionQuarantineUnreadable,
		} {
			if foreign != own && productionQuarantineNoticeFor(prefix, foreign) {
				t.Errorf("%s accepts another row class's reason %q", prefix, foreign)
			}
		}
	}
}
