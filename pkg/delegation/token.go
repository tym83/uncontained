package delegation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/endpoints/handlers/responsewriters"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/warning"
)

var (
	tokenScheme = runtime.NewScheme()
	tokenCodecs serializer.CodecFactory
)

func init() {
	_ = authenticationv1.AddToScheme(tokenScheme)
	tokenCodecs = serializer.NewCodecFactory(tokenScheme)
}

// tokenRequest handles POST .../serviceaccounts/<name>/token while pods are
// delegated. The core's TokenRequest storage looks pods up through a getter
// that always answers NotFound (the generic control plane has no pods), so
// a token bound to a pod, which the kubelet asks for every projected
// service account volume, cannot be issued there. The pod is verified at
// the module instead (it exists, runs as this service account, has the
// requested UID), and the core issues the token without the binding.
func (d *delegator) tokenRequest(w http.ResponseWriter, r *http.Request, next http.Handler, b *backend, info *request.RequestInfo) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		responsewriters.InternalError(w, r, err)
		return
	}
	_ = r.Body.Close()
	restore := func() {
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	obj, _, err := tokenCodecs.UniversalDeserializer().Decode(body, nil, &authenticationv1.TokenRequest{})
	tr, ok := obj.(*authenticationv1.TokenRequest)
	if err != nil || !ok || tr.Spec.BoundObjectRef == nil || tr.Spec.BoundObjectRef.Kind != "Pod" {
		restore()
		next.ServeHTTP(w, r)
		return
	}
	ref := tr.Spec.BoundObjectRef
	if err := b.checkPod(r, info.Namespace, ref.Name, string(ref.UID), info.Name); err != nil {
		responsewriters.ErrorNegotiated(err, tokenCodecs, schema.GroupVersion{Group: "authentication.k8s.io", Version: "v1"}, w, r)
		return
	}
	tr.Spec.BoundObjectRef = nil
	tr.APIVersion, tr.Kind = "authentication.k8s.io/v1", "TokenRequest"
	out, err := json.Marshal(tr)
	if err != nil {
		responsewriters.InternalError(w, r, err)
		return
	}
	warning.AddWarning(r.Context(), "", fmt.Sprintf("uncontained: pod %s/%s verified at the container module; token issued without the pod binding", info.Namespace, ref.Name))
	r.Body = io.NopCloser(bytes.NewReader(out))
	r.ContentLength = int64(len(out))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Content-Length", strconv.Itoa(len(out)))
	next.ServeHTTP(w, r)
}

// checkPod reads the pod from the backend as the requesting user.
func (b *backend) checkPod(r *http.Request, ns, name, uid, sa string) error {
	user, _ := request.UserFrom(r.Context())
	u := *b.base
	u.Path = "/api/v1/namespaces/" + url.PathEscape(ns) + "/pods/" + url.PathEscape(name)
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	req.Header.Set("Accept", "application/json")
	c := b.client(user.GetName(), user.GetGroups(), 10*time.Second)
	resp, err := c.Do(req)
	if err != nil {
		return errors.NewServiceUnavailable("container module: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errors.NewNotFound(corev1.Resource("pods"), name)
	}
	if resp.StatusCode != http.StatusOK {
		return errors.NewForbidden(corev1.Resource("pods"), name, fmt.Errorf("container module answered %s", resp.Status))
	}
	var pod corev1.Pod
	if err := json.NewDecoder(resp.Body).Decode(&pod); err != nil {
		return errors.NewInternalError(err)
	}
	if uid != "" && string(pod.UID) != uid {
		return errors.NewConflict(corev1.Resource("pods"), name, fmt.Errorf("the UID in the bound object reference (%s) does not match the pod's (%s)", uid, pod.UID))
	}
	if pod.Spec.ServiceAccountName != sa {
		return errors.NewBadRequest(fmt.Sprintf("cannot bind token for serviceaccount %q to pod running with different serviceaccount name.", sa))
	}
	return nil
}
