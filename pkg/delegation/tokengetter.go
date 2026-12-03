package delegation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/informers"
	"k8s.io/kubernetes/pkg/serviceaccount"
)

// TokenGetter wraps the core's service account token getter (the generic
// sample's answers NotFound for every pod and node) so that the token
// authenticator can validate tokens bound to pods and nodes served by a
// module. Set it as the apiserver's
// Authentication.ServiceAccounts.OptionalTokenGetter.
func TokenGetter(prev func(informers.SharedInformerFactory) serviceaccount.ServiceAccountTokenGetter) func(informers.SharedInformerFactory) serviceaccount.ServiceAccountTokenGetter {
	return func(f informers.SharedInformerFactory) serviceaccount.ServiceAccountTokenGetter {
		return moduleGetter{ServiceAccountTokenGetter: prev(f), d: theDelegator}
	}
}

type moduleGetter struct {
	serviceaccount.ServiceAccountTokenGetter
	d *delegator
}

func (g moduleGetter) GetPod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	var pod corev1.Pod
	if err := g.get(ctx, "pods", "/api/v1/namespaces/"+url.PathEscape(namespace)+"/pods/"+url.PathEscape(name), &pod); err != nil {
		if errors.IsNotFound(err) {
			return g.ServiceAccountTokenGetter.GetPod(ctx, namespace, name)
		}
		return nil, err
	}
	return &pod, nil
}

func (g moduleGetter) GetNode(ctx context.Context, name string) (*corev1.Node, error) {
	var node corev1.Node
	if err := g.get(ctx, "nodes", "/api/v1/nodes/"+url.PathEscape(name), &node); err != nil {
		if errors.IsNotFound(err) {
			return g.ServiceAccountTokenGetter.GetNode(ctx, name)
		}
		return nil, err
	}
	return &node, nil
}

// get reads an object from the module serving resource, as the core itself.
func (g moduleGetter) get(ctx context.Context, resource, path string, into any) error {
	t := g.d.current.Load()
	if t == nil {
		return errors.NewNotFound(corev1.Resource(resource), path)
	}
	b := t.backendFor(resource)
	if b == nil {
		return errors.NewNotFound(corev1.Resource(resource), path)
	}
	u := *b.base
	u.Path = path
	// A failed lookup rejects the token, so a slow or briefly unreachable
	// module gets two more chances before the request is refused.
	var resp *http.Response
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		req.Header.Set("Accept", "application/json")
		resp, err = b.client("system:apiserver", []string{"system:masters", "system:authenticated"}, 10*time.Second).Do(req)
		if err == nil && resp.StatusCode < 500 {
			break
		}
		if err == nil {
			resp.Body.Close()
			err = fmt.Errorf("container module: GET %s: %s", path, resp.Status)
		}
		if ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(resp.Body).Decode(into)
	case http.StatusNotFound:
		return errors.NewNotFound(corev1.Resource(resource), path)
	default:
		return fmt.Errorf("container module: GET %s: %s", path, resp.Status)
	}
}
