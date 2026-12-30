// Package webctl is the kubectl of the project's web pages: the part of its
// commands that Machines, Programs and Runs need, and the uncontained plugin.
// It is built on pkg/kube, which makes it small enough for a browser. The API
// server prints the tables, as it does for kubectl.
package webctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"sigs.k8s.io/yaml"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/enroll"
	"github.com/tym83/uncontained/pkg/join"
	"github.com/tym83/uncontained/pkg/kube"
)

// Env is what a command works with.
type Env struct {
	Client *kube.Client
	// Server and CA go into join links.
	Server string
	CA     []byte
	// Read returns a file that a command names.
	Read     func(name string) ([]byte, error)
	Out, Err io.Writer
}

// Help lists the commands.
const Help = `kubectl get <type> [name] [-n ns | -A] [-l k=v] [-o wide|yaml|json|name]
kubectl apply -f <file>
kubectl delete <type> <name> | -f <file>
kubectl label <type> <name> k=v | k-
kubectl patch <type> <name> -p '{"spec": ...}'
kubectl api-resources
kubectl uncontained join <machine> [--server URL] [--qr]
kubectl uncontained move <run> --to <machine>
kubectl uncontained output <run>
`

var errUsage = errors.New("unknown command. These work here:\n" + strings.TrimSuffix(Help, "\n"))

// Run runs a command line without the leading "kubectl" and returns its exit
// code.
func Run(ctx context.Context, e Env, args []string) int {
	if err := dispatch(ctx, e, args); err != nil {
		var se *kube.StatusError
		if errors.As(err, &se) && se.Reason != "" {
			_, _ = fmt.Fprintf(e.Err, "Error from server (%s): %s\n", se.Reason, se.Message)
		} else {
			_, _ = fmt.Fprintf(e.Err, "error: %v\n", err)
		}
		return 1
	}
	return 0
}

type options struct {
	namespace, selector, output, file, patch, to, server string
	all, qr, noCA                                        bool
	expiration                                           time.Duration
	args                                                 []string
}

func parse(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("kubectl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, n := range []string{"n", "namespace"} {
		fs.StringVar(&o.namespace, n, "default", "")
	}
	for _, n := range []string{"A", "all-namespaces"} {
		fs.BoolVar(&o.all, n, false, "")
	}
	for _, n := range []string{"l", "selector"} {
		fs.StringVar(&o.selector, n, "", "")
	}
	for _, n := range []string{"o", "output"} {
		fs.StringVar(&o.output, n, "", "")
	}
	for _, n := range []string{"f", "filename"} {
		fs.StringVar(&o.file, n, "", "")
	}
	for _, n := range []string{"p", "patch"} {
		fs.StringVar(&o.patch, n, "", "")
	}
	fs.String("type", "merge", "")
	fs.Bool("overwrite", true, "")
	fs.StringVar(&o.to, "to", "", "")
	fs.StringVar(&o.server, "server", "", "")
	fs.BoolVar(&o.qr, "qr", false, "")
	fs.BoolVar(&o.noCA, "no-ca", false, "")
	fs.DurationVar(&o.expiration, "expiration", 365*24*time.Hour, "")
	// Flags and arguments may be mixed, as in kubectl.
	for {
		if err := fs.Parse(args); err != nil {
			return o, fmt.Errorf("parse the command line: %w", err)
		}
		if fs.NArg() == 0 {
			return o, nil
		}
		o.args, args = append(o.args, fs.Arg(0)), fs.Args()[1:]
	}
}

// dispatch finds the command in args and runs it.
func dispatch(ctx context.Context, e Env, args []string) error {
	o, err := parse(split(args))
	if err != nil {
		return err
	}
	if len(o.args) == 0 {
		return errUsage
	}
	verb, rest := o.args[0], o.args[1:]
	switch {
	case verb == "get" && len(rest) >= 1:
		return get(ctx, e, o, rest)
	case verb == "apply" && o.file != "":
		return eachIn(e, o.file, func(obj map[string]any) error { return apply(ctx, e, o, obj) })
	case verb == "delete" && o.file != "":
		return eachIn(e, o.file, func(obj map[string]any) error {
			r, name, ns, err := locate(obj, o.namespace)
			if err != nil {
				return err
			}
			return remove(ctx, e, r, ns, name)
		})
	case verb == "delete" && len(rest) >= 1:
		return each(rest, func(r resource, name string) error { return remove(ctx, e, r, o.namespace, name) })
	case verb == "label" && len(rest) >= 2:
		return label(ctx, e, o, rest)
	case verb == "patch" && len(rest) >= 1 && o.patch != "":
		var patch map[string]any
		if err := yaml.Unmarshal([]byte(o.patch), &patch); err != nil {
			return fmt.Errorf("cannot parse the patch: %w", err)
		}
		return each(rest, func(r resource, name string) error {
			return change(ctx, e, r.path(o.namespace, name), patch, r.named(name)+" patched")
		})
	case verb == "help":
		_, _ = fmt.Fprint(e.Out, Help)
		return nil
	case verb == "api-resources":
		return apiResources(ctx, e)
	case verb == "uncontained" && len(rest) == 2:
		return plugin(ctx, e, o, rest[0], strings.TrimPrefix(strings.TrimPrefix(rest[1], "run/"), "machine/"))
	}
	return errUsage
}

