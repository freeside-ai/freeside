package macverify

import (
	"bytes"
	"fmt"
	"slices"
)

const packetFilterHeader = "# freeside macverify: slot egress rules, written by freesided macverify install\n"

func PacketFilterRules(slots []string) []byte {
	sorted := slices.Clone(slots)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	var b bytes.Buffer
	b.WriteString(packetFilterHeader)
	for _, slot := range sorted {
		fmt.Fprintf(&b, "block drop out quick on ! lo0 user %s\n", slot)
		fmt.Fprintf(&b, "block drop in quick on ! lo0 user %s\n", slot)
	}
	return b.Bytes()
}
