package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func proposalPolicy(t *testing.T) domain.ResolvedPolicy {
	t.Helper()
	p, err := domain.NewResolvedPolicy("run-policy", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func validEffectProposal(t *testing.T) domain.EffectProposal {
	t.Helper()
	p, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: "subject-opaque-1", Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10,
		Scope:             domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 4},
	}, proposalPolicy(t))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEffectProposalGoldenAndRoundTrip(t *testing.T) {
	proposal := validEffectProposal(t)
	body, err := proposal.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, body, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	golden.Assert(t, "effect_proposal", pretty.Bytes())
	decoded, err := domain.DecodeEffectProposal(body)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Digest != proposal.Digest || decoded.TaskProposal.SubjectHandle != "subject-opaque-1" {
		t.Fatalf("decoded = %#v", decoded)
	}
}

func TestProposalInstanceEvidenceArtifactBodyNamesDigest(t *testing.T) {
	instance := domain.ProposalInstance{
		ID: "proposal-1", ProposalBatchID: "batch-1",
		Admission: domain.ProposalAdmissionKey{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-1"},
		Proposal:  validEffectProposal(t), CreatedAt: time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC),
	}
	artifact, body, err := instance.EvidenceArtifactBody()
	if err != nil {
		t.Fatal(err)
	}
	if got := domain.Digest(contentaddr.Sum(body)); got != artifact.Digest || got != instance.Proposal.Digest {
		t.Fatalf("body digest = %s, artifact %s, proposal %s", got, artifact.Digest, instance.Proposal.Digest)
	}
	if artifact.Metadata.SizeBytes != int64(len(body)) {
		t.Fatalf("size = %d, body %d bytes", artifact.Metadata.SizeBytes, len(body))
	}
	plain, err := instance.EvidenceArtifact()
	if err != nil {
		t.Fatal(err)
	}
	if plain.ID != artifact.ID || plain.Digest != artifact.Digest {
		t.Fatalf("EvidenceArtifact = %#v, EvidenceArtifactBody artifact = %#v", plain, artifact)
	}
}

