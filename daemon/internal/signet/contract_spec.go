package signet

import (
	_ "embed"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

//go:embed openapi.yaml
var embeddedOpenAPISpec []byte

var APIContractDigest = contentaddr.Sum(embeddedOpenAPISpec)
