// Package labcp is the control plane of the browser lab: an API server that
// keeps its objects in memory and serves the part of the Kubernetes API that
// the uncontained controller, the agents and internal/webctl use. The lab
// runs the real controller and the real agents on it. The schemas and the
// printed columns come from the CRDs in deploy/crds.
//
// It simulates kube-apiserver, etcd and the garbage collector. It is not
// used outside the lab and its tests.
package labcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/uuid"
)

type object = map[string]any

// Fields that the server reads or sets.
const (
	fieldKind       = "kind"
	fieldAPIVersion = "apiVersion"
	fieldMetadata   = "metadata"
	fieldName       = "name"
	fieldVersion    = "resourceVersion"
	fieldStatus     = "status"
)

// Kinds of events.
const (
	added    = "ADDED"
	modified = "MODIFIED"
	deleted  = "DELETED"
)

type event struct {
	kind   string // added, modified or deleted
	key    key
	object []byte
	rv     int64
	labels labels.Set
	// before are the labels that the object had, so that a watch with a
	// selector sees an object leave.
	before labels.Set
}

type key struct{ plural, namespace, name string }

// store keeps objects as JSON, so that nobody shares memory with it.
type store struct {
	mu       sync.Mutex
	objects  map[key][]byte
	events   []event
	rv       int64
	watchers map[chan struct{}]struct{}
}

func newStore() *store {
	return &store{objects: map[key][]byte{}, watchers: map[chan struct{}]struct{}{}}
}

func decode(b []byte) object {
	var o object
	_ = json.Unmarshal(b, &o)
	return o
}

func meta(o object) object {
	m, ok := o[fieldMetadata].(object)
	if !ok {
		m = object{}
		o[fieldMetadata] = m
	}
	return m
}

func labelsOf(o object) labels.Set {
	set := labels.Set{}
	l, _ := meta(o)["labels"].(object)
	for k, v := range l {
		set[k] = fmt.Sprint(v)
	}
	return set
}

func (s *store) get(k key) object {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.objects[k]; ok {
		return decode(b)
	}
	return nil
}

// list returns the objects of a type, and the version they are of.
func (s *store) list(plural, namespace string, sel labels.Selector) ([]object, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := slices.SortedFunc(maps.Keys(s.objects), func(a, b key) int {
		return strings.Compare(a.namespace+"/"+a.name, b.namespace+"/"+b.name)
	})
	out := []object{}
	for _, k := range keys {
		if k.plural != plural || (namespace != "" && k.namespace != namespace) {
			continue
		}
		if o := decode(s.objects[k]); sel.Matches(labelsOf(o)) {
			out = append(out, o)
		}
	}
	return out, s.rv
}

type conflict struct{ message string }

func (c conflict) Error() string { return c.message }

// update changes an object, or creates it when there is none. fn gets a copy
// (nil when there is none) and returns the new object.
func (s *store) update(k key, fn func(old object) (object, error)) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var old, before object
	if b, ok := s.objects[k]; ok {
		old, before = decode(b), decode(b)
	}
	o, err := fn(old)
	if err != nil {
		return nil, err
	}
	m, kind, was := meta(o), added, labels.Set{}
	if before != nil {
		kind, was = modified, labelsOf(before)
		b := meta(before)
		m["uid"], m["creationTimestamp"], m["generation"] = b["uid"], b["creationTimestamp"], b["generation"]
		m[fieldVersion] = b[fieldVersion]
		if same(before, o) {
			return before, nil
		}
		if g, ok := b["generation"].(float64); ok && !same(before["spec"], o["spec"]) {
			m["generation"] = g + 1
		}
	} else {
		m["uid"], m["creationTimestamp"], m["generation"] = string(uuid.NewUUID()), time.Now().UTC().Format(time.RFC3339), 1
	}
	m[fieldName] = k.name
	if k.namespace != "" {
		m["namespace"] = k.namespace
	}
	return s.record(kind, k, o, was), nil
}

func same(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// record stores the object and tells the watchers; the lock is held.
func (s *store) record(kind string, k key, o object, before labels.Set) object {
	s.rv++
	meta(o)[fieldVersion] = strconv.FormatInt(s.rv, 10)
	b, _ := json.Marshal(o)
	if kind == deleted {
		delete(s.objects, k)
	} else {
		s.objects[k] = b
	}
	s.events = append(s.events, event{kind, k, b, s.rv, labelsOf(o), before})
	if len(s.events) > 2000 {
		s.events = slices.Clone(s.events[len(s.events)-1000:])
	}
	for w := range s.watchers {
		select {
		case w <- struct{}{}:
		default:
		}
	}
	return decode(b)
}

// remove deletes an object and, as the garbage collector does, what it owns.
func (s *store) remove(k key) object {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removeLocked(k)
}

func (s *store) removeLocked(k key) object {
	b, ok := s.objects[k]
	if !ok {
		return nil
	}
	o := decode(b)
	uid := meta(o)["uid"]
	gone := s.record(deleted, k, o, labelsOf(o))
	for other, b := range maps.Clone(s.objects) {
		refs, _ := meta(decode(b))["ownerReferences"].([]any)
		for _, r := range refs {
			if ref, ok := r.(object); ok && ref["uid"] == uid {
				s.removeLocked(other)
			}
		}
	}
	return gone
}

// since returns the events after a version, and false when some of them are
// no longer known.
func (s *store) since(rv int64) ([]event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rv > s.rv || (len(s.events) > 0 && rv < s.events[0].rv-1) {
		return nil, false
	}
	i, _ := slices.BinarySearchFunc(s.events, rv+1, func(e event, v int64) int { return int(e.rv - v) })
	return slices.Clone(s.events[i:]), true
}

func (s *store) subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.watchers[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.watchers, ch)
		s.mu.Unlock()
	}
}
