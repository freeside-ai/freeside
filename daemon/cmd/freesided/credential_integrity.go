package main

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func credentialIdentityLabel(identity domain.AuthIdentity) string {
	return maskAccountBinding(identity.AccountBinding)
}
