package gateway

import (
	"os"

	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func brandingPNG(t *testing.T, side int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, side, side))); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestBrandingValidation(t *testing.T) {
	logo := brandingPNG(t, 32)
	ok := config.Branding{ProductName: "Acme AI", AccentColor: "#9ca8ff", LogoDataURI: logo, SupportURL: "https://help.example.com/ai"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	svg := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(`<svg onload="alert(1)"/>`))
	fake := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not a png"))
	for name, b := range map[string]config.Branding{
		"empty name":      {AccentColor: "#9ca8ff"},
		"padded name":     {ProductName: " Acme"},
		"control name":    {ProductName: "Acme\x07"},
		"long name":       {ProductName: strings.Repeat("a", 49)},
		"bad color":       {ProductName: "A", AccentColor: "blue"},
		"low contrast":    {ProductName: "A", AccentColor: "#1a1f3a"},
		"svg logo":        {ProductName: "A", LogoDataURI: svg},
		"fake png":        {ProductName: "A", LogoDataURI: fake},
		"huge logo":       {ProductName: "A", LogoDataURI: brandingPNG(t, 300)},
		"http support":    {ProductName: "A", SupportURL: "http://help.example.com"},
		"credential link": {ProductName: "A", SupportURL: "https://u:p@help.example.com"},
		"script link":     {ProductName: "A", SupportURL: "javascript:alert(1)"},
	} {
		if b.Validate() == nil {
			t.Fatal("accepted", name)
		}
	}
	if (config.Branding{}).Validate() != nil {
		t.Fatal("default branding must be valid")
	}
}

func TestBrandingManagementPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	// The pre-login probe answers the default presentation, not a 404.
	if got := adminGet(s, "/api/v1/admin/branding/public", ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"product_name":""`) {
		t.Fatal("public branding with flag off", got.Code, got.Body.String())
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["console_branding"] = true
		c.Branding = config.Branding{ProductName: "Declared AI"}
	}
	public := adminGet(s, "/api/v1/admin/branding/public", "")
	if public.Code != 200 || !strings.Contains(public.Body.String(), `"product_name":"Declared AI"`) || strings.Contains(public.Body.String(), "source") {
		t.Fatal(public.Code, public.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/branding", admin); got.Code != 404 {
		t.Fatal("management with flag off", got.Code)
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["branding_management"] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	var view struct {
		Version int64  `json:"version"`
		Source  string `json:"source"`
	}
	got := adminGet(s, "/api/v1/admin/branding", admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "yaml" {
		t.Fatal(got.Code, got.Body.String())
	}
	body := func(version int64, branding string) string {
		return `{"version":` + jsonInt(version) + `,"branding":` + branding + `}`
	}
	logo := brandingPNG(t, 64)
	for name, payload := range map[string]string{
		"alias":         `{"version":` + jsonInt(view.Version) + `,"Branding":{"product_name":"X"}}`,
		"null":          `{"version":null,"branding":{"product_name":"X"}}`,
		"unknown field": body(view.Version, `{"product_name":"X","theme":"dark"}`),
		"low contrast":  body(view.Version, `{"product_name":"X","accent_color":"#000000"}`),
		"empty":         body(view.Version, `{}`),
	} {
		if got := adminProviderRequest(s, "PUT", "/api/v1/admin/branding", admin, csrf, payload); got.Code != 400 && got.Code != 422 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/branding", admin, "bad", body(view.Version, `{"product_name":"X"}`)); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	put := adminProviderRequest(s, "PUT", "/api/v1/admin/branding", admin, csrf, body(view.Version, `{"product_name":"Acme AI","accent_color":"#9ca8ff","logo_data_uri":"`+logo+`","support_url":"https://help.example.com"}`))
	if put.Code != 200 || !strings.Contains(put.Body.String(), `"source":"console"`) {
		t.Fatal(put.Code, put.Body.String())
	}
	if stale := adminProviderRequest(s, "PUT", "/api/v1/admin/branding", admin, csrf, body(view.Version, `{"product_name":"Old"}`)); stale.Code != 409 {
		t.Fatal("stale version", stale.Code)
	}
	public = adminGet(s, "/api/v1/admin/branding/public", "")
	if !strings.Contains(public.Body.String(), `"product_name":"Acme AI"`) || !strings.Contains(public.Body.String(), logo) {
		t.Fatal("override not applied", public.Body.String())
	}
	// A second process reading the same database sees the override.
	if err := s.RefreshControl(ctx); err != nil || s.config.Load().Branding.ProductName != "Acme AI" {
		t.Fatal("snapshot", err, s.config.Load().Branding.ProductName)
	}
	json.Unmarshal(put.Body.Bytes(), &view)
	del := adminProviderRequest(s, "DELETE", "/api/v1/admin/branding", admin, csrf, `{"version":`+jsonInt(view.Version)+`}`)
	if del.Code != 200 || !strings.Contains(del.Body.String(), `"product_name":"Declared AI"`) || !strings.Contains(del.Body.String(), `"source":"yaml"`) {
		t.Fatal(del.Code, del.Body.String())
	}
	json.Unmarshal(del.Body.Bytes(), &view)
	if again := adminProviderRequest(s, "DELETE", "/api/v1/admin/branding", admin, csrf, `{"version":`+jsonInt(view.Version)+`}`); again.Code != 404 {
		t.Fatal("revert without override", again.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["audit_explorer"] = true })
	// Audit rows carry the database clock; read them directly so clock skew
	// between the database and this process cannot hide them.
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var actions int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='branding' AND action IN ('branding.set','branding.revert')`).Scan(&actions); err != nil || actions != 2 {
		t.Fatal("audit", actions, err)
	}
	for role, want := range map[string]bool{"admin": true, "viewer": false, "operator": false, "team_admin": false} {
		if consolePermissions(role)["branding:manage"] != want {
			t.Fatal(role)
		}
	}
}

func jsonInt(v int64) string { b, _ := json.Marshal(v); return string(b) }

func TestEntityPresentationRUneBoundsRemainContextual(t *testing.T) {
	for _, n := range []int{48, 49} {
		if ((config.Branding{ProductName: strings.Repeat("😀", n)}).Validate() == nil) != (n == 48) {
			t.Fatal("branding rune bound", n)
		}
	}
	for _, n := range []int{80, 81} {
		if config.ValidOrganizationName(strings.Repeat("😀", n)) != (n == 80) {
			t.Fatal("organization rune bound", n)
		}
	}
}
