package fake

const (
	DuplicateSearchMatchHandle = "candidate-1"

	DuplicateSearchNew = `{"duplicate_of":null,"confidence":"high","reason":"No listed issue tracks this finding."}`

	DuplicateSearchMatch = `{"duplicate_of":"candidate-1","confidence":"high","reason":"candidate-1 already tracks this work."}`

	DuplicateSearchUnknownHandle = `{"duplicate_of":"candidate-999","confidence":"high","reason":"That issue tracks it."}`

	DuplicateSearchMalformed = `{"duplicate_of":null,"confidence":"high","reason":"none","number":17}`
)
