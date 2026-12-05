package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image/png"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Branding customizes the console presentation only. It never changes
// authorization, routing or any data-plane behavior.
type Branding struct {
	ProductName string `yaml:"product_name" json:"product_name"`
	AccentColor string `yaml:"accent_color" json:"accent_color,omitempty"`
	LogoDataURI string `yaml:"logo_data_uri" json:"logo_data_uri,omitempty"`
	SupportURL  string `yaml:"support_url" json:"support_url,omitempty"`
	Source      string `yaml:"-" json:"source,omitempty"`
}

const (
	brandingLogoPrefix   = "data:image/png;base64,"
	BrandingLogoMaxBytes = 48 << 10
	brandingLogoMaxSide  = 256
	// brandingInk is the dark text drawn on accent surfaces (primary buttons,
	// brand mark); the accent must keep WCAG AA contrast against it.
	brandingInk = "#101529"
)

var brandingColor = lazyregexp.New(`^#[0-9a-fA-F]{6}$`)

func (b Branding) IsZero() bool {
	return b.ProductName == "" && b.AccentColor == "" && b.LogoDataURI == "" && b.SupportURL == ""
}

func (b Branding) Validate() error {
	if b.IsZero() {
		return nil
	}
	name := strings.TrimSpace(b.ProductName)
	if name != b.ProductName || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 48 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("branding product_name must be 1-48 characters without surrounding spaces or control characters")
	}
	if b.AccentColor != "" {
		if !brandingColor.MatchString(b.AccentColor) {
			return errors.New("branding accent_color must be #RRGGBB")
		}
		if BrandingContrast(b.AccentColor, brandingInk) < 4.5 {
			return errors.New("branding accent_color must keep 4.5:1 contrast with dark console text; choose a lighter color")
		}
	}
	if b.LogoDataURI != "" {
		if _, err := DecodeBrandingLogo(b.LogoDataURI); err != nil {
			return err
		}
	}
	if b.SupportURL != "" {
		u, err := url.Parse(b.SupportURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(b.SupportURL) > 512 || strings.ContainsAny(b.SupportURL, " \r\n\t\\") {
			return errors.New("branding support_url must be an absolute https URL without credentials")
		}
	}
	return nil
}

// DecodeBrandingLogo accepts only a small PNG data URI. PNG is decoded to its
// header so SVG (script-capable) or mislabeled content is rejected.
func DecodeBrandingLogo(uri string) ([]byte, error) {
	invalid := errors.New("branding logo_data_uri must be a PNG data URI up to 48 KiB and 256x256 pixels")
	if !strings.HasPrefix(uri, brandingLogoPrefix) || len(uri) > len(brandingLogoPrefix)+base64.StdEncoding.EncodedLen(BrandingLogoMaxBytes) {
		return nil, invalid
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(uri, brandingLogoPrefix))
	if err != nil || len(raw) == 0 || len(raw) > BrandingLogoMaxBytes {
		return nil, invalid
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > brandingLogoMaxSide || cfg.Height > brandingLogoMaxSide {
		return nil, invalid
	}
	return raw, nil
}

// BrandingContrast is the WCAG 2 contrast ratio between two #RRGGBB colors.
func BrandingContrast(a, b string) float64 {
	la, lb := brandingLuminance(a), brandingLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func brandingLuminance(hex string) float64 {
	channel := func(i int) float64 {
		v, _ := strconv.ParseUint(hex[i:i+2], 16, 8)
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(1) + 0.7152*channel(3) + 0.0722*channel(5)
}

func (c *Config) validateBranding() error {
	if err := c.Branding.Validate(); err != nil {
		return err
	}
	if c.Features["console_branding"] && !c.Features["ui"] {
		return errors.New("console_branding requires ui")
	}
	if c.Features["branding_management"] && !c.Features["console_branding"] {
		return errors.New("branding_management requires console_branding")
	}
	return nil
}
