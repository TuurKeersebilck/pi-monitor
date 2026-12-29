package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tuurk/dashboard/internal/config"
	"github.com/tuurk/dashboard/internal/ws"
)

// The default origin check stays on: without it any website open in a browser on
// the LAN could read the dashboard's data.
var upgrader = websocket.Upgrader{}

type Handler struct {
	hub        *ws.Hub
	cfgStore   *config.Store
	uploadsDir string
	docker     containerLister
	apiToken   string
}

func NewHandler(hub *ws.Hub, cfgStore *config.Store, uploadsDir string, dockerClient containerLister, apiToken string) *Handler {
	return &Handler{hub: hub, cfgStore: cfgStore, uploadsDir: uploadsDir, docker: dockerClient, apiToken: apiToken}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux, staticDir string) {
	mux.HandleFunc("/ws", h.handleWS)

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	// These have no login, so at least keep other websites from using them.
	sameOrigin := http.NewCrossOriginProtection()
	mux.Handle("/api/config", sameOrigin.Handler(http.HandlerFunc(h.handleConfig)))
	mux.Handle("DELETE /api/theme", sameOrigin.Handler(http.HandlerFunc(h.handleResetTheme)))
	mux.Handle("/api/upload", sameOrigin.Handler(http.HandlerFunc(h.handleUpload)))
	h.registerV1(mux)

	mux.Handle("/uploads/", inertFiles(http.StripPrefix("/uploads/", http.FileServer(http.Dir(h.uploadsDir)))))
	mux.Handle("/", http.FileServer(http.Dir(staticDir)))
}

func (h *Handler) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("ws: upgrade error: %v", err)
		return
	}

	log.Printf("ws: client connected from %s", r.RemoteAddr)
	h.hub.AddClient(conn)

	go func() {
		defer h.hub.RemoveClient(conn)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				log.Printf("ws: client disconnected: %v", err)
				return
			}
		}
	}()
}

// inertFiles keeps scripts in uploaded HTML or SVG files from running when
// someone opens them. Images on the dashboard are not affected.
func inertFiles(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// writeJSON sets the JSON content type and encodes v to w.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (h *Handler) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := h.cfgStore.Load()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, cfg)

	case http.MethodPost:
		// Only the fields that are sent change, so a browser never overwrites
		// settings it doesn't know about.
		var patch struct {
			Services       *[]config.Service `json:"services"`
			Background     *string           `json:"background"`
			BackgroundBlur *float64          `json:"background_blur"`
		}
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cfg, err := h.updateConfig(func(cfg *config.Config) error {
			if patch.Services != nil {
				cfg.Services = *patch.Services
			}
			if patch.Background != nil {
				cfg.Background = *patch.Background
			}
			if patch.BackgroundBlur != nil {
				cfg.BackgroundBlur = *patch.BackgroundBlur
			}
			return nil
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, cfg)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleResetTheme backs the "Reset styling" button. The UI can only undo a
// theme: setting one takes the API token.
func (h *Handler) handleResetTheme(w http.ResponseWriter, r *http.Request) {
	cfg, err := h.updateConfig(resetTheme)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, cfg)
}

func resetTheme(cfg *config.Config) error {
	cfg.Theme = config.Theme{}
	return nil
}

// updateConfig saves a change and pushes the result to all open dashboards.
func (h *Handler) updateConfig(fn func(*config.Config) error) (*config.Config, error) {
	cfg, err := h.cfgStore.Update(fn)
	if err != nil {
		return nil, err
	}
	go h.hub.BroadcastConfig(cfg) // a browser that stopped responding must not hold up the request
	return cfg, nil
}

func (h *Handler) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseMultipartForm(64 << 20); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	ext := filepath.Ext(header.Filename)
	filename := fmt.Sprintf("%d%s", time.Now().UnixNano(), ext)

	dst, err := os.Create(filepath.Join(h.uploadsDir, filename))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, file); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	writeJSON(w, map[string]string{"url": "/uploads/" + filename})
}
