package docker

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/tuurk/dashboard/internal/roundutil"
)

type ContainerInfo struct {
	Name    string `json:"name"`
	Image   string `json:"image"`
	Status  string `json:"status"`
	Uptime  string `json:"uptime"`
	Running bool   `json:"running"`
	Group   string `json:"group"`
	URL     string `json:"url"`

	// null when unknown, so the dashboard doesn't show it as 0
	CPUPercent  *float64 `json:"cpu_percent"`
	MemUsedMB   *float64 `json:"mem_used_mb"`
	MemLimitMB  *float64 `json:"mem_limit_mb"`
	MemPercent  *float64 `json:"mem_percent"`
	NetRxBytesS *float64 `json:"net_rx_bytes_s"`
	NetTxBytesS *float64 `json:"net_tx_bytes_s"`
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

// sample holds a container's counters and the moment they were read. They are kept
// together, so a rate never pairs one reading's counters with another one's time.
type sample struct {
	cpu, systemCPU uint64
	cpus           int
	rx, tx         uint64
	at             time.Time
}

// Nothing is polled while no browser is connected. An older sample would give the
// average over that whole pause instead of the current use.
const maxSampleAge = 15 * time.Second

type Client struct {
	cli  *client.Client
	mu   sync.Mutex
	prev map[string]sample // containerID -> last sample
}

func NewClient() (*Client, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &Client{cli: cli, prev: make(map[string]sample)}, nil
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

	// Forget containers that are gone so stale IDs don't accumulate.
	c.mu.Lock()
	maps.DeleteFunc(c.prev, func(id string, _ sample) bool {
		return !slices.ContainsFunc(ctrs, func(ctr container.Summary) bool { return ctr.ID == id })
	})
	c.mu.Unlock()

	return results, nil
}

func (c *Client) fillStats(ctx context.Context, info *ContainerInfo, id string) {
	// One-shot: Docker answers right away. With IncludePreviousSample it waits for a second
	// sample for every container, which with many containers took longer than the poll itself.
	resp, err := c.cli.ContainerStats(ctx, id, client.ContainerStatsOptions{})
	if err != nil {
		log.Printf("docker: stats unavailable for %s: %v", info.Name, err)
		return
	}
	defer resp.Body.Close()

	var s containerStatsJSON
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		log.Printf("docker: unreadable stats for %s: %v", info.Name, err)
		return
	}

	cur := s.sample(time.Now())
	c.mu.Lock()
	prev := c.prev[id]
	c.prev[id] = cur
	c.mu.Unlock()

	s.fillMemory(info)
	fillRates(info, prev, cur)
}

func (s *containerStatsJSON) sample(at time.Time) sample {
	cur := sample{cpu: s.CPUStats.CPUUsage.TotalUsage, systemCPU: s.CPUStats.SystemCPUUsage, cpus: max(s.CPUStats.OnlineCPUs, 1), at: at}
	for _, iface := range s.Networks {
		cur.rx += iface.RxBytes
		cur.tx += iface.TxBytes
	}
	return cur
}

func (s *containerStatsJSON) fillMemory(info *ContainerInfo) {
	// Subtract inactive file cache (correct for both cgroups v1 and v2)
	used := s.MemoryStats.Usage
	if v, ok := s.MemoryStats.Stats["inactive_file"]; ok && v < used {
		used -= v
	} else if v, ok := s.MemoryStats.Stats["cache"]; ok && v < used {
		used -= v
	}
	if s.MemoryStats.Limit == 0 {
		return // the container stopped in the meantime
	}
	info.MemUsedMB = new(roundutil.Round(float64(used)/1024/1024, 1))
	info.MemLimitMB = new(roundutil.Round(float64(s.MemoryStats.Limit)/1024/1024, 1))
	info.MemPercent = new(roundutil.Round(float64(used)/float64(s.MemoryStats.Limit)*100, 1))
}

// fillRates computes CPU and network use between two samples of the same container.
func fillRates(info *ContainerInfo, prev, cur sample) {
	elapsed := cur.at.Sub(prev.at)
	if elapsed <= 0 || elapsed > maxSampleAge {
		return
	}
	// Counters start again from 0 when a container restarts
	if cur.cpu >= prev.cpu && cur.systemCPU > prev.systemCPU {
		info.CPUPercent = new(roundutil.Round(float64(cur.cpu-prev.cpu)/float64(cur.systemCPU-prev.systemCPU)*float64(cur.cpus)*100, 1))
	}
	if cur.rx >= prev.rx && cur.tx >= prev.tx {
		info.NetRxBytesS = new(roundutil.Round(float64(cur.rx-prev.rx)/elapsed.Seconds(), 0))
		info.NetTxBytesS = new(roundutil.Round(float64(cur.tx-prev.tx)/elapsed.Seconds(), 0))
	}
}

// HostName returns the name of the machine Docker runs on, or "" when unknown.
func (c *Client) HostName(ctx context.Context) string {
	res, err := c.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		log.Printf("docker: host name unavailable: %v", err)
		return ""
	}
	return res.Info.Name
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
