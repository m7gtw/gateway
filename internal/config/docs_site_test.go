package config

import "testing"

// The published address is where documentation links go; an
// operator build in dir is served at /docs/; neither means no links.
func TestDocsSiteAddressAndBase(t *testing.T) {
	for _, ok := range []string{"", "https://docs.example.com/", "http://localhost:4321/docs/", "https://example.com/gateway/docs/", "https://docs.example.com:8443/", "http://[::1]:4321/", "https://docs-1.example.com/"} {
		if err := (DocsSite{URL: ok}).Validate(); err != nil {
			t.Fatal(ok, err)
		}
	}
	for _, bad := range []string{"docs.example.com/", "https://docs.example.com", "ftp://docs.example.com/", "https:///", "https://u:p@docs.example.com/", "https://docs.example.com/?a=1", "https://docs.example.com/#top", "https://docs.example.com/?", "https://docs.example.com/#", "https://docs.example.com/a/?#", "https://docs.example.com/a b/", "https://docs.example.com\\/", "https://docs.example.com:99999/", "https://docs.example.com:0/", "https://a<b/", "https://a%25b/", "https://%8F.example/", "https://[::ffff:1.2.3.4]/", "https://[zz]/", "javascript:alert(1)//"} {
		if err := (DocsSite{URL: bad}).Validate(); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if err := (DocsSite{Dir: "a\nb"}).Validate(); err == nil {
		t.Fatal("accepted a directory with a newline")
	}
	for _, c := range []struct {
		site DocsSite
		want string
	}{
		{DocsSite{}, ""},
		{DocsSite{Dir: "/srv/docs"}, "/docs/"},
		{DocsSite{URL: "https://docs.example.com/"}, "https://docs.example.com/"},
		{DocsSite{URL: "https://docs.example.com/", Dir: "/srv/docs"}, "https://docs.example.com/"},
	} {
		if got := c.site.Base(); got != c.want {
			t.Fatal(c.site, got)
		}
	}
	c, err := decodeConfig([]byte("docs_site: {url: \"https://docs.example.com/\"}\n"), true)
	if err != nil || c.DocsSite.URL != "https://docs.example.com/" {
		t.Fatal("YAML docs_site.url", err)
	}
}
