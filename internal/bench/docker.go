package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Latency alone hides cost: a gateway can match another's p50 by burning
// four times the CPU. When a target names its container, the run reads the
// container's cumulative CPU and samples its memory from the Docker API.

type dockerStats struct {
	CPU struct {
		Usage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	Memory struct {
		Usage uint64            `json:"usage"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

type dockerClient struct{ http *http.Client }

// newDockerClient talks to DOCKER_HOST (unix:// only), else the first
// socket that exists: Linux default, OrbStack, Docker Desktop on macOS.
func newDockerClient() *dockerClient {
	socket := "/var/run/docker.sock"
	if host := os.Getenv("DOCKER_HOST"); strings.HasPrefix(host, "unix://") {
		socket = strings.TrimPrefix(host, "unix://")
	} else if home, err := os.UserHomeDir(); err == nil {
		for _, candidate := range []string{socket, home + "/.orbstack/run/docker.sock", home + "/.docker/run/docker.sock"} {
			if _, err := os.Stat(candidate); err == nil { // #nosec G703 -- benchmark tool probing known docker CLI paths
				socket = candidate
				break
			}
		}
	}
	return &dockerClient{http: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

func (d *dockerClient) stats(ctx context.Context, container string) (dockerStats, error) {
	var s dockerStats
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+url.PathEscape(container)+"/stats?stream=false&one-shot=true", nil)
	if err != nil {
		return s, err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("docker stats %s: status %d", container, resp.StatusCode)
	}
	return s, json.NewDecoder(resp.Body).Decode(&s)
}

// workingSet matches `docker stats`: usage minus reclaimable file cache.
func (s dockerStats) workingSet() uint64 {
	cache := s.Memory.Stats["inactive_file"]
	if cache > s.Memory.Usage {
		return s.Memory.Usage
	}
	return s.Memory.Usage - cache
}

// meter accumulates CPU over the measured rounds and the peak working set
// seen while they ran; warmup is excluded.
type meter struct {
	docker    *dockerClient
	container string
	cpu       time.Duration
	peak      uint64
	err       error
}

func (m *meter) measure(ctx context.Context, run func()) {
	if m == nil {
		run()
		return
	}
	before, err := m.docker.stats(ctx, m.container)
	if err != nil {
		m.err = err
		run()
		return
	}
	m.peak = max(m.peak, before.workingSet())
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if s, err := m.docker.stats(ctx, m.container); err == nil {
					m.peak = max(m.peak, s.workingSet())
				}
			}
		}
	}()
	run()
	close(done)
	wg.Wait()
	after, err := m.docker.stats(ctx, m.container)
	if err != nil {
		m.err = err
		return
	}
	m.peak = max(m.peak, after.workingSet())
	m.cpu += time.Duration(after.CPU.Usage.Total - before.CPU.Usage.Total) // #nosec G115 -- CPU time delta of one benchmark run, far below int64
}
