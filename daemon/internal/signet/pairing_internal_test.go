package signet

import "testing"

func TestNormalizePairingCodeFoldsEveryCrockfordAlias(t *testing.T) {
	t.Parallel()
	if got := normalizePairingCode("o0 iI-lL"); got != "001111" {
		t.Errorf("normalizePairingCode(%q) = %q, want %q", "o0 iI-lL", got, "001111")
	}
	if got := normalizePairingCode(pairingCodeAlphabet); got != pairingCodeAlphabet {
		t.Errorf("normalizePairingCode changed the minted alphabet: %q", got)
	}
}

func TestPairingCodeAlphabetDividesAByteEvenly(t *testing.T) {
	t.Parallel()
	if 256%len(pairingCodeAlphabet) != 0 {
		t.Fatalf("alphabet length %d does not divide 256, so a byte modulo is biased", len(pairingCodeAlphabet))
	}
}
