package delegation

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
)

// mirroredLabel marks objects the core copied into a module.
const mirroredLabel = "uncontained.dev/mirrored-from-core"

// createThrough serves the create in the core and, when it succeeded,
// creates the same namespace or service account in the module before the
// client gets the answer.
func (d *delegator) createThrough(w http.ResponseWriter, r *http.Request, next http.Handler, b *backend, info *request.RequestInfo) {
	// The copy happens before the client sees the answer: hold it.
	hold := &holdWriter{header: http.Header{}}
	next.ServeHTTP(hold, r)
	if hold.code == http.StatusCreated || hold.code == http.StatusOK {
		obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(hold.body.Bytes(), nil, nil)
		if err == nil {
			b.copyIn(obj)
		} else {
			klog.V(2).InfoS("delegation: decode created object", "resource", info.Resource, "err", err)
		}
	}
	for k, v := range hold.header {
		w.Header()[k] = v
	}
	if hold.code == 0 {
		hold.code = http.StatusOK
	}
	w.WriteHeader(hold.code)
	_, _ = w.Write(hold.body.Bytes())
}

type holdWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (h *holdWriter) Header() http.Header { return h.header }
func (h *holdWriter) WriteHeader(code int) {
	if h.code == 0 {
		h.code = code
	}
}
func (h *holdWriter) Write(p []byte) (int, error) {
	if h.code == 0 {
		h.code = http.StatusOK
	}
	return h.body.Write(p)
}

// copyIn creates a namespace or service account in the module, as
// system:apiserver of the core.
func (b *backend) copyIn(obj runtime.Object) {
	var path string
	var out any
	meta := func(m metav1.ObjectMeta) metav1.ObjectMeta {
		labels := map[string]string{mirroredLabel: "true"}
		for k, v := range m.Labels {
			labels[k] = v
		}
		return metav1.ObjectMeta{Name: m.Name, Namespace: m.Namespace, Labels: labels, Annotations: m.Annotations}
	}
	switch o := obj.(type) {
	case *corev1.Namespace:
		path = "/api/v1/namespaces"
		out = &corev1.Namespace{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"}, ObjectMeta: meta(o.ObjectMeta)}
	case *corev1.ServiceAccount:
		path = "/api/v1/namespaces/" + o.Namespace + "/serviceaccounts"
		out = &corev1.ServiceAccount{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"}, ObjectMeta: meta(o.ObjectMeta),
			AutomountServiceAccountToken: o.AutomountServiceAccountToken, ImagePullSecrets: o.ImagePullSecrets}
	default:
		return
	}
	body, err := json.Marshal(out)
	if err != nil {
		return
	}
	u := *b.base
	u.Path = path
	req, _ := http.NewRequest(http.MethodPost, u.String(), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client("system:apiserver", []string{"system:masters", "system:authenticated"}, 5*time.Second).Do(req)
	if err != nil {
		klog.InfoS("delegation: copying into the module failed, the mirror will retry", "path", path, "err", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusConflict {
		klog.InfoS("delegation: copying into the module failed, the mirror will retry", "path", path, "status", resp.Status)
	}
}
