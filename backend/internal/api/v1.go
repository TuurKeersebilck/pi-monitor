package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tuurk/dashboard/internal/config"
	"github.com/tuurk/dashboard/internal/docker"
)

// The v1 API lets AI assistants and scripts edit the dashboard. Unlike the UI
// endpoints it makes small, targeted changes, validates its input with errors
// that say how to fix it, and requires API_TOKEN. openapi.json is its contract
// and the instructions an assistant reads: keep the two in step.

//go:embed openapi.json
var openAPISpec []byte

const (
	maxBodyBytes      = 256 << 10
	maxCustomCSSBytes = 64 << 10
	maxBlur           = 30 // same as the slider in the settings panel
)

type containerLister interface {
	Summaries(ctx context.Context) ([]docker.ContainerSummary, error)
}

type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(format string, args ...any) error {
	return &apiError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) error {
	return &apiError{http.StatusNotFound, fmt.Sprintf(format, args...)}
}

func (h *Handler) registerV1(mux *http.ServeMux) {
	// Public, so an assistant can find out what the API does and how to sign in.
	mux.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(openAPISpec)
	})

	handle := func(pattern string, status int, fn func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, h.v1(status, fn))
	}
	handle("GET /api/v1/services", http.StatusOK, h.listServices)
	handle("POST /api/v1/services", http.StatusCreated, h.createService)
	handle("PATCH /api/v1/services/{id}", http.StatusOK, h.updateService)
	handle("DELETE /api/v1/services/{id}", http.StatusNoContent, h.deleteService)

	handle("GET /api/v1/containers", http.StatusOK, h.listContainers)
	handle("PATCH /api/v1/containers/{name}", http.StatusOK, h.updateContainer)
	handle("DELETE /api/v1/containers/{name}", http.StatusNoContent, h.resetContainer)

	handle("GET /api/v1/appearance", http.StatusOK, h.getAppearance)
	handle("PATCH /api/v1/appearance", http.StatusOK, h.updateAppearance)
	handle("DELETE /api/v1/appearance", http.StatusOK, h.resetAppearance)

	handle("/api/v1/", http.StatusOK, func(r *http.Request) (any, error) {
		return nil, notFound("no endpoint %s %s, see GET /api/v1/openapi.json", r.Method, r.URL.Path)
	})
}

// v1 wraps an endpoint with authentication, a body limit and JSON encoding.
func (h *Handler) v1(status int, fn func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h.authorize(r); err != nil {
			if err.status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			respond(w, err.status, map[string]string{"error": err.msg})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		out, err := fn(r)
		if err != nil {
			var apiErr *apiError
			if !errors.As(err, &apiErr) {
				log.Printf("api: %s %s: %v", r.Method, r.URL.Path, err)
				apiErr = &apiError{http.StatusInternalServerError, "internal error, see the dashboard log"}
			}
			respond(w, apiErr.status, map[string]string{"error": apiErr.msg})
			return
		}
		if status == http.StatusNoContent {
			w.WriteHeader(status)
			return
		}
		respond(w, status, out)
	}
}

func (h *Handler) authorize(r *http.Request) *apiError {
	if h.apiToken == "" {
		return &apiError{http.StatusForbidden, "the assistant API is disabled: set API_TOKEN in the dashboard's environment and recreate the container"}
	}
	given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Hashing first makes the comparison independent of the token's length.
	a, b := sha256.Sum256([]byte(given)), sha256.Sum256([]byte(h.apiToken))
	if !ok || subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		return &apiError{http.StatusUnauthorized, "missing or wrong token: send the header 'Authorization: Bearer <API_TOKEN>'"}
	}
	return nil
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // a typo in a field name must not be silently ignored
	err := dec.Decode(v)

	var tooBig *http.MaxBytesError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &tooBig):
		return &apiError{http.StatusRequestEntityTooLarge, fmt.Sprintf("request body is larger than %d bytes", tooBig.Limit)}
	case errors.Is(err, io.EOF):
		return badRequest("the request needs a JSON body")
	default:
		return badRequest("invalid JSON body: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
}

