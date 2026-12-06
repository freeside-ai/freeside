package domain

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type KeyProvenance struct {
	Source ProvenanceSource `json:"source"`
	Digest Digest           `json:"digest"`
}

type PolicyKey struct {
	Key        string        `json:"key"`
	Value      string        `json:"value"`
	Provenance KeyProvenance `json:"provenance"`
}

func (k PolicyKey) Validate() error {
	if k.Key == "" {
		return fmt.Errorf("policy key: %w", ErrEmptyField)
	}
	if !k.Provenance.Source.valid() {
		return fmt.Errorf("policy key %q provenance source %q: %w", k.Key, k.Provenance.Source, ErrMissingKeyProvenance)
	}
	if k.Provenance.Digest == "" {
		return fmt.Errorf("policy key %q provenance digest: %w", k.Key, ErrMissingKeyProvenance)
	}
	return nil
}

type ResolvedPolicy struct {
	RunID  RunID       `json:"run_id"`
	Digest Digest      `json:"digest"`
	Keys   []PolicyKey `json:"keys"`
}

func NewResolvedPolicy(runID RunID, keys []PolicyKey) (ResolvedPolicy, error) {
	canonical := append([]PolicyKey(nil), keys...)
	sort.Slice(canonical, func(i, j int) bool { return canonical[i].Key < canonical[j].Key })
	p := ResolvedPolicy{RunID: runID, Keys: canonical}
	digest, err := p.ComputeDigest()
	if err != nil {
		return ResolvedPolicy{}, err
	}
	p.Digest = digest
	if err := p.Validate(); err != nil {
		return ResolvedPolicy{}, err
	}
	return p, nil
}

func (p ResolvedPolicy) ComputeDigest() (Digest, error) {
	sorted := append([]PolicyKey(nil), p.Keys...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
	body, err := json.Marshal(sorted)
	if err != nil {
		return "", fmt.Errorf("resolved policy digest: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (p ResolvedPolicy) Validate() error {
	if p.RunID == "" {
		return fmt.Errorf("resolved policy run_id: %w", ErrEmptyID)
	}
	if p.Digest == "" {
		return fmt.Errorf("resolved policy digest: %w", ErrEmptyField)
	}
	if len(p.Keys) == 0 {
		return fmt.Errorf("resolved policy keys: %w", ErrEmptyField)
	}
	seen := make(map[string]struct{}, len(p.Keys))
	prev := ""
	for i, k := range p.Keys {
		if err := k.Validate(); err != nil {
			return err
		}
		if _, dup := seen[k.Key]; dup {
			return fmt.Errorf("resolved policy key %q: %w", k.Key, ErrDuplicate)
		}
		if i > 0 && k.Key < prev {
			return fmt.Errorf("resolved policy key %q after %q: %w", k.Key, prev, ErrKeysNotCanonical)
		}
		seen[k.Key] = struct{}{}
		prev = k.Key
	}
	computed, err := p.ComputeDigest()
	if err != nil {
		return err
	}
	if p.Digest != computed {
		return fmt.Errorf("resolved policy %s digest %q, content resolves to %q: %w", p.RunID, p.Digest, computed, ErrPolicyDigestMismatch)
	}
	return nil
}
