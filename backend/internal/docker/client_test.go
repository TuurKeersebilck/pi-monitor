package docker

import (
	"slices"
	"testing"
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
