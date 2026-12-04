package nodeprovider

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	podresource "k8s.io/kubernetes/pkg/api/v1/resource"
	"k8s.io/kubernetes/pkg/fieldpath"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// runSpec turns a container of a Pod into the spec of a Run on machine m:
// the image and its platform, command and args with $(VAR) references
// expanded, the resolved environment and the Pod's volumes as files.
func (p *Provider) runSpec(ctx context.Context, pod *corev1.Pod, c *corev1.Container, m *api.Machine, ip string) (api.RunSpec, error) {
	// The downward API sees the Pod as it will be: on its node, with its
	// address (the machine's, or its own from the machine's pod CIDR).
	view := pod.DeepCopy()
	if ip != "" {
		view.Status.PodIP, view.Status.PodIPs = ip, []corev1.PodIP{{IP: ip}}
	}
	if h := PodIP(m); h != "" {
		view.Status.HostIP, view.Status.HostIPs = h, []corev1.HostIP{{IP: h}}
	}
	env, err := p.resolveEnv(ctx, view, c)
	if err != nil {
		return api.RunSpec{}, err
	}
	vars := map[string]string{}
	for _, e := range env {
		vars[e.Name] = e.Value
	}
	expand := func(in []string) []string {
		var out []string
		for _, s := range in {
			out = append(out, Expand(s, vars))
		}
		return out
	}
	files, err := p.volumeFiles(ctx, view, c)
	if err != nil {
		return api.RunSpec{}, err
	}
	policy := string(pod.Spec.RestartPolicy)
	if policy == "" {
		policy = "Always"
	}
	host := pod.Spec.Hostname
	if host == "" {
		host = pod.Name
	}
	if len(host) > 63 {
		host = host[:63]
	}
	spec := api.RunSpec{
		MachineName:   m.Name,
		OS:            m.Status.OS,
		Image:         c.Image,
		Platform:      containerCapability(m),
		Command:       expand(c.Command),
		Args:          expand(c.Args),
		ReplaceCmd:    true,
		Env:           env,
		RestartPolicy: policy,
		Hostname:      host,
		Files:         files,
		Sandbox:       string(pod.UID),
		Limits:        podLimits(pod),
	}
	if m.Status.PodCIDR != "" {
		spec.PodIP = ip
	}
	return spec, nil
}

// Expand replaces $(VAR) with the value of VAR when it is defined and $$
// with $, as the kubelet does in env values, commands and args.
func Expand(s string, vars map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case '$':
			b.WriteByte('$')
			i++
		case '(':
			end := strings.IndexByte(s[i+2:], ')')
			if end < 0 {
				b.WriteString(s[i:])
				return b.String()
			}
			name := s[i+2 : i+2+end]
			if v, ok := vars[name]; ok {
				b.WriteString(v)
			} else {
				b.WriteString(s[i : i+3+end])
			}
			i += 2 + end
		default:
			b.WriteByte('$')
		}
	}
	return b.String()
}

func (p *Provider) configMap(ctx context.Context, ns, name string) (*corev1.ConfigMap, error) {
	return p.kc.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
}

func (p *Provider) secret(ctx context.Context, ns, name string) (*corev1.Secret, error) {
	return p.kc.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
}