// ── Services ────────────────────────────────────────────────────────────────

type serviceInput struct {
	Name     *string `json:"name"`
	URL      *string `json:"url"`
	Icon     *string `json:"icon"`
	Position *int    `json:"position"`
}

// apply validates the given fields and copies them to s.
func (in serviceInput) apply(s *config.Service) error {
	if in.Name != nil {
		s.Name = strings.TrimSpace(*in.Name)
		if s.Name == "" || utf8.RuneCountInString(s.Name) > 100 {
			return badRequest("name must be 1 to 100 characters")
		}
	}
	if in.URL != nil {
		s.URL = strings.TrimSpace(*in.URL)
		if !isWebURL(s.URL) {
			return badRequest("url must be a full http:// or https:// URL")
		}
	}
	if in.Icon != nil {
		s.Icon = strings.TrimSpace(*in.Icon)
		if s.Icon != "" && !isWebURL(s.Icon) && !isUpload(s.Icon) {
			return badRequest("icon must be an http(s) image URL, an /uploads/ path, or empty to use the site's favicon")
		}
	}
	return nil
}

func (h *Handler) listServices(*http.Request) (any, error) {
	cfg, err := h.cfgStore.Load()
	if err != nil {
		return nil, err
	}
	return cfg.Services, nil
}

