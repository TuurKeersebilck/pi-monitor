package docker

import (
	"context"
	"encoding/json"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"github.com/tuurk/dashboard/internal/roundutil"
)

type ContainerInfo struct {
	Name        string  `json:"name"`
	Image       string  `json:"image"`
	Status      string  `json:"status"`
	Uptime      string  `json:"uptime"`
	Running     bool    `json:"running"`
	Group       string  `json:"group"`
	URL         string  `json:"url"`
	CPUPercent  float64 `json:"cpu_percent"`
	MemUsedMB   float64 `json:"mem_used_mb"`
	MemLimitMB  float64 `json:"mem_limit_mb"`
	MemPercent  float64 `json:"mem_percent"`
	NetRxBytesS float64 `json:"net_rx_bytes_s"`
	NetTxBytesS float64 `json:"net_tx_bytes_s"`
}

// containerStatsJSON holds only the fields we need from Docker's stats API response.
type containerStatsJSON struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

// netSample bundles a container's network byte counters with the moment
// they were captured, so a rate calculation always pairs bytes and time
// from the same snapshot -- see ListContainers for why that matters.
type netSample struct {
	rx, tx uint64
	at     time.Time
}

type Client struct {
	cli     *client.Client
	mu      sync.Mutex
	prevNet map[string]netSample // containerID -> last snapshot
}

func NewClient() (*Client, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &Client{cli: cli, prevNet: make(map[string]netSample)}, nil
}

// ContainerSummary describes a container without live stats, which are expensive to collect.
type ContainerSummary struct {
	Name          string   `json:"name"`
	Image         string   `json:"image"`
	State         string   `json:"state"`
	Status        string   `json:"status"`
	Group         string   `json:"group"`
	URL           string   `json:"url"`
	Ports         []Port   `json:"ports"`
	SuggestedURLs []string `json:"suggested_urls"`
}

type Port struct {
	Container uint16 `json:"container"`
	Host      uint16 `json:"host,omitempty"`
	Protocol  string `json:"protocol"`
}

// Summaries lists all containers, including stopped ones, sorted by name.
func (c *Client) Summaries(ctx context.Context) ([]ContainerSummary, error) {
	list, err := c.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	ctrs := list.Items

	out := make([]ContainerSummary, 0, len(ctrs))
	for _, ctr := range ctrs {
		sum := ContainerSummary{
			Name:          containerName(ctr.Names),
			Image:         ctr.Image,
			State:         string(ctr.State),
			Status:        ctr.Status,
			Group:         ctr.Labels["dashboard.group"],
			URL:           ctr.Labels["dashboard.url"],
			Ports:         []Port{},
			SuggestedURLs: proxyURLs(ctr.Labels),
		}
		for _, p := range ctr.Ports {
			port := Port{Container: p.PrivatePort, Host: p.PublicPort, Protocol: p.Type}
			if p.IP.IsLoopback() {
				port.Host = 0 // only reachable from the host itself, so no use for a link
			}
			// Docker reports IPv4 and IPv6 bindings of the same port separately.
			if !slices.Contains(sum.Ports, port) {
				sum.Ports = append(sum.Ports, port)
			}
		}
		out = append(out, sum)
	}
	slices.SortFunc(out, func(a, b ContainerSummary) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

var (
	caddyLabel   = regexp.MustCompile(`^caddy(_\d+)?$`)
	traefikLabel = regexp.MustCompile(`^traefik\.http\.routers\..+\.rule$`)
	traefikHost  = regexp.MustCompile("Host\\(([^)]*)\\)")
	hostname     = regexp.MustCompile(`^(https?://)?[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)+(:\d+)?$`)
)

// proxyURLs guesses public URLs from the labels of caddy-docker-proxy and Traefik.
func proxyURLs(labels map[string]string) []string {
	urls := []string{}
	add := func(host string) {
		if !hostname.MatchString(host) {
			return
		}
		if !strings.Contains(host, "://") {
			host = "https://" + host
		}
		if !slices.Contains(urls, host) {
			urls = append(urls, host)
		}
	}

	for key, value := range labels {
		switch {
		case caddyLabel.MatchString(key):
			for _, host := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' }) {
				add(host)
			}
		case traefikLabel.MatchString(key):
			for _, match := range traefikHost.FindAllStringSubmatch(value, -1) {
				for _, host := range strings.Split(match[1], ",") {
					add(strings.Trim(host, " `\"'"))
				}
			}
		}
	}
	slices.Sort(urls)
	return urls
}

func containerName(names []string) string {
	if len(names) == 0 {
		return "unknown"
	}
	return strings.TrimPrefix(names[0], "/")
}

const maxStatsWorkers = 8

func (c *Client) ListContainers(ctx context.Context) ([]ContainerInfo, error) {
	list, err := c.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	ctrs := list.Items

	results := make([]ContainerInfo, len(ctrs))
	sem := make(chan struct{}, maxStatsWorkers)
	var wg sync.WaitGroup

	for i, ctr := range ctrs {
		wg.Add(1)
		i, ctr := i, ctr
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			info := ContainerInfo{
				Name:    containerName(ctr.Names),
				Image:   ctr.Image,
				Status:  ctr.Status,
				Uptime:  parseUptime(ctr.Status),
				Running: ctr.State == "running",
				Group:   ctr.Labels["dashboard.group"],
				URL:     ctr.Labels["dashboard.url"],
			}

			if ctr.State == "running" {
				c.fillStats(ctx, &info, ctr.ID)
			}

			results[i] = info
		}()
	}

	wg.Wait()

	// Rebuild prevNet with only containers still present so stale IDs don't accumulate.
	c.mu.Lock()
	newPrevNet := make(map[string]netSample, len(ctrs))
	for _, ctr := range ctrs {
		if v, ok := c.prevNet[ctr.ID]; ok {
			newPrevNet[ctr.ID] = v
		}
	}
	c.prevNet = newPrevNet
	c.mu.Unlock()

	return results, nil
}

