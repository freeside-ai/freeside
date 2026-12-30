package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type AutomationRole string

const (
	LandApprovedPRs AutomationRole = "land-approved-prs"
	MergeCleanup    AutomationRole = "merge-cleanup"
)

var AllAutomationRoles = []AutomationRole{LandApprovedPRs, MergeCleanup}

func (v AutomationRole) valid() bool {
	switch v {
	case LandApprovedPRs, MergeCleanup:
		return true
	default:
		return false
	}
}

type AutomationAction string

const (
	RetryCI              AutomationAction = "retry_ci"
	UpdatePRRef          AutomationAction = "update_pr_ref"
	ReportHandBack       AutomationAction = "report_hand_back"
	WithdrawApproval     AutomationAction = "withdraw_approval"
	MarkRework           AutomationAction = "mark_rework"
	ClearRework          AutomationAction = "clear_rework"
	MergePR              AutomationAction = "merge_pr"
	EditTracker          AutomationAction = "edit_tracker"
	RetargetPR           AutomationAction = "retarget_pr"
	RemoveBranch         AutomationAction = "remove_branch"
	RemoveCheckout       AutomationAction = "remove_checkout"
	PruneLocalRef        AutomationAction = "prune_local_ref"
	FastForwardLocalBase AutomationAction = "fast_forward_local_base"
)

var AllAutomationActions = []AutomationAction{
	RetryCI, UpdatePRRef, ReportHandBack, WithdrawApproval, MarkRework,
	ClearRework, MergePR, EditTracker, RetargetPR, RemoveBranch, RemoveCheckout,
	PruneLocalRef, FastForwardLocalBase,
}

func (v AutomationAction) valid() bool {
	switch v {
	case RetryCI, UpdatePRRef, ReportHandBack, WithdrawApproval, MarkRework, ClearRework, MergePR, EditTracker, RetargetPR, RemoveBranch, RemoveCheckout, PruneLocalRef, FastForwardLocalBase:
		return true
	default:
		return false
	}
}

func (a AutomationAction) Role() AutomationRole {
	switch a {
	case RetryCI, UpdatePRRef, ReportHandBack, WithdrawApproval, MarkRework, ClearRework, MergePR:
		return LandApprovedPRs
	case EditTracker, RetargetPR, RemoveBranch, RemoveCheckout, PruneLocalRef, FastForwardLocalBase:
		return MergeCleanup
	}
	return ""
}

var (
	ErrAutomationDenied      = errors.New("automation authority denied")
	ErrAutomationUnsupported = errors.New("unsupported automation action")
)

func automationDigests(ds ...Digest) bool {
	for _, d := range ds {
		if !contentaddr.Valid(string(d)) {
			return false
		}
	}
	return true
}

