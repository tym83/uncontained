package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/tym83/uncontained/pkg/enroll"
	"github.com/tym83/uncontained/pkg/kube"
)

// enroller keeps the token of a machine next to its agent, which reads the
// file again and again. The agent and the programs it runs never see the
// token of the administrator. When the control plane has lost its data, the
// machine is enrolled anew.
type enroller struct {
	server, caFile, tokenFile, name, out string
	every                                time.Duration
}

const lifetime = 24 * time.Hour

func (e *enroller) run(ctx context.Context) error {
	if e.server == "" || e.name == "" || e.out == "" {
		return errors.New("enroll needs -server, -name and -out")
	}
	cfg, err := kube.LoadConfig(e.server, "", e.tokenFile, e.caFile, false)
	if err != nil {
		return fmt.Errorf("read the token and the CA: %w", err)
	}
	admin, err := kube.New(cfg)
	if err != nil {
		return fmt.Errorf("the CA of the control plane: %w", err)
	}
	var token string
	var renew time.Time
	for {
		if token == "" || time.Now().After(renew) || !works(ctx, cfg, token, e.name) {
			fresh, err := enroll.Machine(ctx, admin, enroll.Options{Name: e.name, Expiration: lifetime})
			if err == nil {
				err = replace(e.out, fresh)
			}
			if err != nil {
				log.Printf("enroll %s: %v", e.name, err)
			} else {
				token, renew = fresh, time.Now().Add(lifetime/2)
				log.Printf("%s is enrolled", e.name)
			}
		}
		if !kube.Sleep(ctx, e.every) {
			return nil
		}
	}
}

// works is false only when the control plane says that it does not know the
// token or the machine; a control plane that does not answer proves nothing.
func works(ctx context.Context, cfg kube.Config, token, name string) bool {
	cfg.Token, cfg.TokenFile = token, ""
	c, err := kube.New(cfg)
	if err != nil {
		return true
	}
	defer c.HTTP.CloseIdleConnections()
	err = c.Get(ctx, "/apis/uncontained.dev/v1alpha1/machines/"+name, nil)
	var se *kube.StatusError
	return !errors.As(err, &se) || (se.Code != 401 && se.Code != 403 && se.Code != 404)
}

func replace(name, content string) error {
	if err := os.WriteFile(name+".new", []byte(content), 0o640); err != nil { //nolint:gosec // the agent has another user and the same group
		return fmt.Errorf("write the token: %w", err)
	}
	if err := os.Rename(name+".new", name); err != nil {
		return fmt.Errorf("replace the token: %w", err)
	}
	return nil
}
