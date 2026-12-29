package fake

import "encoding/json"

func AutomationJudgment(fields map[string]string) string {
	data, _ := json.Marshal(map[string]string{"kind": "judgment", "name": "uncertain", "facts": fields["facts"], "evidence": "candidate"})
	return string(data)
}
