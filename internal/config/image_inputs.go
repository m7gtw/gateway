package config

import (
	"errors"
	"strings"
	"time"
)

// ImageInputsConfig bounds the server-side download of image URLs
// for targets that need the image's bytes (features.image_url_download).
// Every field is optional and read on each request, so a change applies
// without a restart.
type ImageInputsConfig struct {
	Download ImageDownloadConfig `yaml:"download,omitempty" json:"download,omitempty"`
	// ReferencePrefixes are the gs:// and s3:// prefixes (gs://bucket/ or
	// gs://bucket/path/) a caller may name as an image the provider reads
	// with the gateway's own credentials. Empty: none.
	ReferencePrefixes []string `yaml:"reference_prefixes,omitempty" json:"reference_prefixes,omitempty"`
}

type ImageDownloadConfig struct {
	// MaxBytes caps one image (1024..20971520; default 5 MiB).
	MaxBytes int `yaml:"max_bytes,omitempty" json:"max_bytes,omitempty"`
	// Timeout bounds one image's download, redirects included (1s..60s;
	// default 10s).
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// MaxRedirects is how many redirects one download follows (0..5;
	// default 3). Every hop is checked again.
	MaxRedirects *int `yaml:"max_redirects,omitempty" json:"max_redirects,omitempty"`
	// MaxImages is how many image URLs one request may have downloaded
	// (1..32; default 8); a request with more is refused.
	MaxImages int `yaml:"max_images,omitempty" json:"max_images,omitempty"`
}

const (
	defaultImageDownloadBytes = 5 << 20
	maxImageDownloadBytes     = 20 << 20
)

func (d ImageDownloadConfig) EffectiveMaxBytes() int {
	if d.MaxBytes == 0 {
		return defaultImageDownloadBytes
	}
	return d.MaxBytes
}

func (d ImageDownloadConfig) TimeoutDuration() time.Duration {
	t, _ := boundedDuration(d.Timeout, 10*time.Second, time.Second, time.Minute)
	return t
}

func (d ImageDownloadConfig) EffectiveMaxRedirects() int {
	if d.MaxRedirects == nil {
		return 3
	}
	return *d.MaxRedirects
}

func (d ImageDownloadConfig) EffectiveMaxImages() int {
	if d.MaxImages == 0 {
		return 8
	}
	return d.MaxImages
}

// ValidateImageInputs checks the bounds, even with the flags off, and the
// flag dependencies.
func (c *Config) ValidateImageInputs() error {
	d := c.ImageInputs.Download
	if d.MaxBytes != 0 && (d.MaxBytes < 1024 || d.MaxBytes > maxImageDownloadBytes) {
		return errors.New("image_inputs.download.max_bytes must be from 1024 to 20971520")
	}
	if _, ok := boundedDuration(d.Timeout, 10*time.Second, time.Second, time.Minute); !ok {
		return errors.New("image_inputs.download.timeout must be a duration from 1s to 60s")
	}
	if d.MaxRedirects != nil && (*d.MaxRedirects < 0 || *d.MaxRedirects > 5) {
		return errors.New("image_inputs.download.max_redirects must be from 0 to 5")
	}
	if d.MaxImages != 0 && (d.MaxImages < 1 || d.MaxImages > 32) {
		return errors.New("image_inputs.download.max_images must be from 1 to 32")
	}
	if len(c.ImageInputs.ReferencePrefixes) > 64 {
		return errors.New("image_inputs.reference_prefixes accepts at most 64 prefixes")
	}
	for _, p := range c.ImageInputs.ReferencePrefixes {
		rest, ok := strings.CutPrefix(p, "gs://")
		if !ok {
			rest, ok = strings.CutPrefix(p, "s3://")
		}
		bucket, _, slash := strings.Cut(rest, "/")
		if !ok || bucket == "" || !slash || !strings.HasSuffix(p, "/") || strings.ContainsAny(p, " ?#*") {
			return errors.New("image_inputs.reference_prefixes entries must be gs://bucket/ or s3://bucket/ prefixes ending in /")
		}
	}
	if c.Features["image_url_download"] && !c.Features["image_input_translation"] {
		return errors.New("image_url_download requires image_input_translation")
	}
	return nil
}
