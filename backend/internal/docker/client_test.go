package docker

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestProxyURLs(t *testing.T) {
	tests := map[string]struct {
		labels map[string]string
		want   []string
	}{
		"none":              {map[string]string{"dashboard.group": "Media"}, []string{}},
		"caddy":             {map[string]string{"caddy": "app.example.com", "caddy.reverse_proxy": "{{upstreams 80}}"}, []string{"https://app.example.com"}},
		"caddy several":     {map[string]string{"caddy_0": "a.example.com, b.example.com", "caddy_1": "http://c.example.com"}, []string{"http://c.example.com", "https://a.example.com", "https://b.example.com"}},
		"caddy not a host":  {map[string]string{"caddy": "(snippet)", "caddy_1": ":80", "caddy_2": "*.example.com"}, []string{}},
		"traefik":           {map[string]string{"traefik.http.routers.app.rule": "Host(`app.example.com`) && PathPrefix(`/x`)"}, []string{"https://app.example.com"}},
		"traefik several":   {map[string]string{"traefik.http.routers.app.rule": "Host(`a.example.com`, `b.example.com`)"}, []string{"https://a.example.com", "https://b.example.com"}},
		"traefik no secret": {map[string]string{"traefik.http.middlewares.auth.basicauth.users": "admin:hash.example.com"}, []string{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := proxyURLs(tt.labels); !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFillRates(t *testing.T) {
	now := time.Now()
	prev := sample{cpu: 1000, systemCPU: 10_000, cpus: 4, rx: 500, tx: 100, at: now}
	after := func(d time.Duration, cpu, rx uint64) sample {
		return sample{cpu: cpu, systemCPU: 14_000, cpus: 4, rx: rx, tx: 400, at: now.Add(d)}
	}
	tests := map[string]struct {
		prev, cur sample
		cpu, rx   *float64
	}{
		"normal":                     {prev, after(3*time.Second, 1500, 3500), new(50.0), new(1000.0)},
		"idle is 0, not unknown":     {prev, after(3*time.Second, 1000, 500), new(0.0), new(0.0)},
		"first sample":               {sample{}, after(3*time.Second, 1500, 3500), nil, nil},
		"sample from before a pause": {prev, after(time.Hour, 1500, 3500), nil, nil},
		"restarted":                  {prev, after(3*time.Second, 10, 20), nil, nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var info ContainerInfo
			fillRates(&info, tt.prev, tt.cur)
			if !reflect.DeepEqual(info.CPUPercent, tt.cpu) || !reflect.DeepEqual(info.NetRxBytesS, tt.rx) {
				got, _ := json.Marshal(info)
				t.Errorf("got %s", got)
			}
		})
	}
}

func TestFillMemory(t *testing.T) {
	var s containerStatsJSON
	var info ContainerInfo
	s.fillMemory(&info)
	if info.MemUsedMB != nil || info.MemPercent != nil {
		t.Error("missing memory stats must stay unknown")
	}
	s.MemoryStats.Usage, s.MemoryStats.Limit = 300<<20, 1000<<20
	s.MemoryStats.Stats = map[string]uint64{"inactive_file": 100 << 20}
	s.fillMemory(&info)
	if *info.MemUsedMB != 200 || *info.MemPercent != 20 {
		t.Errorf("got %v MB, %v%%", *info.MemUsedMB, *info.MemPercent)
	}
}
