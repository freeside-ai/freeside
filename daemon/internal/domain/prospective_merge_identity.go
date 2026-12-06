package domain

import "fmt"

type ProspectiveMergeIdentity struct {
	BaseSHA  string `json:"base_sha"`
	HeadSHA  string `json:"head_sha"`
	MergeSHA string `json:"merge_sha"`
}

func (m ProspectiveMergeIdentity) Validate() error {
	if m.BaseSHA == "" || m.HeadSHA == "" || m.MergeSHA == "" {
		return fmt.Errorf("prospective merge identity: %w", ErrEmptyField)
	}
	if m.BaseSHA == m.HeadSHA || m.MergeSHA == m.BaseSHA || m.MergeSHA == m.HeadSHA {
		return fmt.Errorf("prospective merge identity repeats a commit: %w", ErrProspectiveMergeIdentityInconsistent)
	}
	return nil
}
