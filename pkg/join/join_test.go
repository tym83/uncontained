package join

import "testing"

func TestRoundTrip(t *testing.T) {
	in := Link{Server: "https://cp.example.com:6443", Token: "abc.def", Name: "pixel", CA: []byte("-----BEGIN CERTIFICATE-----\nx\n")}
	out, err := Parse(in.String())
	if err != nil {
		t.Fatal(err)
	}
	if out.Server != in.Server || out.Token != in.Token || out.Name != in.Name || string(out.CA) != string(in.CA) {
		t.Fatalf("got %+v", out)
	}
	if _, err := Parse("https://example.com"); err == nil {
		t.Fatal("expected an error for a non-join link")
	}
}
