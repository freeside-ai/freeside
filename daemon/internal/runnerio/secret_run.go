package runnerio

import "bytes"

const secretRunWindow = 12

func CarriesSecretRun(text, secret []byte) bool {
	for i := 0; i+secretRunWindow <= len(secret); i++ {
		if bytes.Contains(text, secret[i:i+secretRunWindow]) {
			return true
		}
	}
	return false
}

func CarriesAnySecretRun(text []byte, secrets [][]byte) bool {
	for _, secret := range secrets {
		if CarriesSecretRun(text, secret) {
			return true
		}
	}
	return false
}
