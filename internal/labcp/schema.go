package labcp

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/client-go/util/jsonpath"
	"sigs.k8s.io/yaml"

	"github.com/tym83/uncontained/deploy"
)

// resource is a type the server has.
type resource struct {
	kind, group, version, plural string
	cluster, status              bool
	short                        []string
	columns                      []column
	schema                       *schema
}

type column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	JSONPath string `json:"jsonPath"`
	Priority int    `json:"priority"`
}

// schema is the part of OpenAPI that the CRDs use, without their CEL rules.
type schema struct {
	Type       string             `json:"type"`
	Properties map[string]*schema `json:"properties"`
	Additional json.RawMessage    `json:"additionalProperties"`
	Items      *schema            `json:"items"`
	Required   []string           `json:"required"`
	Enum       []any              `json:"enum"`
	Preserve   bool               `json:"x-kubernetes-preserve-unknown-fields"`
}

// Types of the values that a schema describes.
const (
	typeObject = "object"
	typeString = "string"
)

const rbac = "rbac.authorization.k8s.io"

func builtin() []*resource {
	return []*resource{
		{kind: "Namespace", version: "v1", plural: "namespaces", cluster: true, short: []string{"ns"}},
		{kind: "ConfigMap", version: "v1", plural: "configmaps", short: []string{"cm"}},
		{kind: "ServiceAccount", version: "v1", plural: "serviceaccounts", short: []string{"sa"}},
		{kind: "Lease", group: "coordination.k8s.io", version: "v1", plural: "leases"},
		{kind: "ClusterRole", group: rbac, version: "v1", plural: "clusterroles", cluster: true},
		{kind: "ClusterRoleBinding", group: rbac, version: "v1", plural: "clusterrolebindings", cluster: true},
		{kind: "Role", group: rbac, version: "v1", plural: "roles"},
		{kind: "RoleBinding", group: rbac, version: "v1", plural: "rolebindings"},
	}
}

// custom reads the types of the project from its CRDs.
func custom() ([]*resource, error) {
	files, err := fs.Glob(deploy.CRDs, "crds/*.yaml")
	if err != nil {
		return nil, fmt.Errorf("list the CRDs: %w", err)
	}
	var out []*resource
	for _, f := range files {
		b, err := deploy.CRDs.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		var crd struct {
			Spec struct {
				Group string `json:"group"`
				Scope string `json:"scope"`
				Names struct {
					Kind       string   `json:"kind"`
					Plural     string   `json:"plural"`
					ShortNames []string `json:"shortNames"`
				} `json:"names"`
				Versions []struct {
					Name    string   `json:"name"`
					Columns []column `json:"additionalPrinterColumns"`
					Schema  struct {
						OpenAPI *schema `json:"openAPIV3Schema"`
					} `json:"schema"`
				} `json:"versions"`
			} `json:"spec"`
		}
		if err := yaml.Unmarshal(b, &crd); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		v := crd.Spec.Versions[0]
		out = append(out, &resource{
			kind: crd.Spec.Names.Kind, group: crd.Spec.Group, version: v.Name, plural: crd.Spec.Names.Plural,
			cluster: crd.Spec.Scope == "Cluster", status: true, short: crd.Spec.Names.ShortNames, columns: v.Columns, schema: v.Schema.OpenAPI,
		})
	}
	return out, nil
}

func (r *resource) apiVersion() string { return strings.TrimPrefix(r.group+"/"+r.version, "/") }

func (r *resource) qualified() string { return strings.TrimSuffix(r.plural+"."+r.group, ".") }

// problems are what a CRD's schema has against an object.
type problems struct{ unknown, invalid []string }

func (s *schema) check(path string, v any, p *problems) {
	if s == nil || v == nil {
		return
	}
	wrong := func(want string) {
		p.invalid = append(p.invalid, fmt.Sprintf("%s: Invalid value: %q: %s in body must be of type %s: %q", path, typeOf(v), path, want, typeOf(v)))
	}
	switch s.Type {
	case typeObject:
		o, ok := v.(object)
		if !ok {
			wrong(typeObject)
			return
		}
		s.checkObject(path, o, p)
	case "array":
		list, ok := v.([]any)
		if !ok {
			wrong("array")
			return
		}
		for i, item := range list {
			s.Items.check(fmt.Sprintf("%s[%d]", path, i), item, p)
		}
	case typeString, "boolean", "integer":
		if typeOf(v) != s.Type {
			wrong(s.Type)
			return
		}
	}
	if len(s.Enum) > 0 && !slices.ContainsFunc(s.Enum, func(e any) bool { return same(e, v) }) {
		var allowed []string
		for _, e := range s.Enum {
			allowed = append(allowed, fmt.Sprintf("%q", e))
		}
		p.invalid = append(p.invalid, fmt.Sprintf("%s: Unsupported value: %q: supported values: %s", path, v, strings.Join(allowed, ", ")))
	}
}

func (s *schema) checkObject(path string, o object, p *problems) {
	for _, name := range s.Required {
		if o[name] == nil {
			p.invalid = append(p.invalid, dotted(path, name)+": Required value")
		}
	}
	names := make([]string, 0, len(o))
	for name := range o {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if path == "" && (name == fieldMetadata || name == fieldAPIVersion || name == fieldKind) {
			continue
		}
		if sub, ok := s.Properties[name]; ok {
			sub.check(dotted(path, name), o[name], p)
		} else if len(s.Additional) == 0 && !s.Preserve {
			p.unknown = append(p.unknown, fmt.Sprintf("unknown field %q", dotted(path, name)))
		}
	}
}

func dotted(path, name string) string { return strings.TrimPrefix(path+"."+name, ".") }

func typeOf(v any) string {
	switch v := v.(type) {
	case string:
		return typeString
	case bool:
		return "boolean"
	case float64:
		if v == float64(int64(v)) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	}
	return typeObject
}

// table prints objects as kubectl shows them.
func (r *resource) table(items []object, rv string) object {
	columns := slices.Clone(r.columns)
	if columns == nil {
		columns = []column{{Name: "AGE", Type: "date", JSONPath: ".metadata.creationTimestamp"}}
	}
	columns = append([]column{{Name: "Name", Type: typeString, JSONPath: ".metadata.name"}}, columns...)
	var definitions []object
	for _, c := range columns {
		definitions = append(definitions, object{fieldName: c.Name, "type": c.Type, "priority": c.Priority})
	}
	rows := []object{}
	for _, o := range items {
		cells := make([]any, len(columns))
		for i, c := range columns {
			cells[i] = c.cell(o)
		}
		rows = append(rows, object{"cells": cells, "object": object{fieldKind: "PartialObjectMetadata", fieldAPIVersion: "meta.k8s.io/v1", fieldMetadata: o[fieldMetadata]}})
	}
	return object{fieldKind: "Table", fieldAPIVersion: "meta.k8s.io/v1", fieldMetadata: object{fieldVersion: rv}, "columnDefinitions": definitions, "rows": rows}
}

func (c column) cell(o object) any {
	p := jsonpath.New(c.Name).AllowMissingKeys(true)
	if p.Parse("{"+c.JSONPath+"}") != nil {
		return nil
	}
	found, err := p.FindResults(o)
	if err != nil || len(found) == 0 || len(found[0]) == 0 {
		return nil
	}
	v := found[0][0].Interface()
	if text, ok := v.(string); ok && c.Type == "date" {
		at, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return "<invalid>"
		}
		return duration.HumanDuration(time.Since(at))
	}
	if _, isList := v.([]any); isList {
		b, _ := json.Marshal(v)
		return string(b)
	}
	return v
}