// resolveEnv resolves envFrom and env of a container in the kubelet's
// order: envFrom first, env after it, each value expanded against the
// variables defined before it.
func (p *Provider) resolveEnv(ctx context.Context, pod *corev1.Pod, c *corev1.Container) ([]api.EnvVar, error) {
	var out []api.EnvVar
	vars := map[string]string{}
	set := func(k, v string) {
		if _, ok := vars[k]; ok {
			for i := range out {
				if out[i].Name == k {
					out[i].Value = v
				}
			}
		} else {
			out = append(out, api.EnvVar{Name: k, Value: v})
		}
		vars[k] = v
	}
	optional := func(b *bool) bool { return b != nil && *b }
	for _, ef := range c.EnvFrom {
		var data map[string]string
		switch {
		case ef.ConfigMapRef != nil:
			cm, err := p.configMap(ctx, pod.Namespace, ef.ConfigMapRef.Name)
			if err != nil {
				if apierrors.IsNotFound(err) && optional(ef.ConfigMapRef.Optional) {
					continue
				}
				return nil, fmt.Errorf("configmap %q: %w", ef.ConfigMapRef.Name, err)
			}
			data = cm.Data
		case ef.SecretRef != nil:
			s, err := p.secret(ctx, pod.Namespace, ef.SecretRef.Name)
			if err != nil {
				if apierrors.IsNotFound(err) && optional(ef.SecretRef.Optional) {
					continue
				}
				return nil, fmt.Errorf("secret %q: %w", ef.SecretRef.Name, err)
			}
			data = map[string]string{}
			for k, v := range s.Data {
				data[k] = string(v)
			}
		}
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			set(ef.Prefix+k, data[k])
		}
	}
	for _, e := range c.Env {
		if e.ValueFrom == nil {
			set(e.Name, Expand(e.Value, vars))
			continue
		}
		vf := e.ValueFrom
		switch {
		case vf.FieldRef != nil:
			v, err := fieldpath.ExtractFieldPathAsString(pod, vf.FieldRef.FieldPath)
			if err != nil {
				v, err = podField(pod, vf.FieldRef.FieldPath)
				if err != nil {
					return nil, fmt.Errorf("env %s: %w", e.Name, err)
				}
			}
			set(e.Name, v)
		case vf.ResourceFieldRef != nil:
			v, err := p.resourceValue(pod, c.Name, vf.ResourceFieldRef)
			if err != nil {
				return nil, fmt.Errorf("env %s: %w", e.Name, err)
			}
			set(e.Name, v)
		case vf.ConfigMapKeyRef != nil:
			ref := vf.ConfigMapKeyRef
			cm, err := p.configMap(ctx, pod.Namespace, ref.Name)
			if err != nil {
				if apierrors.IsNotFound(err) && optional(ref.Optional) {
					continue
				}
				return nil, fmt.Errorf("configmap %q: %w", ref.Name, err)
			}
			v, ok := cm.Data[ref.Key]
			if !ok {
				if optional(ref.Optional) {
					continue
				}
				return nil, fmt.Errorf("configmap %q has no key %q", ref.Name, ref.Key)
			}
			set(e.Name, v)
		case vf.SecretKeyRef != nil:
			ref := vf.SecretKeyRef
			s, err := p.secret(ctx, pod.Namespace, ref.Name)
			if err != nil {
				if apierrors.IsNotFound(err) && optional(ref.Optional) {
					continue
				}
				return nil, fmt.Errorf("secret %q: %w", ref.Name, err)
			}
			v, ok := s.Data[ref.Key]
			if !ok {
				if optional(ref.Optional) {
					continue
				}
				return nil, fmt.Errorf("secret %q has no key %q", ref.Name, ref.Key)
			}
			set(e.Name, string(v))
		}
	}
	return out, nil
}

// podField answers the downward API fields that fieldpath leaves to the
// kubelet.
func podField(pod *corev1.Pod, fp string) (string, error) {
	switch fp {
	case "spec.nodeName":
		return pod.Spec.NodeName, nil
	case "spec.serviceAccountName":
		return pod.Spec.ServiceAccountName, nil
	case "status.hostIP":
		return pod.Status.HostIP, nil
	case "status.hostIPs":
		var ips []string
		for _, ip := range pod.Status.HostIPs {
			ips = append(ips, ip.IP)
		}
		return strings.Join(ips, ","), nil
	case "status.podIP":
		return pod.Status.PodIP, nil
	case "status.podIPs":
		var ips []string
		for _, ip := range pod.Status.PodIPs {
			ips = append(ips, ip.IP)
		}
		return strings.Join(ips, ","), nil
	}
	return "", fmt.Errorf("unsupported field path %q", fp)
}

