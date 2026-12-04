package delegation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/endpoints/handlers/negotiation"
	"k8s.io/apiserver/pkg/endpoints/handlers/responsewriters"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/util/keyutil"
	api "k8s.io/kubernetes/pkg/apis/core"
	apiv1 "k8s.io/kubernetes/pkg/apis/core/v1"
	"k8s.io/kubernetes/pkg/serviceaccount"
)

var (
	tokenScheme = runtime.NewScheme()
	tokenCodecs serializer.CodecFactory
	tokenGV     = schema.GroupVersion{Group: "authentication.k8s.io", Version: "v1"}
)

func init() {
	_ = authenticationv1.AddToScheme(tokenScheme)
	tokenCodecs = serializer.NewCodecFactory(tokenScheme)
}

// Bound service account tokens, as the kubelet asks for them for every
// projected token volume, are issued here while pods are delegated.
//
// The core's TokenRequest storage looks pods up through a getter that
// always answers NotFound (the generic control plane has no pods), so it
// cannot bind a token to a pod. The wrapper does what that storage would
// do, with the same claims code and the core's signing key: it reads the
// service account from the core and the pod (and its node) from the
// module, checks them, and signs a token bound to the pod. The core's
// token authenticator later validates the binding by looking the pod up
// through its loopback client, which the same wrapper sends to the module.
const (
	// serviceaccount.WarnOnlyBoundTokenExpirationSeconds: the kubelet's
	// default; such tokens get a year of validity and a warning after it.
	warnOnlyBoundTokenExpirationSeconds = 60*60 + 7
	extendedExpirationSeconds           = 365 * 24 * 60 * 60
)

type tokenIssuer struct {
	gen       serviceaccount.TokenGenerator
	audiences []string
}

func newTokenIssuer(issuer, keyFile string, audiences []string) (*tokenIssuer, error) {
	if issuer == "" || keyFile == "" {
		return nil, fmt.Errorf("no service account issuer or signing key")
	}
	key, err := keyutil.PrivateKeyFromFile(keyFile)
	if err != nil {
		return nil, err
	}
	gen, err := serviceaccount.JWTTokenGenerator(issuer, key)
	if err != nil {
		return nil, err
	}
	if len(audiences) == 0 {
		audiences = []string{issuer}
	}
	return &tokenIssuer{gen: gen, audiences: audiences}, nil
}

func (d *delegator) tokenRequest(w http.ResponseWriter, r *http.Request, next http.Handler, b *backend, info *request.RequestInfo) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		responsewriters.InternalError(w, r, err)
		return
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	obj, _, err := tokenCodecs.UniversalDeserializer().Decode(body, nil, &authenticationv1.TokenRequest{})
	tr, ok := obj.(*authenticationv1.TokenRequest)
	iss := d.issuer.Load()
	if err != nil || !ok || iss == nil || tr.Spec.BoundObjectRef == nil || tr.Spec.BoundObjectRef.Kind != "Pod" {
		next.ServeHTTP(w, r)
		return
	}
	out, err := d.issueBound(r, next, b, iss, info, tr)
	if err != nil {
		responsewriters.ErrorNegotiated(err, tokenCodecs, tokenGV, w, r)
		return
	}
	responsewriters.WriteObjectNegotiated(tokenCodecs, negotiation.DefaultEndpointRestrictions, tokenGV, w, r, http.StatusCreated, out, false)
}

