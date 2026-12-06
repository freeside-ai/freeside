package fake

const (
	FollowUpFilingAuthorDraft = `{` +
		`"title":"Bound the sync client's retries",` +
		`"objective":"The sync client retries a failed push without limit. Bound the retries so a dead remote stops the push instead of looping.",` +
		`"non_goals":"Changing the push protocol or its backoff curve.",` +
		`"affected_contracts":"none",` +
		`"acceptance":"- A push against a dead remote stops after the retry bound.\n- A push that succeeds on a retry still completes.",` +
		`"scope":"daemon/a.go",` +
		`"kind":"fix"}`

	FollowUpFilingAuthorBadKind = `{` +
		`"title":"Bound the sync client's retries","objective":"Bound the retries.","non_goals":"none",` +
		`"affected_contracts":"none","acceptance":"- It stops.","scope":"daemon/a.go","kind":"contract"}`

	FollowUpFilingAuthorMalformed = `{` +
		`"title":"Bound the sync client's retries","objective":"Bound the retries.","non_goals":"none",` +
		`"affected_contracts":"none","acceptance":"- It stops.","scope":"daemon/a.go","kind":"fix",` +
		`"labels":["priority:critical"]}`
)