// resourceValue answers a resourceFieldRef; a limit that is not set is
// the node's allocatable amount, as with the kubelet.
func (p *Provider) resourceValue(pod *corev1.Pod, container string, ref *corev1.ResourceFieldSelector) (string, error) {
	if ref.ContainerName != "" {
		container = ref.ContainerName
	}
	alloc := corev1.ResourceList{corev1.ResourceCPU: p.o.CPU, corev1.ResourceMemory: p.o.Memory}
	return podresource.ExtractResourceValueByContainerNameAndNodeAllocatable(ref, pod, container, alloc)
}

// volumeFiles renders the volumes a container mounts into files at their
// mount paths: configMap, secret, downwardAPI and projected volumes as
// files, emptyDir as a directory. Other volume kinds are not supported.
func (p *Provider) volumeFiles(ctx context.Context, pod *corev1.Pod, c *corev1.Container) ([]api.File, error) {
	vols := map[string]*corev1.Volume{}
	for i := range pod.Spec.Volumes {
		vols[pod.Spec.Volumes[i].Name] = &pod.Spec.Volumes[i]
	}
	var out []api.File
	for _, vm := range c.VolumeMounts {
		v := vols[vm.Name]
		if v == nil {
			continue
		}
		if v.EmptyDir != nil {
			out = append(out, api.File{Path: vm.MountPath, Dir: true, Mode: 0o777})
			continue
		}
		files, err := p.volumeContent(ctx, pod, c, v)
		if err != nil {
			return nil, fmt.Errorf("volume %s: %w", v.Name, err)
		}
		if files == nil {
			continue
		}
		if vm.SubPath != "" {
			for _, f := range files {
				if f.Path == vm.SubPath {
					f.Path = vm.MountPath
					out = append(out, f)
				}
			}
			continue
		}
		out = append(out, api.File{Path: vm.MountPath, Dir: true, Mode: 0o755})
		for _, f := range files {
			f.Path = path.Join(vm.MountPath, f.Path)
			out = append(out, f)
		}
	}
	return out, nil
}

func mode(item *int32, def *int32, fallback int32) int32 {
	switch {
	case item != nil:
		return *item
	case def != nil:
		return *def
	}
	return fallback
}

// keyFiles lays out the keys of a configMap or secret, all of them or the
// listed items.
func keyFiles(data map[string][]byte, items []corev1.KeyToPath, defMode *int32, optional bool, what string) ([]api.File, error) {
	var out []api.File
	if len(items) == 0 {
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, api.File{Path: k, Data: data[k], Mode: mode(nil, defMode, 0o644)})
		}
		return out, nil
	}
	for _, it := range items {
		d, ok := data[it.Key]
		if !ok {
			if optional {
				continue
			}
			return nil, fmt.Errorf("%s has no key %q", what, it.Key)
		}
		out = append(out, api.File{Path: it.Path, Data: d, Mode: mode(it.Mode, defMode, 0o644)})
	}
	return out, nil
}

func configMapData(cm *corev1.ConfigMap) map[string][]byte {
	d := map[string][]byte{}
	for k, v := range cm.Data {
		d[k] = []byte(v)
	}
	for k, v := range cm.BinaryData {
		d[k] = v
	}
	return d
}

func (p *Provider) configMapFiles(ctx context.Context, ns, name string, items []corev1.KeyToPath, defMode *int32, opt *bool) ([]api.File, error) {
	cm, err := p.configMap(ctx, ns, name)
	if err != nil {
		if apierrors.IsNotFound(err) && opt != nil && *opt {
			return []api.File{}, nil
		}
		return nil, fmt.Errorf("configmap %q: %w", name, err)
	}
	return keyFiles(configMapData(cm), items, defMode, opt != nil && *opt, "configmap "+name)
}

func (p *Provider) secretFiles(ctx context.Context, ns, name string, items []corev1.KeyToPath, defMode *int32, opt *bool) ([]api.File, error) {
	s, err := p.secret(ctx, ns, name)
	if err != nil {
		if apierrors.IsNotFound(err) && opt != nil && *opt {
			return []api.File{}, nil
		}
		return nil, fmt.Errorf("secret %q: %w", name, err)
	}
	return keyFiles(s.Data, items, defMode, opt != nil && *opt, "secret "+name)
}

