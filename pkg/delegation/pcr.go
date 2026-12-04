package delegation

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiserver/pkg/endpoints/handlers/responsewriters"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes/scheme"
)

// pcrCreate proxies the creation of a PodCertificateRequest with the
// service account UID translated. The kubelet reads the service account
// from the core and names the core's UID; the module validates against
// its mirrored copy, which has a UID of its own.
func (d *delegator) pcrCreate(w http.ResponseWriter, r *http.Request, b *backend, info *request.RequestInfo) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		responsewriters.InternalError(w, r, err)
		return
	}
	_ = r.Body.Close()
	setBody := func(p []byte, contentType string) {
		r.Body = io.NopCloser(bytes.NewReader(p))
		r.ContentLength = int64(len(p))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
	}
	obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &certificatesv1.PodCertificateRequest{})
	pcr, ok := obj.(*certificatesv1.PodCertificateRequest)
	if err != nil || !ok {
		setBody(body, "")
		b.proxy(w, r)
		return
	}
	var sa corev1.ServiceAccount
	if err := b.getJSON(r, "/api/v1/namespaces/"+url.PathEscape(info.Namespace)+"/serviceaccounts/"+url.PathEscape(pcr.Spec.ServiceAccountName), &sa); err == nil && sa.UID != "" {
		pcr.Spec.ServiceAccountUID = sa.UID
	}
	pcr.APIVersion, pcr.Kind = "certificates.k8s.io/v1", "PodCertificateRequest"
	out, err := json.Marshal(pcr)
	if err != nil {
		setBody(body, "")
		b.proxy(w, r)
		return
	}
	setBody(out, "application/json")
	b.proxy(w, r)
}
