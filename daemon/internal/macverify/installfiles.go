package macverify

import (
	"bytes"
	"fmt"
	"strings"
)

const sudoersHeader = "# freeside macverify: lets the daemon's user run the slot-run helper as root.\n" +
	"# Written by freesided macverify install; removed by freesided macverify remove.\n"

const sudoersRuleInfix = " ALL=(root) NOPASSWD: "

func renderSudoers(operator, root string) []byte {
	return []byte(sudoersHeader + operator + sudoersRuleInfix + helperPath(root) + "\n")
}

func sudoersOperator(content []byte, root string) (string, bool) {
	rule := strings.TrimPrefix(string(content), sudoersHeader)
	operator, _, ok := strings.Cut(rule, sudoersRuleInfix)
	if !ok || !operatorPattern.MatchString(operator) {
		return "", false
	}
	want := renderSudoers(operator, root)
	return operator, bytes.Equal(content, want) || rule == strings.TrimPrefix(string(want), sudoersHeader)
}

func renderSlotsConf(slots []string) []byte {
	return []byte(strings.Join(slots, "\n") + "\n")
}

func renderBootPlist(label, anchor, anchorFile string) []byte {
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>/sbin/pfctl</string>
		<string>-E</string>
		<string>-a</string>
		<string>%s</string>
		<string>-f</string>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
</dict>
</plist>
`, label, anchor, anchorFile)
}

func bootPlistShaped(content []byte, label string) bool {
	s := string(content)
	return strings.Contains(s, "<key>Label</key>\n\t<string>"+label+"</string>\n") &&
		strings.Contains(s, "<string>/sbin/pfctl</string>")
}

func helperShaped(content []byte) bool {
	return bytes.HasPrefix(content, []byte("#!/bin/sh\n# slot-run: "))
}
