package domain

import (
	"encoding/json"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const LaunchEncodingVersion = 1

type LaunchSpec struct {
	EncodingVersion    int                      `json:"encoding_version"`
	Stage              StageName                `json:"stage"`
	Writer             bool                     `json:"writer"`
	OutputContract     string                   `json:"output_contract"`
	Severance          bool                     `json:"severance"`
	SessionMode        SessionMode              `json:"session_mode"`
	AuxiliaryInference AuxiliaryInferencePolicy `json:"auxiliary_inference"`
	Digest             Digest                   `json:"digest"`
}

type canonicalLaunchSpec struct {
	EncodingVersion    int                      `json:"encoding_version"`
	Stage              StageName                `json:"stage"`
	Writer             bool                     `json:"writer"`
	OutputContract     string                   `json:"output_contract"`
	Severance          bool                     `json:"severance"`
	SessionMode        SessionMode              `json:"session_mode"`
	AuxiliaryInference AuxiliaryInferencePolicy `json:"auxiliary_inference"`
}

func (l LaunchSpec) canonical() canonicalLaunchSpec {
	return canonicalLaunchSpec{
		EncodingVersion: l.EncodingVersion, Stage: l.Stage, Writer: l.Writer,
		OutputContract: l.OutputContract, Severance: l.Severance,
		SessionMode: l.SessionMode, AuxiliaryInference: l.AuxiliaryInference,
	}
}

func (l LaunchSpec) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(l.canonical())
	if err != nil {
		return "", fmt.Errorf("launch spec canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (l LaunchSpec) Validate() error {
	if l.EncodingVersion != LaunchEncodingVersion {
		return fmt.Errorf("launch spec encoding_version %d: %w", l.EncodingVersion, ErrAgentEncodingVersion)
	}
	if !l.Stage.valid() {
		return fmt.Errorf("launch spec stage %q: %w", l.Stage, ErrInvalidStageName)
	}
	if l.OutputContract == "" {
		return fmt.Errorf("launch spec output_contract: %w", ErrEmptyField)
	}
	if !l.SessionMode.valid() {
		return fmt.Errorf("launch spec session_mode %q: %w", l.SessionMode, ErrInvalidSessionMode)
	}
	if !l.AuxiliaryInference.valid() {
		return fmt.Errorf("launch spec auxiliary_inference %q: %w",
			l.AuxiliaryInference, ErrInvalidAuxiliaryInference)
	}
	if !contentaddr.Valid(string(l.Digest)) {
		return fmt.Errorf("launch spec digest %q: %w", l.Digest, ErrInvalidDigest)
	}
	computed, err := l.ComputeDigest()
	if err != nil {
		return err
	}
	if l.Digest != computed {
		return fmt.Errorf("launch spec digest %q, content resolves to %q: %w",
			l.Digest, computed, ErrAgentDigestMismatch)
	}
	return nil
}

func (l LaunchSpec) Encode() ([]byte, error) {
	if err := l.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(l)
	if err != nil {
		return nil, fmt.Errorf("launch spec encode: %w", err)
	}
	return body, nil
}

func DecodeLaunchSpec(body []byte) (LaunchSpec, error) {
	var l LaunchSpec
	if err := strictjson.Decode(body, &l, strictjson.RejectInvalidUTF8, MaxAgentFragmentBytes); err != nil {
		return LaunchSpec{}, fmt.Errorf("launch spec decode: %w", err)
	}
	if err := l.Validate(); err != nil {
		return LaunchSpec{}, err
	}
	return l, nil
}

const CallLaunchEncodingVersion = 1

type CallLaunch struct {
	EncodingVersion  int    `json:"encoding_version"`
	Tools            bool   `json:"tools"`
	Workspace        bool   `json:"workspace"`
	Turns            int    `json:"turns"`
	StructuredOutput bool   `json:"structured_output"`
	Severance        bool   `json:"severance"`
	SavedSession     bool   `json:"saved_session"`
	Digest           Digest `json:"digest"`
}

type canonicalCallLaunch struct {
	EncodingVersion  int  `json:"encoding_version"`
	Tools            bool `json:"tools"`
	Workspace        bool `json:"workspace"`
	Turns            int  `json:"turns"`
	StructuredOutput bool `json:"structured_output"`
	Severance        bool `json:"severance"`
	SavedSession     bool `json:"saved_session"`
}

func NewCallLaunch() (CallLaunch, error) {
	launch := CallLaunch{
		EncodingVersion: CallLaunchEncodingVersion, Turns: 1,
		StructuredOutput: true, Severance: true,
	}
	digest, err := launch.ComputeDigest()
	if err != nil {
		return CallLaunch{}, err
	}
	launch.Digest = digest
	return launch, launch.Validate()
}

func (l CallLaunch) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(canonicalCallLaunch{
		EncodingVersion: l.EncodingVersion, Tools: l.Tools, Workspace: l.Workspace,
		Turns: l.Turns, StructuredOutput: l.StructuredOutput, Severance: l.Severance,
		SavedSession: l.SavedSession,
	})
	if err != nil {
		return "", fmt.Errorf("call launch canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (l CallLaunch) Validate() error {
	if l.EncodingVersion != CallLaunchEncodingVersion {
		return fmt.Errorf("call launch encoding_version %d: %w", l.EncodingVersion, ErrAgentEncodingVersion)
	}
	if l.Tools || l.Workspace || l.Turns != 1 || !l.StructuredOutput || !l.Severance || l.SavedSession {
		return ErrInvalidCallLaunch
	}
	if !contentaddr.Valid(string(l.Digest)) {
		return fmt.Errorf("call launch digest %q: %w", l.Digest, ErrInvalidDigest)
	}
	computed, err := l.ComputeDigest()
	if err != nil {
		return err
	}
	if l.Digest != computed {
		return fmt.Errorf("call launch digest %q, content resolves to %q: %w",
			l.Digest, computed, ErrAgentDigestMismatch)
	}
	return nil
}

func (l LaunchSpec) RequiredCapabilities() LaunchCapabilitySet {
	required := []LaunchCapability{
		LaunchCapInstructionDelivery,
		LaunchCapRouteStoreContract,
		LaunchCapStructuredOutput,
	}
	if l.Writer {
		required = append(required, LaunchCapMutationTools)
	} else {
		required = append(required, LaunchCapReadTools)
	}
	if l.Severance {
		required = append(required, LaunchCapContextSeverance)
	}
	switch l.SessionMode {
	case SessionOneShot:
	case SessionResumed:
		required = append(required, LaunchCapExactResume)
	}
	switch l.AuxiliaryInference {
	case AuxiliaryForbidden, AuxiliaryDeclared:
		required = append(required, LaunchCapAuxiliaryInferenceControl)
	case AuxiliaryObserved:
	}
	return NewLaunchCapabilitySet(required...)
}

func (l LaunchSpec) RequiredCapabilitiesUnder(proofClass RunnerBackendClass) LaunchCapabilitySet {
	return LaunchCapabilitiesProvableUnder(proofClass, l.RequiredCapabilities())
}

type SessionMode string

const (
	SessionOneShot SessionMode = "one_shot"
	SessionResumed SessionMode = "resumed"
)

var AllSessionModes = []SessionMode{SessionOneShot, SessionResumed}

func (m SessionMode) valid() bool {
	switch m {
	case SessionOneShot, SessionResumed:
		return true
	default:
		return false
	}
}

type AuxiliaryInferencePolicy string

const (
	AuxiliaryForbidden AuxiliaryInferencePolicy = "forbidden"
	AuxiliaryDeclared  AuxiliaryInferencePolicy = "declared"
	AuxiliaryObserved  AuxiliaryInferencePolicy = "observed"
)

var AllAuxiliaryInferencePolicies = []AuxiliaryInferencePolicy{
	AuxiliaryForbidden, AuxiliaryDeclared, AuxiliaryObserved,
}

func (p AuxiliaryInferencePolicy) valid() bool {
	switch p {
	case AuxiliaryForbidden, AuxiliaryDeclared, AuxiliaryObserved:
		return true
	default:
		return false
	}
}