func (p *Provider) downwardFiles(pod *corev1.Pod, container string, items []corev1.DownwardAPIVolumeFile, defMode *int32) ([]api.File, error) {
	var out []api.File
	for _, it := range items {
		var v string
		var err error
		switch {
		case it.FieldRef != nil:
			v, err = fieldpath.ExtractFieldPathAsString(pod, it.FieldRef.FieldPath)
			if err != nil {
				v, err = podField(pod, it.FieldRef.FieldPath)
			}
		case it.ResourceFieldRef != nil:
			v, err = p.resourceValue(pod, container, it.ResourceFieldRef)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", it.Path, err)
		}
		out = append(out, api.File{Path: it.Path, Data: []byte(v), Mode: mode(it.Mode, defMode, 0o644)})
	}
	return out, nil
}

func (p *Provider) volumeContent(ctx context.Context, pod *corev1.Pod, c *corev1.Container, v *corev1.Volume) ([]api.File, error) {
	switch {
	case v.ConfigMap != nil:
		return p.configMapFiles(ctx, pod.Namespace, v.ConfigMap.Name, v.ConfigMap.Items, v.ConfigMap.DefaultMode, v.ConfigMap.Optional)
	case v.Secret != nil:
		return p.secretFiles(ctx, pod.Namespace, v.Secret.SecretName, v.Secret.Items, v.Secret.DefaultMode, v.Secret.Optional)
	case v.DownwardAPI != nil:
		return p.downwardFiles(pod, c.Name, v.DownwardAPI.Items, v.DownwardAPI.DefaultMode)
	case v.Projected != nil:
		var out []api.File
		def := v.Projected.DefaultMode
		for _, src := range v.Projected.Sources {
			var fs []api.File
			var err error
			switch {
			case src.ConfigMap != nil:
				fs, err = p.configMapFiles(ctx, pod.Namespace, src.ConfigMap.Name, src.ConfigMap.Items, def, src.ConfigMap.Optional)
			case src.Secret != nil:
				fs, err = p.secretFiles(ctx, pod.Namespace, src.Secret.Name, src.Secret.Items, def, src.Secret.Optional)
			case src.DownwardAPI != nil:
				fs, err = p.downwardFiles(pod, c.Name, src.DownwardAPI.Items, def)
			case src.ServiceAccountToken != nil:
				fs, err = p.tokenFile(ctx, pod, src.ServiceAccountToken, def)
			}
			if err != nil {
				return nil, err
			}
			out = append(out, fs...)
		}
		return out, nil
	}
	p.o.Logf("pod %s/%s: volume %s: only configMap, secret, downwardAPI, projected and emptyDir volumes are supported", pod.Namespace, pod.Name, v.Name)
	return nil, nil
}

// tokenFile asks for a service account token bound to the Pod. It is not
// refreshed: it stays valid until it expires or the Pod is deleted.
func (p *Provider) tokenFile(ctx context.Context, pod *corev1.Pod, src *corev1.ServiceAccountTokenProjection, def *int32) ([]api.File, error) {
	sa := pod.Spec.ServiceAccountName
	if sa == "" {
		sa = "default"
	}
	tr := &authv1.TokenRequest{Spec: authv1.TokenRequestSpec{
		ExpirationSeconds: src.ExpirationSeconds,
		BoundObjectRef:    &authv1.BoundObjectReference{Kind: "Pod", APIVersion: "v1", Name: pod.Name, UID: pod.UID},
	}}
	if src.Audience != "" {
		tr.Spec.Audiences = []string{src.Audience}
	}
	out, err := p.kc.CoreV1().ServiceAccounts(pod.Namespace).CreateToken(ctx, sa, tr, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("token for service account %s: %w", sa, err)
	}
	return []api.File{{Path: src.Path, Data: []byte(out.Status.Token), Mode: mode(nil, def, 0o600)}}, nil
}
