package flagdocs

import (
	"bytes"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRejectsAmbiguousCatalog(t *testing.T) {
	const base = `[{"id":"flag","group":"Test","description":"test","fallback":false,"runtime":true,"requires":[],"edition":"community","integrity":{"class":"free"}}]`
	fs := fstest.MapFS{"config/gateway.yaml": &fstest.MapFile{Data: []byte("features:\n  flag: false\n")}}
	if _, err := Read(fs, []byte(base)); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{
		[]byte(strings.Replace(base, `"class":"free"`, `"class":"free","CLASS":"different"`, 1)),
		[]byte(strings.Replace(base, `"class":"free"`, `"risk":"original","RISK":"other"`, 1)),
		[]byte(strings.Replace(base, `"class":"free"`, `"class":"free","class":"other"`, 1)),
		bytes.Replace([]byte(base), []byte(`"test"`), []byte{'"', 0xff, '"'}, 1),
	} {
		if _, err := Read(fs, data); err == nil {
			t.Fatal("accepted an invalid catalog")
		}
	}
}