func (c *Client) fillStats(ctx context.Context, info *ContainerInfo, id string) {
	// Without the previous sample Docker leaves precpu_stats empty and every CPU percentage is wrong.
	resp, err := c.cli.ContainerStats(ctx, id, client.ContainerStatsOptions{IncludePreviousSample: true})
	if err != nil {
		log.Printf("docker: stats unavailable for %s: %v", info.Name, err)
		return
	}
	defer resp.Body.Close()

	var s containerStatsJSON
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return
	}

	// CPU — Docker provides both current and previous snapshot in a single non-streaming call
	cpuDelta := float64(s.CPUStats.CPUUsage.TotalUsage - s.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(s.CPUStats.SystemCPUUsage - s.PreCPUStats.SystemCPUUsage)
	numCPUs := s.CPUStats.OnlineCPUs
	if numCPUs == 0 {
		numCPUs = 1
	}
	if sysDelta > 0 {
		info.CPUPercent = roundutil.Round(cpuDelta/sysDelta*float64(numCPUs)*100, 1)
	}

	// Memory — subtract inactive file cache (correct for both cgroups v1 and v2)
	memUsed := s.MemoryStats.Usage
	if v, ok := s.MemoryStats.Stats["inactive_file"]; ok && v < memUsed {
		memUsed -= v
	} else if v, ok := s.MemoryStats.Stats["cache"]; ok && v < memUsed {
		memUsed -= v
	}
	info.MemUsedMB = roundutil.Round(float64(memUsed)/1024/1024, 1)
	info.MemLimitMB = roundutil.Round(float64(s.MemoryStats.Limit)/1024/1024, 1)
	if s.MemoryStats.Limit > 0 {
		info.MemPercent = roundutil.Round(float64(memUsed)/float64(s.MemoryStats.Limit)*100, 1)
	}

	// Network — sum across all interfaces, compute bytes/sec from this
	// container's own previous snapshot. Bytes and timestamp are captured
	// and stored together (not a shared batch-level timestamp), so an
	// overlapping ListContainers call for a different container -- or even
	// this same one -- can never pair one snapshot's bytes with another
	// snapshot's time.
	var totalRx, totalTx uint64
	for _, iface := range s.Networks {
		totalRx += iface.RxBytes
		totalTx += iface.TxBytes
	}
	now := time.Now()

	c.mu.Lock()
	prev, hasPrev := c.prevNet[id]
	c.prevNet[id] = netSample{rx: totalRx, tx: totalTx, at: now}
	c.mu.Unlock()

	if hasPrev {
		if elapsed := now.Sub(prev.at).Seconds(); elapsed > 0 {
			info.NetRxBytesS = roundutil.Round(float64(totalRx-prev.rx)/elapsed, 0)
			info.NetTxBytesS = roundutil.Round(float64(totalTx-prev.tx)/elapsed, 0)
		}
	}
}

func (c *Client) Close() {
	c.cli.Close()
}

func parseUptime(status string) string {
	if strings.HasPrefix(status, "Up ") {
		return strings.TrimPrefix(status, "Up ")
	}
	return "stopped"
}

