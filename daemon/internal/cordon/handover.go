package cordon

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type HandoverDirection string

const (
	HandoverRunToDaemon        HandoverDirection = "run_to_daemon"
	HandoverDaemonToSupervisor HandoverDirection = "daemon_to_supervisor"
)

var AllHandoverDirections = []HandoverDirection{
	HandoverRunToDaemon,
	HandoverDaemonToSupervisor,
}

func (d HandoverDirection) valid() bool {
	switch d {
	case HandoverRunToDaemon, HandoverDaemonToSupervisor:
		return true
	default:
		return false
	}
}

type HandoverFormat struct {
	Name      string
	Write     int
	ReadMin   int
	ReadMax   int
	Direction HandoverDirection
}

const (
	superviseFormatName         = "freeside.cordon.supervise"
	endFormatName               = "freeside.cordon.end"
	claimFormatName             = "freeside.cordon.claim"
	cancelFormatName            = "freeside.cordon.cancel"
	exportFormatName            = "freeside.cordon.export"
	messageFormatName           = "freeside.cordon.message"
	inputClosedFormatName       = "freeside.cordon.input-closed"
	acpResultFormatName         = "freeside.cordon.acp-result"
	writerScopeFormatName       = "freeside.cordon.writer-scope"
	acpWriterFormatName         = "freeside.runner.acp-writer"
	simulatorBaselineFormatName = "freeside.cordon.simulator-baseline"
	simulatorHoldFormatName     = "freeside.cordon.simulator-hold"
	simulatorDeviceFormatName   = "freeside.cordon.simulator-device"
	simulatorEndFormatName      = "freeside.cordon.simulator-end"
)

var handoverFormats = []HandoverFormat{
	{Name: superviseFormatName, Write: 5, ReadMin: 5, ReadMax: 5, Direction: HandoverRunToDaemon},
	{Name: endFormatName, Write: 2, ReadMin: 1, ReadMax: 2, Direction: HandoverRunToDaemon},
	{Name: claimFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: cancelFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverDaemonToSupervisor},
	{Name: exportFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: messageFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverDaemonToSupervisor},
	{Name: inputClosedFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: acpResultFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: writerScopeFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: acpWriterFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: simulatorBaselineFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: simulatorHoldFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: simulatorDeviceFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
	{Name: simulatorEndFormatName, Write: 1, ReadMin: 1, ReadMax: 1, Direction: HandoverRunToDaemon},
}

func HandoverFormats() []HandoverFormat {
	return slices.Clone(handoverFormats)
}

func recordVersionString(name string, version int) string {
	return fmt.Sprintf("%s/v%d", name, version)
}

func parseRecordVersion(name, raw string) (int, bool) {
	num, ok := strings.CutPrefix(raw, name+"/v")
	if !ok || num == "" {
		return 0, false
	}
	v, err := strconv.Atoi(num)
	if err != nil || v < 1 || strconv.Itoa(v) != num {
		return 0, false
	}
	return v, true
}

func acceptsRecordVersion(name, raw string) (int, bool) {
	v, ok := parseRecordVersion(name, raw)
	if !ok {
		return 0, false
	}
	for _, f := range handoverFormats {
		if f.Name == name {
			return v, v >= f.ReadMin && v <= f.ReadMax
		}
	}
	return 0, false
}
