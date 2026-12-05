package config

import "testing"

func TestApplicationDestinationBoundsAndLatentValidation(t *testing.T) {
	base := LogDestination{ID: "ops", Type: "http", Endpoint: "https://collector.invalid"}
	if base.Flush() != 10 || base.Batch() != 500 {
		t.Fatal("defaults")
	}
	for _, p := range [][2]int{{0, 0}, {1, 1}, {300, 5000}} {
		d := base
		d.FlushSeconds = p[0]
		d.MaxBatch = p[1]
		c := Config{LogDestinations: []LogDestination{d}}
		if c.ValidateLogDestinations() != nil {
			t.Fatal("valid boundary")
		}
	}
	for _, p := range [][2]int{{-1, 1}, {301, 1}, {1, -1}, {1, 5001}} {
		d := base
		d.FlushSeconds = p[0]
		d.MaxBatch = p[1]
		c := Config{LogDestinations: []LogDestination{d}}
		if c.ValidateLogDestinations() == nil {
			t.Fatal("invalid latent boundary")
		}
	}
}