func (d *delegator) issueBound(r *http.Request, next http.Handler, b *backend, iss *tokenIssuer, info *request.RequestInfo, tr *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error) {
	ns, name, ref := info.Namespace, info.Name, tr.Spec.BoundObjectRef

	// The service account, from the core's own handler.
	saPath := "/api/v1/namespaces/" + url.PathEscape(ns) + "/serviceaccounts/" + url.PathEscape(name)
	rec := localGet(next, r, saPath, "application/json", &request.RequestInfo{
		IsResourceRequest: true, Path: saPath, Verb: "get", APIPrefix: "api", APIVersion: "v1",
		Namespace: ns, Resource: "serviceaccounts", Name: name, Parts: []string{"serviceaccounts", name},
	})
	if rec.Code == http.StatusNotFound {
		return nil, errors.NewNotFound(corev1.Resource("serviceaccounts"), name)
	}
	var sa corev1.ServiceAccount
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &sa) != nil {
		return nil, errors.NewInternalError(fmt.Errorf("reading service account %s/%s: %d", ns, name, rec.Code))
	}

	// The pod and its node, from the module.
	var pod corev1.Pod
	if err := b.getJSON(r, "/api/v1/namespaces/"+url.PathEscape(ns)+"/pods/"+url.PathEscape(ref.Name), &pod); err != nil {
		if errors.IsNotFound(err) {
			return nil, errors.NewNotFound(corev1.Resource("pods"), ref.Name)
		}
		return nil, err
	}
	if ref.UID != "" && pod.UID != ref.UID {
		return nil, errors.NewConflict(schema.GroupResource{Resource: "Pod"}, ref.Name,
			fmt.Errorf("the UID in the bound object reference (%s) does not match the UID in record. The object might have been deleted and then recreated", ref.UID))
	}
	if pod.Spec.ServiceAccountName != name {
		return nil, errors.NewBadRequest(fmt.Sprintf("cannot bind token for serviceaccount %q to pod running with different serviceaccount name.", name))
	}
	var node *api.Node
	if pod.Spec.NodeName != "" {
		var n corev1.Node
		if err := b.getJSON(r, "/api/v1/nodes/"+url.PathEscape(pod.Spec.NodeName), &n); err == nil {
			node = &api.Node{}
			if err := apiv1.Convert_v1_Node_To_core_Node(&n, node, nil); err != nil {
				return nil, errors.NewInternalError(err)
			}
		} else {
			node = &api.Node{ObjectMeta: metav1.ObjectMeta{Name: pod.Spec.NodeName}}
		}
	}

	var isa api.ServiceAccount
	var ipod api.Pod
	if err := apiv1.Convert_v1_ServiceAccount_To_core_ServiceAccount(&sa, &isa, nil); err != nil {
		return nil, errors.NewInternalError(err)
	}
	if err := apiv1.Convert_v1_Pod_To_core_Pod(&pod, &ipod, nil); err != nil {
		return nil, errors.NewInternalError(err)
	}

	out := tr.DeepCopy()
	if len(out.Spec.Audiences) == 0 {
		out.Spec.Audiences = iss.audiences
	}
	if out.Spec.ExpirationSeconds == nil {
		e := int64(warnOnlyBoundTokenExpirationSeconds)
		out.Spec.ExpirationSeconds = &e
	}
	exp, warnAfter := *out.Spec.ExpirationSeconds, int64(0)
	if exp == warnOnlyBoundTokenExpirationSeconds {
		warnAfter, exp = exp, extendedExpirationSeconds
	}
	sc, pc, err := serviceaccount.Claims(isa, &ipod, nil, node, nil, nil, exp, warnAfter, out.Spec.Audiences, nil)
	if err != nil {
		return nil, errors.NewInternalError(err)
	}
	tok, err := iss.gen.GenerateToken(r.Context(), sc, pc)
	if err != nil {
		return nil, errors.NewInternalError(fmt.Errorf("failed to generate token: %v", err))
	}
	out.APIVersion, out.Kind = tokenGV.String(), "TokenRequest"
	out.Spec.BoundObjectRef.UID = pod.UID
	out.Status = authenticationv1.TokenRequestStatus{
		Token:               tok,
		ExpirationTimestamp: metav1.NewTime(time.Now().Add(time.Duration(*out.Spec.ExpirationSeconds) * time.Second)),
	}
	return out, nil
}

// getJSON reads an object from the backend as the requesting user.
func (b *backend) getJSON(r *http.Request, path string, into any) error {
	user, _ := request.UserFrom(r.Context())
	u := *b.base
	u.Path = path
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	req.Header.Set("Accept", "application/json")
	resp, err := b.client(user.GetName(), user.GetGroups(), 10*time.Second).Do(req)
	if err != nil {
		return errors.NewServiceUnavailable("container module: " + err.Error())
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(resp.Body).Decode(into)
	case http.StatusNotFound:
		return errors.NewNotFound(schema.GroupResource{}, path)
	default:
		return errors.NewForbidden(schema.GroupResource{}, path, fmt.Errorf("container module answered %s", resp.Status))
	}
}