func (h *Handler) createService(r *http.Request) (any, error) {
	var in serviceInput
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	if in.Name == nil || in.URL == nil {
		return nil, badRequest("name and url are required")
	}
	var created config.Service
	if err := in.apply(&created); err != nil {
		return nil, err
	}

	at := 0
	cfg, err := h.updateConfig(func(cfg *config.Config) error {
		at = len(cfg.Services)
		if in.Position != nil {
			at = clamp(*in.Position, 0, at)
		}
		cfg.Services = slices.Insert(cfg.Services, at, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cfg.Services[at], nil // read back: the store assigned the ID
}

func (h *Handler) updateService(r *http.Request) (any, error) {
	var in serviceInput
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}

	var updated config.Service
	_, err := h.updateConfig(func(cfg *config.Config) error {
		i, err := findService(cfg, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := in.apply(&cfg.Services[i]); err != nil {
			return err
		}
		updated = cfg.Services[i]
		if in.Position != nil {
			rest := slices.Delete(cfg.Services, i, i+1)
			cfg.Services = slices.Insert(rest, clamp(*in.Position, 0, len(rest)), updated)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (h *Handler) deleteService(r *http.Request) (any, error) {
	_, err := h.updateConfig(func(cfg *config.Config) error {
		i, err := findService(cfg, r.PathValue("id"))
		if err != nil {
			return err
		}
		cfg.Services = slices.Delete(cfg.Services, i, i+1)
		return nil
	})
	return nil, err
}

func findService(cfg *config.Config, id string) (int, error) {
	i := slices.IndexFunc(cfg.Services, func(s config.Service) bool { return s.ID == id })
	if i < 0 {
		return 0, notFound("no service with id %q, see GET /api/v1/services", id)
	}
	return i, nil
}

// ── Containers ──────────────────────────────────────────────────────────────

// containerView is a container as the dashboard shows it, with overrides applied.
type containerView struct {
	docker.ContainerSummary
	Hidden bool `json:"hidden"`
}

func viewContainer(c docker.ContainerSummary, o config.ContainerOverride) containerView {
	c.URL, c.Group = o.Resolve(c.URL, c.Group)
	return containerView{ContainerSummary: c, Hidden: o.Hidden}
}

func (h *Handler) summaries(r *http.Request) ([]docker.ContainerSummary, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	list, err := h.docker.Summaries(ctx)
	if err != nil {
		log.Printf("api: docker error: %v", err)
		return nil, &apiError{http.StatusBadGateway, "could not list containers: Docker is not reachable from the dashboard"}
	}
	return list, nil
}

func (h *Handler) listContainers(r *http.Request) (any, error) {
	list, err := h.summaries(r)
	if err != nil {
		return nil, err
	}
	cfg, err := h.cfgStore.Load()
	if err != nil {
		return nil, err
	}
	views := make([]containerView, len(list))
	for i, c := range list {
		views[i] = viewContainer(c, cfg.Containers[c.Name])
	}
	return views, nil
}

func (h *Handler) updateContainer(r *http.Request) (any, error) {
	var in struct {
		URL    *string `json:"url"`
		Group  *string `json:"group"`
		Hidden *bool   `json:"hidden"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	if in.URL != nil && *in.URL != "" && !isWebURL(*in.URL) {
		return nil, badRequest("url must be a full http:// or https:// URL, or empty to remove it")
	}
	if in.Group != nil && utf8.RuneCountInString(*in.Group) > 100 {
		return nil, badRequest("group must be at most 100 characters")
	}

	list, err := h.summaries(r)
	if err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	i := slices.IndexFunc(list, func(c docker.ContainerSummary) bool { return c.Name == name })
	if i < 0 {
		return nil, notFound("no container named %q, see GET /api/v1/containers", name)
	}

	cfg, err := h.updateConfig(func(cfg *config.Config) error {
		o := cfg.Containers[name]
		if in.URL != nil {
			o.URL = *in.URL
		}
		if in.Group != nil {
			o.Group = strings.TrimSpace(*in.Group)
		}
		if in.Hidden != nil {
			o.Hidden = *in.Hidden
		}
		if o == (config.ContainerOverride{}) {
			delete(cfg.Containers, name)
			return nil
		}
		if cfg.Containers == nil {
			cfg.Containers = map[string]config.ContainerOverride{}
		}
		cfg.Containers[name] = o
		return nil
	})
	if err != nil {
		return nil, err
	}
	return viewContainer(list[i], cfg.Containers[name]), nil
}

func (h *Handler) resetContainer(r *http.Request) (any, error) {
	_, err := h.updateConfig(func(cfg *config.Config) error {
		delete(cfg.Containers, r.PathValue("name"))
		return nil
	})
	return nil, err
}

// ── Appearance ──────────────────────────────────────────────────────────────

type appearance struct {
	Title          string            `json:"title"`
	Mode           string            `json:"mode"`
	Background     string            `json:"background"`
	BackgroundBlur float64           `json:"background_blur"`
	Light          map[string]string `json:"light"`
	Dark           map[string]string `json:"dark"`
	CustomCSS      string            `json:"custom_css"`
}

func viewAppearance(cfg *config.Config) appearance {
	view := appearance{
		Title:          cfg.Theme.Title,
		Mode:           cfg.Theme.Mode,
		Background:     cfg.Background,
		BackgroundBlur: cfg.BackgroundBlur,
		Light:          cfg.Theme.Light,
		Dark:           cfg.Theme.Dark,
		CustomCSS:      cfg.Theme.CustomCSS,
	}
	if view.Light == nil {
		view.Light = map[string]string{}
	}
	if view.Dark == nil {
		view.Dark = map[string]string{}
	}
	return view
}

func (h *Handler) getAppearance(*http.Request) (any, error) {
	cfg, err := h.cfgStore.Load()
	if err != nil {
		return nil, err
	}
	return viewAppearance(cfg), nil
}

func (h *Handler) updateAppearance(r *http.Request) (any, error) {
	var in struct {
		Title          *string            `json:"title"`
		Mode           *string            `json:"mode"`
		Background     *string            `json:"background"`
		BackgroundBlur *float64           `json:"background_blur"`
		Light          map[string]*string `json:"light"`
		Dark           map[string]*string `json:"dark"`
		CustomCSS      *string            `json:"custom_css"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}

	if in.Title != nil && utf8.RuneCountInString(*in.Title) > 100 {
		return nil, badRequest("title must be at most 100 characters")
	}
	if in.Mode != nil && !slices.Contains([]string{"", "light", "dark"}, *in.Mode) {
		return nil, badRequest(`mode must be "light", "dark" or empty`)
	}
	if bg := in.Background; bg != nil && *bg != "" && !isWebURL(*bg) && !isUpload(*bg) && !isColor(*bg) {
		return nil, badRequest("background must be an http(s) image URL, an /uploads/ path, a CSS color, or empty (for a gradient, style #bg-layer in custom_css)")
	}
	if in.BackgroundBlur != nil && (*in.BackgroundBlur < 0 || *in.BackgroundBlur > maxBlur) {
		return nil, badRequest("background_blur must be between 0 and %d", maxBlur)
	}
	if in.CustomCSS != nil && len(*in.CustomCSS) > maxCustomCSSBytes {
		return nil, badRequest("custom_css must be at most %d bytes", maxCustomCSSBytes)
	}
	for field, tokens := range map[string]map[string]*string{"light": in.Light, "dark": in.Dark} {
		if err := checkTokens(field, tokens); err != nil {
			return nil, err
		}
	}

	cfg, err := h.updateConfig(func(cfg *config.Config) error {
		set(&cfg.Theme.Title, in.Title)
		set(&cfg.Theme.Mode, in.Mode)
		set(&cfg.Background, in.Background)
		set(&cfg.BackgroundBlur, in.BackgroundBlur)
		set(&cfg.Theme.CustomCSS, in.CustomCSS)
		cfg.Theme.Light = mergeTokens(cfg.Theme.Light, in.Light)
		cfg.Theme.Dark = mergeTokens(cfg.Theme.Dark, in.Dark)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return viewAppearance(cfg), nil
}

func (h *Handler) resetAppearance(*http.Request) (any, error) {
	cfg, err := h.updateConfig(resetTheme)
	if err != nil {
		return nil, err
	}
	return viewAppearance(cfg), nil
}

func checkTokens(field string, tokens map[string]*string) error {
	for name, value := range tokens {
		if !slices.Contains(config.ThemeTokens, name) {
			return badRequest("unknown token %q in %s, use one of: %s", name, field, strings.Join(config.ThemeTokens, ", "))
		}
		if value == nil {
			continue
		}
		if err := checkCSSValue(*value); err != nil {
			return badRequest("%s.%s: %s", field, name, err)
		}
	}
	return nil
}

// checkCSSValue rejects text that can't be a single CSS value. It doesn't
// check that the value means something: browsers ignore the ones that don't.
func checkCSSValue(value string) error {
	if utf8.RuneCountInString(value) > 200 {
		return errors.New("value must be at most 200 characters")
	}
	if strings.ContainsAny(value, ";{}<>\n") {
		return errors.New("must be a single CSS value, without ; { } < > or line breaks")
	}
	if strings.Count(value, "(") != strings.Count(value, ")") {
		return errors.New("has unbalanced parentheses")
	}
	return nil
}

// mergeTokens sets the given tokens and removes the ones that are null or empty.
func mergeTokens(current map[string]string, changes map[string]*string) map[string]string {
	merged := map[string]string{}
	for name, value := range current {
		merged[name] = value
	}
	for name, value := range changes {
		if value == nil || strings.TrimSpace(*value) == "" {
			delete(merged, name)
		} else {
			merged[name] = strings.TrimSpace(*value)
		}
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

// ── Helpers ─────────────────────────────────────────────────────────────────

func set[T any](dst *T, value *T) {
	if value != nil {
		*dst = *value
	}
}

func clamp(v, low, high int) int {
	return max(low, min(v, high))
}

func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && len(s) <= 2048
}

func isUpload(s string) bool {
	return strings.HasPrefix(s, "/uploads/")
}

var cssColor = regexp.MustCompile(`^(#[0-9a-fA-F]{3,8}|[a-zA-Z-]+(\(.+\))?)$`)

func isColor(s string) bool {
	return cssColor.MatchString(s) && checkCSSValue(s) == nil &&
		!strings.Contains(s, "gradient(") && !strings.Contains(s, "url(")
}