func TestEffectProposalRegistryAndGateFailClosed(t *testing.T) {
	policy := proposalPolicy(t)
	if _, err := domain.NewEffectProposal("unknown", domain.TaskProposalParameters{}, policy); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Fatalf("unknown kind error = %v", err)
	}
	if _, err := domain.NewEffectProposal(domain.EffectTaskProposal, "wrong type", policy); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("wrong type error = %v", err)
	}
	proposal := validEffectProposal(t)
	otherPolicy, err := domain.NewResolvedPolicy("other-run", []domain.PolicyKey{{
		Key: "paths", Value: "app/", Provenance: domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: policy.Keys[0].Provenance.Digest},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := domain.GateEffectProposal(proposal, otherPolicy); !errors.Is(err, domain.ErrProposalPolicyMismatch) {
		t.Fatalf("policy mismatch error = %v", err)
	}
}

func TestDecodeEffectProposalRejectsUntrustedShapes(t *testing.T) {
	body, err := validEffectProposal(t).Encode()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body []byte
		want error
	}{
		{"unknown field", bytes.Replace(body, []byte(`"digest"`), []byte(`"unknown":true,"digest"`), 1), nil},
		{"trailing value", append(append([]byte{}, body...), []byte(` {}`)...), strictjson.ErrTrailingData},
		{"invalid utf8", append([]byte{'"', 0xff, '"'}, body...), strictjson.ErrInvalidUTF8},
		{"oversized", []byte(`{"padding":"` + strings.Repeat("x", domain.MaxEffectProposalBytes) + `"}`), strictjson.ErrLimitExceeded},
		{"forged digest", bytes.Replace(body, []byte(validEffectProposal(t).Digest),
			[]byte("sha256:"+strings.Repeat("0", 64)), 1), domain.ErrEffectProposalDigestMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, got := domain.DecodeEffectProposal(tc.body)
			if got == nil || (tc.want != nil && !errors.Is(got, tc.want)) {
				t.Fatalf("error = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProposalAdmissionKeyEnumeratesIdentitySpace(t *testing.T) {
	export := domain.Digest("sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	valid := []domain.ProposalAdmissionKey{
		{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "github:event:1"},
		{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-1"},
		{Source: domain.ProposalSourceRunEmission, InvocationID: "inv-1", EmissionOrdinal: 1},
		{Source: domain.ProposalSourceRunEmission, ExportIdentity: export, EmissionOrdinal: 2},
		{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: export},
	}
	seen := map[string]bool{}
	for _, key := range valid {
		got, err := key.String()
		if err != nil {
			t.Fatalf("key %#v: %v", key, err)
		}
		if seen[got] {
			t.Fatalf("distinct key %#v collided as %q", key, got)
		}
		seen[got] = true
	}
	invalid := []domain.ProposalAdmissionKey{
		{},
		{Source: domain.ProposalSourceUpstreamEvent},
		{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "e", SubmissionCommandID: "c"},
		{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "c", EmissionOrdinal: 1},
		{Source: domain.ProposalSourceRunEmission, InvocationID: "i"},
		{Source: domain.ProposalSourceRunEmission, InvocationID: "i", ExportIdentity: export, EmissionOrdinal: 1},
		{Source: domain.ProposalSourceRunEmission, ExportIdentity: "not-a-digest", EmissionOrdinal: 1},
		{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: " event"},
		{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: strings.Repeat("c", domain.MaxProposalOccurrenceIDBytes+1)},
		{Source: domain.ProposalSourceRunEmission, InvocationID: domain.InvocationID(string([]byte{'i', 0xff})), EmissionOrdinal: 1},
		{Source: domain.ProposalSourceUpkeepRefusal},
		{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: "not-a-digest"},
		{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: export, UpstreamEventID: "e"},
		{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: export, EmissionOrdinal: 1},
		{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "e", RefusalRecordID: export},
		{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "c", RefusalRecordID: export},
		{Source: domain.ProposalSourceRunEmission, InvocationID: "i", EmissionOrdinal: 1, RefusalRecordID: export},
	}
	for _, key := range invalid {
		if _, err := key.String(); err == nil {
			t.Errorf("invalid key %#v accepted", key)
		}
	}
}

func TestTaskProposalParametersAreBounded(t *testing.T) {
	policy := proposalPolicy(t)
	cases := map[string]func(*domain.TaskProposalParameters){
		"no cost":       func(p *domain.TaskProposalParameters) { p.ExpectedCostUnits = 0 },
		"cost over cap": func(p *domain.TaskProposalParameters) { p.ExpectedCostUnits = domain.MaxTaskProposalCostUnits + 1 },
		"no component":  func(p *domain.TaskProposalParameters) { p.Scope.ComponentCount = 0 },
		"components over": func(p *domain.TaskProposalParameters) {
			p.Scope.ComponentCount = domain.MaxTaskProposalComponentCount + 1
		},
		"no declared path": func(p *domain.TaskProposalParameters) { p.Scope.DeclaredPathCount = 0 },
		"paths over cap": func(p *domain.TaskProposalParameters) {
			p.Scope.DeclaredPathCount = domain.MaxTaskProposalPathCount + 1
		},
	}
	for name, mutate := range cases {
		params := *validEffectProposal(t).TaskProposal
		mutate(&params)
		if _, err := domain.NewEffectProposal(domain.EffectTaskProposal, params, policy); !errors.Is(err, domain.ErrProposalParameterTooLarge) {
			t.Errorf("%s: NewEffectProposal = %v, want ErrProposalParameterTooLarge", name, err)
		}
	}
}

func TestGateTaskProposalScopeBindsOnlyTheDeclaredPathCount(t *testing.T) {
	declaration := domain.WorkUnitDeclaration{DeclaredPaths: []string{"daemon/a.go", "daemon/b.go", "app/c.swift"}}
	estimates := domain.TaskProposalScope{ComponentCount: 7, DeclaredPathCount: 3, TouchesControlPlane: true}
	if err := domain.GateTaskProposalScope(estimates, declaration); err != nil {
		t.Fatalf("matching path count with unbound estimates: %v", err)
	}
	estimates.DeclaredPathCount = 2
	if err := domain.GateTaskProposalScope(estimates, declaration); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("path count off the declaration: GateTaskProposalScope = %v, want ErrEffectProposalInconsistent", err)
	}
}
