// Package join encodes and decodes join links: everything a machine needs
// to become a member of a control plane, in one URL that also fits a QR
// code. uncontained://join?server=URL&token=TOKEN&name=MACHINE[&ca=BASE64-PEM]
package join

import (
	"encoding/base64"
	"errors"
	"net/url"
)

type Link struct {
	Server string
	Token  string
	Name   string
	// CA is the PEM bundle to trust; empty means the system roots (a
	// control plane behind a public TLS endpoint).
	CA []byte
}

func (l Link) String() string {
	q := url.Values{}
	q.Set("server", l.Server)
	q.Set("token", l.Token)
	if l.Name != "" {
		q.Set("name", l.Name)
	}
	if len(l.CA) > 0 {
		q.Set("ca", base64.RawURLEncoding.EncodeToString(l.CA))
	}
	return "uncontained://join?" + q.Encode()
}

func Parse(s string) (Link, error) {
	u, err := url.Parse(s)
	if err != nil {
		return Link{}, err
	}
	if u.Scheme != "uncontained" || (u.Host != "join" && u.Opaque != "join") {
		return Link{}, errors.New("not an uncontained://join link")
	}
	q := u.Query()
	l := Link{Server: q.Get("server"), Token: q.Get("token"), Name: q.Get("name")}
	if l.Server == "" || l.Token == "" {
		return Link{}, errors.New("join link needs server and token")
	}
	if ca := q.Get("ca"); ca != "" {
		if l.CA, err = base64.RawURLEncoding.DecodeString(ca); err != nil {
			return Link{}, err
		}
	}
	return l, nil
}
