package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	RegistrySetEncodingVersion = 1
	EgressProfilePolicyKey     = "execution.egress_profile"
	RegistrySetPolicyKey       = "execution.registry_set"

	registrySetPolicyLimit = strictjson.Limit(1 << 16)
)

var reservedRegistrySuffixes = []string{
	"alt", "arpa", "corp", "example", "home", "internal", "invalid", "local",
	"localhost", "mail", "onion", "test",
}

type RegistrySet struct {
	EncodingVersion int      `json:"encoding_version"`
	Hosts           []string `json:"hosts"`
}

func NewRegistrySet(hosts []string) (RegistrySet, error) {
	set := RegistrySet{
		EncodingVersion: RegistrySetEncodingVersion,
		Hosts:           slices.Clone(hosts),
	}
	if err := set.Validate(); err != nil {
		return RegistrySet{}, err
	}
	return set, nil
}

func (s RegistrySet) Validate() error {
	if s.EncodingVersion != RegistrySetEncodingVersion {
		return fmt.Errorf("registry set encoding_version %d: %w",
			s.EncodingVersion, ErrRegistrySetInvalid)
	}
	if len(s.Hosts) == 0 {
		return fmt.Errorf("registry set declares no host: %w", ErrRegistrySetInvalid)
	}
	for index, host := range s.Hosts {
		if err := validateRegistryHost(host); err != nil {
			return fmt.Errorf("registry set hosts[%d]: %w", index, err)
		}
		if index > 0 && host <= s.Hosts[index-1] {
			return fmt.Errorf("registry set host %q after %q is not strictly ascending: %w",
				host, s.Hosts[index-1], ErrRegistrySetInvalid)
		}
	}
	return nil
}

func (s RegistrySet) Digest() (Digest, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("registry set canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func validateRegistryHost(host string) error {
	invalid := func(reason string) error {
		return fmt.Errorf("registry host %q %s: %w", host, reason, ErrRegistrySetInvalid)
	}
	if host == "" || len(host) > 253 {
		return invalid("is empty or longer than 253 bytes")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return invalid("is a single label")
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return invalid("has an empty label or one longer than 63 bytes")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return invalid("has a label that starts or ends with a hyphen")
		}
		for index := 0; index < len(label); index++ {
			c := label[index]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return invalid("has a character outside lowercase letters, digits, hyphens, and dots")
			}
		}
	}
	top := labels[len(labels)-1]
	if top[0] >= '0' && top[0] <= '9' {
		return invalid("is an IP literal or ends in a numeric label")
	}
	if slices.Contains(reservedRegistrySuffixes, top) {
		return invalid("is under a reserved or local suffix")
	}
	return nil
}

func policyValue(policy ResolvedPolicy, key string) (string, bool) {
	for _, entry := range policy.Keys {
		if entry.Key == key {
			return entry.Value, true
		}
	}
	return "", false
}

func RegistrySetFromPolicy(policy ResolvedPolicy) (RegistrySet, bool, error) {
	value, found := policyValue(policy, RegistrySetPolicyKey)
	if !found {
		return RegistrySet{}, false, nil
	}
	var hosts []string
	if err := strictjson.Decode(
		[]byte(value), &hosts, strictjson.RejectInvalidUTF8, registrySetPolicyLimit,
	); err != nil {
		return RegistrySet{}, false, fmt.Errorf("policy %s: %w",
			RegistrySetPolicyKey, errors.Join(err, ErrRegistrySetInvalid))
	}
	if hosts == nil {
		return RegistrySet{}, false, fmt.Errorf("policy %s must be a JSON array: %w",
			RegistrySetPolicyKey, ErrRegistrySetInvalid)
	}
	canonical, err := json.Marshal(hosts)
	if err != nil || !bytes.Equal(canonical, []byte(value)) {
		return RegistrySet{}, false, fmt.Errorf("policy %s is not canonical JSON: %w",
			RegistrySetPolicyKey, errors.Join(err, ErrRegistrySetInvalid))
	}
	set, err := NewRegistrySet(hosts)
	if err != nil {
		return RegistrySet{}, false, fmt.Errorf("policy %s: %w", RegistrySetPolicyKey, err)
	}
	return set, true, nil
}

func DeclaredRegistrySet(policy ResolvedPolicy) (RegistrySet, error) {
	set, declared, err := RegistrySetFromPolicy(policy)
	if err != nil {
		return RegistrySet{}, err
	}
	if !declared {
		return RegistrySet{}, fmt.Errorf("policy declares no %s: %w",
			RegistrySetPolicyKey, ErrRegistrySetInvalid)
	}
	return set, nil
}

func EffectiveRegistrySet(policy ResolvedPolicy, adoptedHosts []string) (RegistrySet, bool, error) {
	declared, _, err := RegistrySetFromPolicy(policy)
	if err != nil {
		return RegistrySet{}, false, err
	}
	for index, host := range adoptedHosts {
		if err := validateRegistryHost(host); err != nil {
			return RegistrySet{}, false, fmt.Errorf("adopted registry hosts[%d]: %w", index, err)
		}
	}
	hosts := slices.Concat(declared.Hosts, adoptedHosts)
	if len(hosts) == 0 {
		return RegistrySet{}, false, nil
	}
	slices.Sort(hosts)
	set, err := NewRegistrySet(slices.Compact(hosts))
	if err != nil {
		return RegistrySet{}, false, err
	}
	return set, true, nil
}

func EgressProfileFromPolicy(policy ResolvedPolicy) (EgressProfile, error) {
	value, found := policyValue(policy, EgressProfilePolicyKey)
	if !found {
		return EgressProviderOnly, nil
	}
	profile := EgressProfile(value)
	if profile != EgressProviderOnly && profile != EgressProviderRegistry {
		return "", fmt.Errorf("policy %s %q: %w",
			EgressProfilePolicyKey, value, ErrInvalidEgressProfile)
	}
	if profile == EgressProviderRegistry {
		if _, err := DeclaredRegistrySet(policy); err != nil {
			return "", fmt.Errorf("policy %s %q: %w", EgressProfilePolicyKey, value, err)
		}
	}
	return profile, nil
}
