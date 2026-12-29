package domain

import (
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type LandingHandBack struct {
	Occurrence       Digest `json:"occurrence"`
	Head             string `json:"head"`
	Evidence         Digest `json:"evidence"`
	Reason           string `json:"reason"`
	RequiresDecision bool   `json:"requires_decision"`
}

func (d LandingHandBack) Validate() error {
	if !automationDigests(d.Occurrence, d.Evidence) || !pathfold.ValidSHA1Hex(d.Head) || !automationLine(d.Reason) || len(d.Reason) > 1024 || matchesCredentialRule(d.Reason) {
		return ErrAutomationDenied
	}
	return nil
}

type LandingSwap struct {
	Decision   Digest    `json:"decision"`
	Approval   string    `json:"approval"`
	Withdrawal string    `json:"withdrawal"`
	Rework     string    `json:"rework"`
	Writer     int64     `json:"writer"`
	Removed    time.Time `json:"removed"`
	Added      time.Time `json:"added"`
}

func (p LandingSwap) Validate() error {
	if !automationDigests(p.Decision) || !automationLine(p.Approval) || !automationLine(p.Withdrawal) || !automationLine(p.Rework) || p.Withdrawal == p.Rework || p.Approval == p.Withdrawal || p.Approval == p.Rework || p.Writer <= 0 || !automationTime(p.Removed) || !automationTime(p.Added) || p.Removed.Sub(p.Added).Abs() > time.Minute {
		return ErrAutomationDenied
	}
	return nil
}

type LandingConfirmation struct {
	Swap       LandingSwap `json:"swap"`
	Report     Digest      `json:"report"`
	Withdrawal Digest      `json:"withdrawal"`
	Rework     Digest      `json:"rework"`
}

func (c LandingConfirmation) Validate() error {
	if !automationDigests(c.Report, c.Withdrawal, c.Rework) {
		return ErrAutomationDenied
	}
	return c.Swap.Validate()
}
