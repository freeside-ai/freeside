package domain

type (
	ItemID              string
	ProjectID           string
	SubjectID           string
	DeviceID            string
	ConversationID      string
	MessageID           string
	RunID               string
	TaskID              string
	CampaignID          string
	StageID             string
	AttemptID           string
	InvocationID        string
	FindingID           string
	ArtifactID          string
	ProposalBatchID     string
	ProposalInstanceID  string
	OpaqueSubjectHandle string
	AuthIdentityID      string
	ClientEnrollmentID  string
	ScheduleID          string
	WorkUnitID          string
	RequirementKey      string
	WaiverID            string
	IntakeOccurrenceID  string
	ExecutionHostID     string
	ControlPlaneID      string
	EnrolledHostID      string
)

const DaemonHostID ExecutionHostID = "daemon"

type Digest string
