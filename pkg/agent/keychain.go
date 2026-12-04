//go:build !js

package agent

import (
	"bufio"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
)

// registryKeychain is the image driver's own keychain: anonymous, or a
// bearer token from RegistryTokenFile. It does not read the Docker CLI
// configuration (authn.DefaultKeychain does), which keeps the agent free
// of the Docker CLI's per-OS code and the same on every system.
type registryKeychain struct{}

func (registryKeychain) Resolve(r authn.Resource) (authn.Authenticator, error) {
	if RegistryTokenFile == "" {
		return authn.Anonymous, nil
	}
	f, err := os.Open(RegistryTokenFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var any string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		switch {
		case len(fields) == 1:
			any = fields[0]
		case len(fields) == 2 && fields[0] == r.RegistryStr():
			return &authn.Bearer{Token: fields[1]}, nil
		}
	}
	if any != "" {
		return &authn.Bearer{Token: any}, nil
	}
	return authn.Anonymous, nil
}