// split separates short flags written together with their value (-ojson).
func split(args []string) []string {
	var out []string
	for _, a := range args {
		if len(a) > 2 && a[0] == '-' && strings.ContainsRune("onlfp", rune(a[1])) && a[2] != '=' {
			if known := []string{"-no-ca", "-output", "-namespace", "-filename", "-patch"}; !slices.ContainsFunc(known, func(k string) bool { return strings.HasPrefix(a, k) }) {
				out = append(out, a[:2], a[2:])
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// --- types and paths ---

type resource struct {
	kind, group, version, plural string
	cluster                      bool
	short                        []string
}

const rbac = "rbac.authorization.k8s.io"

var resources = []resource{
	{"Machine", api.Group, api.Version, "machines", true, []string{"mach"}},
	{"Program", api.Group, api.Version, "programs", false, []string{"prog"}},
	{"Run", api.Group, api.Version, "runs", false, nil},
	{"Namespace", "", "v1", "namespaces", true, []string{"ns"}},
	{"ConfigMap", "", "v1", "configmaps", false, []string{"cm"}},
	{"Secret", "", "v1", "secrets", false, nil},
	{"ServiceAccount", "", "v1", "serviceaccounts", false, []string{"sa"}},
	{"Lease", "coordination.k8s.io", "v1", "leases", false, nil},
	{"ClusterRole", rbac, "v1", "clusterroles", true, nil},
	{"ClusterRoleBinding", rbac, "v1", "clusterrolebindings", true, nil},
	{"Role", rbac, "v1", "roles", false, nil},
	{"RoleBinding", rbac, "v1", "rolebindings", false, nil},
	{"CustomResourceDefinition", "apiextensions.k8s.io", "v1", "customresourcedefinitions", true, []string{"crd", "crds"}},
}

func (r resource) apiVersion() string { return strings.TrimPrefix(r.group+"/"+r.version, "/") }

// named is how kubectl names an object: program.uncontained.dev/hello.
func (r resource) named(name string) string {
	return strings.TrimSuffix(strings.ToLower(r.kind)+"."+r.group, ".") + "/" + name
}

func (r resource) path(ns, name string) string {
	p := "/apis/" + r.apiVersion()
	if r.group == "" {
		p = "/api/" + r.version
	}
	if !r.cluster && ns != "" {
		p += "/namespaces/" + ns
	}
	p += "/" + r.plural
	if name != "" {
		p += "/" + url.PathEscape(name)
	}
	return p
}

func find(word string) (resource, error) {
	w := strings.ToLower(word)
	for _, r := range resources {
		if w == r.plural || w == strings.ToLower(r.kind) || slices.Contains(r.short, w) || w == r.plural+"."+r.group {
			return r, nil
		}
	}
	return resource{}, fmt.Errorf("the server doesn't have a resource type %q", word)
}

// each calls fn for "type name...", or for "type/name...".
func each(args []string, fn func(resource, string) error) error {
	if !strings.Contains(args[0], "/") {
		r, err := find(args[0])
		if err != nil {
			return err
		}
		if len(args) == 1 {
			return errors.New("resource(s) were provided, but no name was specified")
		}
		for _, name := range args[1:] {
			if err := fn(r, name); err != nil {
				return err
			}
		}
		return nil
	}
	for _, a := range args {
		kind, name, _ := strings.Cut(a, "/")
		r, err := find(kind)
		if err != nil {
			return err
		}
		if err := fn(r, name); err != nil {
			return err
		}
	}
	return nil
}

// --- the commands ---

func get(ctx context.Context, e Env, o options, args []string) error {
	word, name, slash := strings.Cut(args[0], "/")
	if !slash && len(args) > 1 {
		name = args[1]
	}
	r, err := find(word)
	if err != nil {
		return err
	}
	ns := o.namespace
	if o.all {
		ns = ""
	}
	path := r.path(ns, name)
	if o.selector != "" {
		path += "?labelSelector=" + url.QueryEscape(o.selector)
	}
	switch o.output {
	case "", "wide":
		return table(ctx, e, path, r, o)
	case "json", "yaml", "name":
	default:
		return fmt.Errorf("unable to match a printer suitable for the output format %q, allowed formats are: json,name,wide,yaml", o.output)
	}
	var obj map[string]any
	if err := e.Client.Get(ctx, path, &obj); err != nil {
		return fmt.Errorf("get %s: %w", r.plural, err)
	}
	if o.output == "name" {
		items, isList := obj["items"].([]any)
		if !isList {
			items = []any{obj}
		}
		for _, item := range items {
			_, _ = fmt.Fprintln(e.Out, r.named(text(item, "metadata", "name")))
		}
		return nil
	}
	strip(obj)
	b, err := json.MarshalIndent(obj, "", "    ")
	if err == nil && o.output == "yaml" {
		b, err = yaml.JSONToYAML(b)
	}
	if err != nil {
		return fmt.Errorf("print as %s: %w", o.output, err)
	}
	_, _ = fmt.Fprintln(e.Out, strings.TrimRight(string(b), "\n"))
	return nil
}

// strip leaves out managedFields, as kubectl does.
func strip(obj map[string]any) {
	if m, ok := obj["metadata"].(map[string]any); ok {
		delete(m, "managedFields")
	}
	items, _ := obj["items"].([]any)
	for _, i := range items {
		if m, ok := i.(map[string]any); ok {
			strip(m)
		}
	}
}

func text(obj any, path ...string) string {
	for _, p := range path {
		m, _ := obj.(map[string]any)
		obj = m[p]
	}
	s, _ := obj.(string)
	return s
}

const tableType = "application/json;as=Table;v=v1;g=meta.k8s.io"

func table(ctx context.Context, e Env, path string, r resource, o options) error {
	var t struct {
		Columns []struct {
			Name     string `json:"name"`
			Priority int    `json:"priority"`
		} `json:"columnDefinitions"`
		Rows []struct {
			Cells  []any          `json:"cells"`
			Object map[string]any `json:"object"`
		} `json:"rows"`
	}
	if err := getAs(ctx, e.Client, path, tableType, &t); err != nil {
		return err
	}
	if len(t.Rows) == 0 {
		where := " in " + o.namespace + " namespace."
		if r.cluster || o.all {
			where = ""
		}
		_, _ = fmt.Fprintf(e.Err, "No resources found%s\n", where)
		return nil
	}
	w := tabwriter.NewWriter(e.Out, 0, 8, 3, ' ', 0)
	line := func(ns string, cell func(i int) string) {
		var cells []string
		if o.all && !r.cluster {
			cells = append(cells, ns)
		}
		for i, c := range t.Columns {
			if c.Priority == 0 || o.output == "wide" {
				cells = append(cells, cell(i))
			}
		}
		_, _ = fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	line("NAMESPACE", func(i int) string { return strings.ToUpper(t.Columns[i].Name) })
	for _, row := range t.Rows {
		line(text(row.Object, "metadata", "namespace"), func(i int) string { return cellText(row.Cells[i]) })
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("print the table: %w", err)
	}
	return nil
}

func cellText(v any) string {
	switch v := v.(type) {
	case nil:
		return "<none>"
	case string:
		if v == "" {
			return "<none>"
		}
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// getAs is a GET with an Accept header, which pkg/kube does not need.
func getAs(ctx context.Context, c *kube.Client, path, accept string, out any) error {
	copied := &kube.Client{Server: c.Server, Token: c.Token, UserAgent: c.UserAgent, HTTP: &http.Client{Transport: acceptAs{accept, c.HTTP.Transport}, Timeout: c.HTTP.Timeout}}
	if err := copied.Get(ctx, path, out); err != nil {
		return fmt.Errorf("get a table: %w", err)
	}
	return nil
}

type acceptAs struct {
	accept string
	next   http.RoundTripper
}

func (a acceptAs) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Accept", a.accept)
	if a.next == nil {
		return http.DefaultTransport.RoundTrip(r) //nolint:wrapcheck // url.Error.Timeout asserts the type of what a RoundTripper returns
	}
	return a.next.RoundTrip(r) //nolint:wrapcheck // url.Error.Timeout asserts the type of what a RoundTripper returns
}

func eachIn(e Env, file string, fn func(map[string]any) error) error {
	b, err := e.Read(file)
	if err != nil {
		return err
	}
	found := false
	for doc := range strings.SplitSeq("\n"+string(b), "\n---") {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			return fmt.Errorf("error parsing %s: %w", file, err)
		}
		if len(obj) == 0 {
			continue
		}
		found = true
		if err := fn(obj); err != nil {
			return err
		}
	}
	if !found {
		return errors.New("no objects passed to apply")
	}
	return nil
}

func locate(obj map[string]any, namespace string) (r resource, name, ns string, err error) {
	kind, version := text(obj, "kind"), text(obj, "apiVersion")
	for _, x := range resources {
		if x.kind == kind && x.apiVersion() == version {
			r = x
		}
	}
	if r.kind == "" {
		return r, "", "", fmt.Errorf("no matches for kind %q in version %q", kind, version)
	}
	if name = text(obj, "metadata", "name"); name == "" {
		return r, "", "", errors.New("resource name may not be empty")
	}
	if ns = text(obj, "metadata", "namespace"); ns == "" {
		ns = namespace
	}
	return r, name, ns, nil
}

const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// apply creates the object, or changes it with a merge patch in which fields
// that the previous apply had and this one has not are removed.
func apply(ctx context.Context, e Env, o options, obj map[string]any) error {
	r, name, ns, err := locate(obj, o.namespace)
	if err != nil {
		return err
	}
	applied, err := json.Marshal(obj)
	if err != nil {
		return fmt.Errorf("encode %s: %w", r.named(name), err)
	}
	var current map[string]any
	err = e.Client.Get(ctx, r.path(ns, name), &current)
	if kube.IsNotFound(err) {
		annotate(obj, string(applied))
		if err := e.Client.Create(ctx, r.path(ns, "")+"?fieldValidation=Strict", obj, nil); err != nil {
			return fmt.Errorf("create %s: %w", r.named(name), err)
		}
		_, _ = fmt.Fprintln(e.Out, r.named(name)+" created")
		return nil
	}
	if err != nil {
		return fmt.Errorf("get %s: %w", r.named(name), err)
	}
	var before map[string]any
	annotations, _ := current["metadata"].(map[string]any)["annotations"].(map[string]any)
	previous, _ := annotations[lastApplied].(string)
	_ = json.Unmarshal([]byte(previous), &before)
	if previous == string(applied) {
		_, _ = fmt.Fprintln(e.Out, r.named(name)+" unchanged")
		return nil
	}
	removed(before, obj)
	annotate(obj, string(applied))
	if err := e.Client.MergePatch(ctx, r.path(ns, name)+"?fieldValidation=Strict", obj, nil); err != nil {
		return fmt.Errorf("change %s: %w", r.named(name), err)
	}
	_, _ = fmt.Fprintln(e.Out, r.named(name)+" configured")
	return nil
}

func annotate(obj map[string]any, applied string) {
	meta, _ := obj["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	if annotations == nil {
		annotations = map[string]any{}
		meta["annotations"] = annotations
	}
	annotations[lastApplied] = applied
}

// removed puts a null into now for every field that only before has.
func removed(before, now map[string]any) {
	for k, old := range before {
		current, ok := now[k]
		if !ok {
			now[k] = nil
			continue
		}
		oldMap, a := old.(map[string]any)
		currentMap, b := current.(map[string]any)
		if a && b {
			removed(oldMap, currentMap)
		}
	}
}

func remove(ctx context.Context, e Env, r resource, ns, name string) error {
	if err := e.Client.Delete(ctx, r.path(ns, name)); err != nil {
		return fmt.Errorf("delete %s: %w", r.named(name), err)
	}
	group := strings.TrimSuffix(strings.ToLower(r.kind)+"."+r.group, ".")
	where := " from " + ns + " namespace"
	if r.cluster {
		where = ""
	}
	_, _ = fmt.Fprintf(e.Out, "%s %q deleted%s\n", group, name, where)
	return nil
}

func label(ctx context.Context, e Env, o options, args []string) error {
	labels := map[string]any{}
	var objects []string
	for _, a := range args {
		if k, v, ok := strings.Cut(a, "="); ok {
			labels[k] = v
		} else if k, ok := strings.CutSuffix(a, "-"); ok {
			labels[k] = nil
		} else {
			objects = append(objects, a)
		}
	}
	if len(labels) == 0 || len(objects) == 0 {
		return errors.New("name an object and a label, k=v or k-")
	}
	return each(objects, func(r resource, name string) error {
		return change(ctx, e, r.path(o.namespace, name), map[string]any{"metadata": map[string]any{"labels": labels}}, r.named(name)+" labeled")
	})
}

// change patches the object at path and says that it is done.
func change(ctx context.Context, e Env, path string, patch map[string]any, done string) error {
	if err := e.Client.MergePatch(ctx, path, patch, nil); err != nil {
		return fmt.Errorf("change the object: %w", err)
	}
	_, _ = fmt.Fprintln(e.Out, done)
	return nil
}

func apiResources(ctx context.Context, e Env) error {
	type list struct {
		Resources []struct {
			Name       string   `json:"name"`
			Kind       string   `json:"kind"`
			Namespaced bool     `json:"namespaced"`
			ShortNames []string `json:"shortNames"`
		} `json:"resources"`
	}
	var groups struct {
		Groups []struct {
			Preferred struct {
				GroupVersion string `json:"groupVersion"`
			} `json:"preferredVersion"`
		} `json:"groups"`
	}
	if err := e.Client.Get(ctx, "/apis", &groups); err != nil {
		return fmt.Errorf("list the API groups: %w", err)
	}
	versions := []string{"v1"}
	for _, g := range groups.Groups {
		versions = append(versions, g.Preferred.GroupVersion)
	}
	w := tabwriter.NewWriter(e.Out, 0, 8, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tSHORTNAMES\tAPIVERSION\tNAMESPACED\tKIND")
	for _, v := range versions {
		path := "/apis/" + v
		if v == "v1" {
			path = "/api/v1"
		}
		var l list
		if err := e.Client.Get(ctx, path, &l); err != nil {
			return fmt.Errorf("list the types of %s: %w", v, err)
		}
		for _, r := range l.Resources {
			if !strings.Contains(r.Name, "/") {
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\n", r.Name, strings.Join(r.ShortNames, ","), v, r.Namespaced, r.Kind)
			}
		}
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("print the table: %w", err)
	}
	return nil
}

// plugin is kubectl uncontained.
func plugin(ctx context.Context, e Env, o options, command, name string) error {
	switch command {
	case "qr": // of any text, for the console
		return printQR(e, name)
	case "join":
		return joinLink(ctx, e, o, name)
	case "move":
		return move(ctx, e, o, name)
	case "output":
		return output(ctx, e, o, name)
	}
	return errUsage
}

func printQR(e Env, text string) error {
	code, err := join.QR(text)
	if err != nil {
		return fmt.Errorf("print the QR code: %w", err)
	}
	_, _ = fmt.Fprint(e.Out, code)
	return nil
}

func joinLink(ctx context.Context, e Env, o options, name string) error {
	token, err := enroll.Machine(ctx, e.Client, enroll.Options{Name: name, Expiration: o.expiration})
	if err != nil {
		return fmt.Errorf("enroll %s: %w", name, err)
	}
	l := join.Link{Server: e.Server, Token: token, Name: name, CA: e.CA}
	if o.server != "" {
		l.Server = o.server
	}
	if o.noCA {
		l.CA = nil
	}
	_, _ = fmt.Fprintln(e.Out, l)
	if o.qr {
		return printQR(e, l.String())
	}
	return nil
}

func move(ctx context.Context, e Env, o options, run string) error {
	if o.to == "" {
		return errUsage
	}
	machines, runs := resources[0], resources[2]
	if err := e.Client.Get(ctx, machines.path("", o.to), nil); err != nil {
		return fmt.Errorf("get machine %s: %w", o.to, err)
	}
	return change(ctx, e, runs.path(o.namespace, run), map[string]any{"spec": map[string]any{"machineName": o.to}}, "run/"+run+" moving to "+o.to)
}

func output(ctx context.Context, e Env, o options, run string) error {
	var r api.Run
	if err := e.Client.Get(ctx, resources[2].path(o.namespace, run), &r); err != nil {
		return fmt.Errorf("get run %s: %w", run, err)
	}
	for _, l := range r.Status.Output {
		_, _ = fmt.Fprintln(e.Out, l)
	}
	return nil
}
