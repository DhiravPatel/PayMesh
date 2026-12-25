package adaptersdk

import (
	"strings"
	"testing"
)

// docs_url is rendered as a link in the dashboard: a plugin manifest may only name an https URL.
func TestManifestDocsURL(t *testing.T) {
	base := "code: acme\ndisplay_name: Acme\nversion: 1.0.0\ncontract: \"" + ContractVersion + "\"\nmaturity: experimental\negress_hosts: {}\n"
	for docs, ok := range map[string]bool{
		"":                                  true,
		"https://docs.acme.example/api":     true,
		"http://docs.acme.example/":         false,
		"javascript:alert(document.cookie)": false,
		"JavaScript:alert(1)":               false,
		"data:text/html,<script>":           false,
		"//docs.acme.example/":              false,
		"https://user:pw@docs.acme.example": false,
		"https:/docs":                       false,
		"https://":                          false,
		"https://docs.acme.example/%zz":     false,
	} {
		y := base
		if docs != "" {
			y += "docs_url: '" + docs + "'\n"
		}
		_, err := ParseManifest([]byte(y))
		if (err == nil) != ok {
			t.Errorf("docs_url %q: err %v, want ok %v", docs, err, ok)
		} else if err != nil && !strings.Contains(err.Error(), "docs_url") {
			t.Errorf("docs_url %q: error %v does not name docs_url", docs, err)
		}
	}
}
