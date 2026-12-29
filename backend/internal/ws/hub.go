package ws

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tuurk/dashboard/internal/config"
	"github.com/tuurk/dashboard/internal/docker"
	"github.com/tuurk/dashboard/internal/immich"
	"github.com/tuurk/dashboard/internal/pihole"
	"github.com/tuurk/dashboard/internal/system"
)

const (
	fastPollInterval      = 1 * time.Second  // system stats
	containerPollInterval = 3 * time.Second  // docker container stats (expensive: one Docker API call per container)
	slowPollInterval      = 30 * time.Second // pi-hole + immich (overview data)
)

type Payload struct {
	System     *system.Stats         `json:"system,omitempty"`
	Containers []docker.ContainerInfo `json:"containers,omitzero"` // omitzero: an empty list must still be sent
	Pihole     *pihole.Stats         `json:"pihole,omitempty"`
	Immich     *immich.Stats         `json:"immich,omitempty"`
	Config     *config.Config        `json:"config,omitempty"`
	Error      string                `json:"error,omitempty"`
}

type Hub struct {
	clients    map[*websocket.Conn]struct{}
	mu         sync.Mutex
	docker     *docker.Client
	pihole     *pihole.Client
	immich     *immich.Client
	cfgStore   *config.Store
	cancelPoll context.CancelFunc

	// Last container message sent, guarded by mu
	lastContainers   []byte
	lastContainersAt time.Time

	containerPollMu   sync.Mutex
	lastContainerPoll time.Time

	hostName func() string
}

func NewHub(dockerClient *docker.Client, piholeClient *pihole.Client, immichClient *immich.Client, cfgStore *config.Store) *Hub {
	return &Hub{
		clients:  make(map[*websocket.Conn]struct{}),
		docker:   dockerClient,
		pihole:   piholeClient,
		immich:   immichClient,
		cfgStore: cfgStore,
		hostName: sync.OnceValue(func() string {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return dockerClient.HostName(ctx)
		}),
	}
}

func (h *Hub) AddClient(conn *websocket.Conn) {
	h.mu.Lock()
	h.clients[conn] = struct{}{}
	wasEmpty := len(h.clients) == 1
	// The scan below is skipped when another one has just run: show that one's result meanwhile
	if time.Since(h.lastContainersAt) < 2*containerPollInterval {
		if err := conn.WriteMessage(websocket.TextMessage, h.lastContainers); err != nil {
			log.Printf("ws: write error: %v", err)
		}
	}
	h.mu.Unlock()

	if wasEmpty {
		h.startPolling()
	}

	go h.broadcastFast()
	go h.broadcastContainersThrottled()
	go h.broadcastSlow()
}

func (h *Hub) RemoveClient(conn *websocket.Conn) {
	h.mu.Lock()
	delete(h.clients, conn)
	isEmpty := len(h.clients) == 0
	h.mu.Unlock()

	conn.Close()

	if isEmpty && h.cancelPoll != nil {
		log.Println("ws: no clients connected, stopping poll")
		h.cancelPoll()
		h.cancelPoll = nil
	}
}

func (h *Hub) startPolling() {
	log.Println("ws: client connected, starting poll")
	ctx, cancel := context.WithCancel(context.Background())
	h.cancelPoll = cancel

	go h.pollEvery(ctx, fastPollInterval, h.broadcastFast)
	go h.pollEvery(ctx, containerPollInterval, h.broadcastContainersThrottled)
	go h.pollEvery(ctx, slowPollInterval, h.broadcastSlow)
}

// pollEvery calls fn on every tick of interval until ctx is cancelled.
func (h *Hub) pollEvery(ctx context.Context, interval time.Duration, fn func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fn()
		}
	}
}

func (h *Hub) send(payload Payload) {
	data, err := json.Marshal(payload)
	if err != nil {
		log.Printf("ws: marshal error: %v", err)
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if payload.Containers != nil {
		h.lastContainers, h.lastContainersAt = data, time.Now()
	}
	for conn := range h.clients {
		if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
			log.Printf("ws: write error, removing client: %v", err)
			delete(h.clients, conn)
			conn.Close()
		}
	}
}

func (h *Hub) broadcastFast() {
	stats, err := system.GetStats()
	if err != nil {
		log.Printf("ws: system stats error: %v", err)
		return
	}
	stats.Info = hostInfo(stats.Info, h.hostName())
	h.send(Payload{System: stats})
}

// hostInfo replaces a container's own host name and IP address, which say nothing about
// the machine, by the machine's name. With host networking both are already right.
func hostInfo(info system.SysInfo, host string) system.SysInfo {
	if host != "" && host != info.Hostname {
		info.Hostname, info.IP = host, ""
	}
	return info
}

// broadcastContainersThrottled runs broadcastContainers unless the last run
// was only just started. Container stats are expensive
// (one Docker API call per container), and both the poll ticker and every
// new client connection call this -- without throttling, a flaky connection
// or several tabs reconnecting fires far more of these scans than the
// ticker alone ever would, which is exactly the "hammering" this interval
// was introduced to stop.
func (h *Hub) broadcastContainersThrottled() {
	h.containerPollMu.Lock()
	// Half a second of slack: ticks aren't exact, and one that is a millisecond early must not be skipped
	if time.Since(h.lastContainerPoll) < containerPollInterval-500*time.Millisecond {
		h.containerPollMu.Unlock()
		return
	}
	h.lastContainerPoll = time.Now()
	h.containerPollMu.Unlock()

	h.broadcastContainers()
}

func (h *Hub) broadcastContainers() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	containers, err := h.docker.ListContainers(ctx)
	if err != nil {
		log.Printf("ws: docker error: %v", err)
		return
	}

	cfg, err := h.cfgStore.Load()
	if err != nil {
		log.Printf("ws: config error, showing containers without overrides: %v", err)
	} else {
		containers = applyOverrides(containers, cfg.Containers)
	}
	h.send(Payload{Containers: containers})
}

func applyOverrides(containers []docker.ContainerInfo, overrides map[string]config.ContainerOverride) []docker.ContainerInfo {
	visible := make([]docker.ContainerInfo, 0, len(containers))
	for _, c := range containers {
		o := overrides[c.Name]
		if o.Hidden {
			continue
		}
		c.URL, c.Group = o.Resolve(c.URL, c.Group)
		visible = append(visible, c)
	}
	return visible
}

// BroadcastConfig pushes a changed config to all open dashboards, so edits from
// the API or another browser show up without a reload.
func (h *Hub) BroadcastConfig(cfg *config.Config) {
	h.send(Payload{Config: cfg})
}

func (h *Hub) broadcastSlow() {
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		stats, err := h.pihole.GetStats()
		if err != nil {
			log.Printf("ws: pihole error: %v", err)
		} else {
			h.send(Payload{Pihole: stats})
		}
	}()

	if h.immich != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stats, err := h.immich.GetStats()
			if err != nil {
				log.Printf("ws: immich error: %v", err)
			} else {
				h.send(Payload{Immich: stats})
			}
		}()
	}

	wg.Wait()
}
