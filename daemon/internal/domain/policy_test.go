package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestResolvedPolicyProvenance(t *testing.T) {
	attributed := domain.PolicyKey{
		Key:   "rein",
		Value: "tight",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenancePreset,
			Digest: "sha256:preset",
		},
	}

	valid, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{attributed})
	if err != nil {
		t.Fatalf("fully attributed policy rejected: %v", err)
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("fully attributed policy rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*domain.PolicyKey)
	}{
		{"no source", func(k *domain.PolicyKey) { k.Provenance.Source = "" }},
		{"invalid source", func(k *domain.PolicyKey) { k.Provenance.Source = "guessed" }},
		{"no digest", func(k *domain.PolicyKey) { k.Provenance.Digest = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := attributed
			tt.mutate(&k)
			p := domain.ResolvedPolicy{RunID: "run-1", Digest: "sha256:policy", Keys: []domain.PolicyKey{k}}
			if err := p.Validate(); !errors.Is(err, domain.ErrMissingKeyProvenance) {
				t.Fatalf("error = %v, want ErrMissingKeyProvenance", err)
			}
		})
	}

	dup := domain.ResolvedPolicy{RunID: "run-1", Digest: "sha256:policy", Keys: []domain.PolicyKey{attributed, attributed}}
	if err := dup.Validate(); !errors.Is(err, domain.ErrDuplicate) {
		t.Fatalf("duplicate policy key accepted: %v", err)
	}
}

func TestResolvedPolicyRejectsEmpty(t *testing.T) {
	if _, err := domain.NewResolvedPolicy("run-1", nil); !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("nil keys error = %v, want ErrEmptyField", err)
	}
	if _, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{}); !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("empty keys error = %v, want ErrEmptyField", err)
	}
	nilLit := domain.ResolvedPolicy{RunID: "run-1", Digest: "sha256:x"}
	if err := nilLit.Validate(); !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("nil-keys literal error = %v, want ErrEmptyField", err)
	}
	emptyLit := domain.ResolvedPolicy{RunID: "run-1", Digest: "sha256:x", Keys: []domain.PolicyKey{}}
	if err := emptyLit.Validate(); !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("empty-keys literal error = %v, want ErrEmptyField", err)
	}
}

func TestResolvedPolicyDigest(t *testing.T) {
	rein := domain.PolicyKey{
		Key: "rein", Value: "tight",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:preset"},
	}
	budget := domain.PolicyKey{
		Key: "budget", Value: "500",
		Provenance: domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: "sha256:override"},
	}

	base, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{rein, budget})
	if err != nil {
		t.Fatalf("NewResolvedPolicy: %v", err)
	}
	if base.Digest == "" {
		t.Fatal("constructor left an empty digest")
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("constructed policy rejected: %v", err)
	}

	forged := base
	forged.Digest = "sha256:forged"
	if err := forged.Validate(); !errors.Is(err, domain.ErrPolicyDigestMismatch) {
		t.Fatalf("forged digest error = %v, want ErrPolicyDigestMismatch", err)
	}

	reordered, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{budget, rein})
	if err != nil {
		t.Fatalf("NewResolvedPolicy reordered: %v", err)
	}
	if reordered.Digest != base.Digest {
		t.Fatalf("key order changed the digest: %q != %q", reordered.Digest, base.Digest)
	}
	if reordered.Keys[0].Key != base.Keys[0].Key || reordered.Keys[1].Key != base.Keys[1].Key {
		t.Fatalf("constructor did not canonicalize key order: %v vs %v", reordered.Keys, base.Keys)
	}

	unsorted := domain.ResolvedPolicy{RunID: "run-1", Digest: base.Digest, Keys: []domain.PolicyKey{rein, budget}}
	if err := unsorted.Validate(); !errors.Is(err, domain.ErrKeysNotCanonical) {
		t.Fatalf("non-canonical key order error = %v, want ErrKeysNotCanonical", err)
	}

	otherRun, err := domain.NewResolvedPolicy("run-2", []domain.PolicyKey{rein, budget})
	if err != nil {
		t.Fatalf("NewResolvedPolicy other run: %v", err)
	}
	if otherRun.Digest != base.Digest {
		t.Fatalf("run id changed the content digest: %q != %q", otherRun.Digest, base.Digest)
	}

	mutations := []struct {
		name   string
		mutate func(k *domain.PolicyKey)
	}{
		{"value", func(k *domain.PolicyKey) { k.Value = "loose" }},
		{"provenance source", func(k *domain.PolicyKey) { k.Provenance.Source = domain.ProvenanceOverride }},
		{"provenance digest", func(k *domain.PolicyKey) { k.Provenance.Digest = "sha256:other" }},
	}
	for _, tt := range mutations {
		t.Run(tt.name, func(t *testing.T) {
			k := rein
			tt.mutate(&k)
			changed, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{k, budget})
			if err != nil {
				t.Fatalf("NewResolvedPolicy: %v", err)
			}
			if changed.Digest == base.Digest {
				t.Fatalf("%s change did not change the digest", tt.name)
			}
			underOld := changed
			underOld.Digest = base.Digest
			if err := underOld.Validate(); !errors.Is(err, domain.ErrPolicyDigestMismatch) {
				t.Fatalf("changed content under old digest error = %v, want ErrPolicyDigestMismatch", err)
			}
		})
	}
}

func TestNewResolvedPolicyDetachesFromCallerKeys(t *testing.T) {
	keys := []domain.PolicyKey{{
		Key: "rein", Value: "tight",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:preset"},
	}}
	p, err := domain.NewResolvedPolicy("run-1", keys)
	if err != nil {
		t.Fatal(err)
	}
	keys[0].Value = "loose"
	if err := p.Validate(); err != nil || p.Keys[0].Value != "tight" {
		t.Fatalf("caller mutation reached the policy: value %q, Validate() = %v", p.Keys[0].Value, err)
	}
}

func TestResolvedPolicyComputeDigestIgnoresKeyOrder(t *testing.T) {
	rein := domain.PolicyKey{
		Key: "rein", Value: "tight",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:preset"},
	}
	budget := domain.PolicyKey{
		Key: "budget", Value: "500",
		Provenance: domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: "sha256:override"},
	}
	canonical, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{rein, budget})
	if err != nil {
		t.Fatal(err)
	}
	unsorted := domain.ResolvedPolicy{RunID: "run-1", Keys: []domain.PolicyKey{rein, budget}}
	got, err := unsorted.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	if got != canonical.Digest {
		t.Fatalf("unsorted ComputeDigest() = %s, want %s", got, canonical.Digest)
	}
}