func automationLine(s string) bool {
	return utf8.ValidString(s) && singleLine(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func automationTime(t time.Time) bool {
	return !t.IsZero() && t.Location() == time.UTC && t.Year() >= 1 && t.Year() <= 9999
}

func AutomationDigest(record any) (Digest, error) {
	b, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	return Digest(contentaddr.Sum(b)), nil
}

type AutomationScope struct {
	Project      ProjectID      `json:"project"`
	RepositoryID int64          `json:"repository_id"`
	Role         AutomationRole `json:"role"`
}

func (s AutomationScope) Validate() error {
	if !automationLine(string(s.Project)) || s.RepositoryID <= 0 || !s.Role.valid() {
		return errors.New("invalid automation scope")
	}
	return nil
}

type AutomationHolder struct {
	Scope             AutomationScope `json:"scope"`
	OwnerID           int64           `json:"owner_id"`
	Operator          string          `json:"operator"`
	Installation      string          `json:"installation"`
	Generation        int64           `json:"generation"`
	AppID             int64           `json:"app_id"`
	BotID             int64           `json:"bot_id"`
	AppInstallationID int64           `json:"app_installation_id"`
}

func (h AutomationHolder) Validate() error {
	if h.OwnerID <= 0 || !automationLine(h.Operator) || !automationLine(h.Installation) || h.Generation <= 0 ||
		h.AppID <= 0 || h.BotID <= 0 || h.AppInstallationID <= 0 {
		return errors.New("incomplete automation designation")
	}
	return h.Scope.Validate()
}

type AutomationTransfer struct {
	Cutoff      time.Time `json:"cutoff"`
	Exclusion   Digest    `json:"exclusion"`
	Confirmed   []Digest  `json:"confirmed"`
	Outstanding []Digest  `json:"outstanding"`
}

type AutomationControl struct {
	Designation AutomationHolder    `json:"designation"`
	Consent     AutomationHolder    `json:"consent"`
	Revision    int64               `json:"revision"`
	Enabled     bool                `json:"enabled"`
	Paused      bool                `json:"paused"`
	Source      *AutomationSource   `json:"source"`
	Transfer    *AutomationTransfer `json:"transfer"`
}

func (c AutomationControl) Validate() error {
	if c.Designation != c.Consent || c.Revision <= 0 {
		return ErrAutomationDenied
	}
	if err := c.Designation.Validate(); err != nil {
		return err
	}
	if c.Source != nil && !c.Source.valid() {
		return errors.New("invalid enrolled source")
	}
	if t := c.Transfer; t != nil && (!automationTime(t.Cutoff) || !automationDigests(t.Exclusion) ||
		!automationDigests(t.Outstanding...) || !automationDigests(t.Confirmed...)) {
		return errors.New("invalid transfer")
	}
	return nil
}

type AutomationHost struct {
	ID       ExecutionHostID `json:"id"`
	Account  HostRunAccount  `json:"account"`
	Checkout string          `json:"checkout"`
}

func (h AutomationHost) valid() bool {
	if !automationLine(string(h.ID)) || !automationLine(h.Checkout) {
		return false
	}
	if h.ID == DaemonHostID {
		return h.Account.DaemonOwner && h.Account.Name == nil
	}
	return h.Account.Name != nil && automationLine(*h.Account.Name) && !strings.ContainsFunc(*h.Account.Name, unicode.IsSpace)
}

type AutomationBounds struct {
	Mode         OperatingMode `json:"mode"`
	Policy       Digest        `json:"policy"`
	Trust        Digest        `json:"trust"`
	Profile      Digest        `json:"profile"`
	Constructor  int64         `json:"constructor"`
	Lineage      Digest        `json:"lineage"`
	Capabilities Digest        `json:"capabilities"`
}

func (b AutomationBounds) valid() bool {
	return b.Mode.valid() && b.Constructor > 0 && automationDigests(b.Policy, b.Trust, b.Profile, b.Lineage, b.Capabilities)
}

type AutomationGrantID Digest

type AutomationGrant struct {
	Holder      AutomationHolder `json:"holder"`
	Action      AutomationAction `json:"action"`
	Host        *AutomationHost  `json:"host"`
	Bounds      AutomationBounds `json:"bounds"`
	ValidFrom   time.Time        `json:"valid_from"`
	ValidUntil  time.Time        `json:"valid_until"`
	Uses        int64            `json:"uses"`
	Cost        int64            `json:"cost"`
	Concurrency int64            `json:"concurrency"`
	Attempts    int              `json:"attempts"`
	Backoff     time.Duration    `json:"backoff"`
}

func (g AutomationGrant) Validate() error {
	if err := g.Holder.Validate(); err != nil {
		return err
	}
	local := g.Action.localMaintenance()
	if !g.Action.valid() || g.Action.Role() != g.Holder.Scope.Role || (g.Host != nil) != local ||
		(local && !g.Host.valid()) || !g.Bounds.valid() {
		return ErrAutomationDenied
	}
	if !automationTime(g.ValidFrom) || !automationTime(g.ValidUntil) || !g.ValidFrom.Before(g.ValidUntil) ||
		g.Uses < 1 || g.Cost < 0 || g.Concurrency < 1 || g.Attempts < 1 || g.Backoff <= 0 {
		return errors.New("invalid automation grant limits")
	}
	return nil
}

func (g AutomationGrant) ID() (AutomationGrantID, error) {
	d, err := AutomationDigest(g)
	return AutomationGrantID(d), err
}

type AutomationSource struct {
	RepositoryID  int64  `json:"repository_id"`
	Publisher     string `json:"publisher"`
	ReviewedRef   string `json:"reviewed_ref"`
	Export        string `json:"export"`
	Origin        string `json:"origin"`
	VersionPolicy Digest `json:"version_policy"`
}

func (s AutomationSource) valid() bool {
	return s.RepositoryID > 0 && automationLine(s.Publisher) && automationRef(s.ReviewedRef) && automationLine(s.Export) && automationLine(s.Origin) && automationDigests(s.VersionPolicy)
}

type AutomationGuidance struct {
	Source  AutomationSource `json:"source"`
	Commit  string           `json:"commit"`
	Version string           `json:"version"`
	Bytes   []byte           `json:"bytes"`
	Digest  Digest           `json:"digest"`
}

type AutomationSnapshot struct {
	Holder       AutomationHolder    `json:"holder"`
	Revision     int64               `json:"revision"`
	Guidance     *AutomationGuidance `json:"guidance"`
	Build        Digest              `json:"build"`
	Lineage      Digest              `json:"lineage"`
	Evaluator    Digest              `json:"evaluator"`
	Facts        Digest              `json:"facts"`
	Capabilities Digest              `json:"capabilities"`
	Grants       []AutomationGrantID `json:"grants"`
}

func (p AutomationSnapshot) Validate() error {
	if err := p.Holder.Validate(); err != nil {
		return err
	}
	if p.Revision < 1 || !automationDigests(p.Build, p.Lineage, p.Evaluator, p.Facts, p.Capabilities) || len(p.Grants) == 0 {
		return errors.New("incomplete automation snapshot")
	}
	for _, id := range p.Grants {
		if !automationDigests(Digest(id)) {
			return ErrAutomationDenied
		}
	}
	if g := p.Guidance; g != nil && (!g.Source.valid() || !pathfold.ValidSHA1Hex(g.Commit) ||
		!automationLine(g.Version) || len(g.Bytes) == 0 || Digest(contentaddr.Sum(g.Bytes)) != g.Digest) {
		return errors.New("invalid guidance snapshot")
	}
	return nil
}

func (p AutomationSnapshot) Matches(c AutomationControl) bool {
	if p.Holder != c.Designation || (p.Guidance == nil) != (c.Source == nil) {
		return false
	}
	return p.Guidance == nil || p.Guidance.Source == *c.Source
}

func (p AutomationSnapshot) Includes(g AutomationGrant) bool {
	id, err := g.ID()
	return err == nil && p.Holder == g.Holder && p.Lineage == g.Bounds.Lineage && p.Capabilities == g.Bounds.Capabilities && slices.Contains(p.Grants, id)
}

type AutomationProof struct {
	ControlRevision  int64             `json:"control_revision"`
	Designation      AutomationHolder  `json:"designation"`
	Consent          AutomationHolder  `json:"consent"`
	Machine          AutomationHolder  `json:"machine"`
	Bounds           AutomationBounds  `json:"bounds"`
	AdmittedSnapshot Digest            `json:"admitted_snapshot"`
	InstalledBuild   Digest            `json:"installed_build"`
	AuthorizedEffect Digest            `json:"authorized_effect"`
	Grant            AutomationGrantID `json:"grant"`
	Host             *AutomationHost   `json:"host"`
	Now              time.Time         `json:"now"`
	Epoch            int64             `json:"epoch"`
	Fence            int64             `json:"fence"`
	Supported        bool              `json:"supported"`
}

func (g AutomationGrant) Match(c AutomationControl, p AutomationSnapshot, e AutomationEffect, live AutomationProof) error {
	if !live.Supported {
		return ErrAutomationUnsupported
	}
	if c.Validate() != nil || !c.Enabled || c.Paused || g.Validate() != nil || p.Validate() != nil ||
		e.Validate() != nil || !p.Matches(c) || !p.Includes(g) {
		return ErrAutomationDenied
	}
	if live.ControlRevision != c.Revision || live.Designation != g.Holder || live.Consent != g.Holder ||
		live.Machine != g.Holder || live.Bounds != g.Bounds || live.InstalledBuild != p.Build || live.Epoch < 1 ||
		live.Fence < 1 {
		return ErrAutomationDenied
	}
	if !automationTime(live.Now) || live.Now.Before(g.ValidFrom) || !live.Now.Before(g.ValidUntil) {
		return fmt.Errorf("outside validity interval: %w", ErrAutomationDenied)
	}
	pin, err := AutomationDigest(p)
	if err != nil || pin != live.AdmittedSnapshot {
		return ErrAutomationDenied
	}
	effect, err := AutomationDigest(e)
	if err != nil || effect != live.AuthorizedEffect || e.Action != g.Action ||
		(e.Maintenance != nil && e.Maintenance.Registration.Scope.Scope != g.Holder.Scope) ||
		!reflect.DeepEqual(e.Host, g.Host) || !reflect.DeepEqual(live.Host, g.Host) {
		return ErrAutomationDenied
	}
	id, err := g.ID()
	if err != nil || id != live.Grant {
		return ErrAutomationDenied
	}
	return nil
}
