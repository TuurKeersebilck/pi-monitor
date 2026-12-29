package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tuurk/dashboard/internal/config"
	"github.com/tuurk/dashboard/internal/docker"
	"github.com/tuurk/dashboard/internal/ws"
)

const testToken = "test-token"

type fakeDocker struct{ err error }

func (f fakeDocker) Summaries(context.Context) ([]docker.ContainerSummary, error) {
	return []docker.ContainerSummary{{Name: "db", State: "running"}, {Name: "web", State: "running", Group: "Label", URL: "http://label"}}, f.err
}

type server struct {
	t   *testing.T
	mux *http.ServeMux
}

func newServer(t *testing.T, token string, lister containerLister) server {
	t.Helper()
	store, err := config.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(ws.NewHub(nil, nil, nil, store), store, t.TempDir(), lister, token).RegisterRoutes(mux, t.TempDir())
	return server{t, mux}
}

// do sends a request with the right token, checks the status and decodes the response.
func (s server) do(method, path, body string, wantStatus int) map[string]any {
	s.t.Helper()
	rec := s.raw(method, path, body, "Bearer "+testToken)
	if rec.Code != wantStatus {
		s.t.Fatalf("%s %s: got %d %s, want %d", method, path, rec.Code, rec.Body, wantStatus)
	}
	out := map[string]any{}
	if strings.HasPrefix(rec.Body.String(), "{") {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			s.t.Fatal(err)
		}
	}
	return out
}

func (s server) raw(method, path, body, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func (s server) names() []string {
	s.t.Helper()
	var list []config.Service
	if err := json.Unmarshal(s.raw("GET", "/api/v1/services", "", "Bearer "+testToken).Body.Bytes(), &list); err != nil {
		s.t.Fatal(err)
	}
	names := []string{}
	for _, svc := range list {
		names = append(names, svc.Name)
	}
	return names
}

func TestAuth(t *testing.T) {
	s := newServer(t, testToken, fakeDocker{})
	for _, auth := range []string{"", "Bearer ", "Bearer wrong", testToken, "Basic " + testToken} {
		for _, path := range []string{"/api/v1/services", "/api/v1/nothing"} {
			if rec := s.raw("GET", path, "", auth); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with %q: got %d, want 401", path, auth, rec.Code)
			}
		}
	}
	if rec := s.raw("GET", "/api/v1/openapi.json", "", ""); rec.Code != http.StatusOK {
		t.Errorf("openapi.json must be public, got %d", rec.Code)
	}

	// Without API_TOKEN nothing gets in, not even an empty token.
	off := newServer(t, "", fakeDocker{})
	for _, auth := range []string{"", "Bearer ", "Bearer x"} {
		if rec := off.raw("GET", "/api/v1/services", "", auth); rec.Code != http.StatusForbidden {
			t.Errorf("disabled API with %q: got %d, want 403", auth, rec.Code)
		}
	}
}

func TestServices(t *testing.T) {
	s := newServer(t, testToken, fakeDocker{})
	a := s.do("POST", "/api/v1/services", `{"name":" A ","url":"https://a.example.com"}`, 201)
	s.do("POST", "/api/v1/services", `{"name":"B","url":"http://10.0.0.1:81","icon":"/uploads/b.png"}`, 201)
	c := s.do("POST", "/api/v1/services", `{"name":"C","url":"http://c","position":0}`, 201)
	if a["id"] == "" || a["name"] != "A" || c["name"] != "C" || c["id"] == a["id"] {
		t.Fatalf("unexpected services: %v %v", a, c)
	}
	if got := s.names(); !slices.Equal(got, []string{"C", "A", "B"}) {
		t.Fatalf("order after create: %v", got)
	}

	aPath := "/api/v1/services/" + a["id"].(string)
	changed := s.do("PATCH", aPath, `{"name":"A2","position":99}`, 200)
	if changed["name"] != "A2" || changed["url"] != "https://a.example.com" || changed["id"] != a["id"] {
		t.Fatalf("unexpected change: %v", changed)
	}
	if got := s.names(); !slices.Equal(got, []string{"C", "B", "A2"}) {
		t.Fatalf("order after move: %v", got)
	}
	s.do("PATCH", aPath, `{"position":-5}`, 200)
	if got := s.names(); !slices.Equal(got, []string{"A2", "C", "B"}) {
		t.Fatalf("order after second move: %v", got)
	}

	s.do("DELETE", aPath, "", 204)
	s.do("DELETE", aPath, "", 404)
	s.do("PATCH", aPath, `{"name":"x"}`, 404)

	s.do("DELETE", "/api/v1/services/"+s.do("POST", "/api/v1/services", `{"name":"`+strings.Repeat("日", 100)+`","url":"http://x"}`, 201)["id"].(string), "", 204)
	s.do("POST", "/api/v1/services", `{"name":"`+strings.Repeat("日", 101)+`","url":"http://x"}`, 400)

	for _, body := range []string{
		``, `[]`, `{"name":"x"}`, `{"url":"http://x"}`, `{"name":" ","url":"http://x"}`,
		`{"name":"x","url":"javascript:alert(1)"}`, `{"name":"x","url":"x.example.com"}`,
		`{"name":"x","url":"http://x","icon":"javascript:1"}`, `{"name":"x","url":"http://x","colour":"red"}`,
	} {
		if msg := s.do("POST", "/api/v1/services", body, 400)["error"]; msg == "" || msg == nil {
			t.Errorf("%s: no error message", body)
		}
	}
	s.do("POST", "/api/v1/services", `{"name":"`+strings.Repeat("x", maxBodyBytes)+`"}`, 413)
	if got := s.names(); !slices.Equal(got, []string{"C", "B"}) {
		t.Fatalf("rejected requests changed the list: %v", got)
	}
}

func TestContainers(t *testing.T) {
	s := newServer(t, testToken, fakeDocker{})
	got := s.do("PATCH", "/api/v1/containers/web", `{"url":"https://web.example.com"}`, 200)
	if got["url"] != "https://web.example.com" || got["group"] != "Label" || got["hidden"] != false {
		t.Fatalf("unexpected container: %v", got)
	}
	got = s.do("PATCH", "/api/v1/containers/web", `{"hidden":true,"group":"Media"}`, 200)
	if got["url"] != "https://web.example.com" || got["group"] != "Media" || got["hidden"] != true {
		t.Fatalf("earlier override was lost: %v", got)
	}
	if list := s.raw("GET", "/api/v1/containers", "", "Bearer "+testToken).Body.String(); !strings.Contains(list, `"hidden":true`) {
		t.Fatalf("hidden containers must stay in the API list: %s", list)
	}
	got = s.do("PATCH", "/api/v1/containers/web", `{"url":"","group":"","hidden":false}`, 200)
	if got["url"] != "http://label" || got["group"] != "Label" {
		t.Fatalf("empty values must go back to the labels: %v", got)
	}
	s.do("PATCH", "/api/v1/containers/db", `{"hidden":true}`, 200)
	s.do("DELETE", "/api/v1/containers/db", "", 204)
	if got = s.do("GET", "/api/config", "", 200); got["containers"] != nil {
		t.Fatalf("overrides left behind: %v", got)
	}

	s.do("PATCH", "/api/v1/containers/nope", `{"hidden":true}`, 404)
	s.do("PATCH", "/api/v1/containers/web", `{"url":"javascript:alert(1)"}`, 400)

	down := newServer(t, testToken, fakeDocker{errors.New("no socket")})
	down.do("GET", "/api/v1/containers", "", 502)
}

func TestAppearance(t *testing.T) {
	s := newServer(t, testToken, fakeDocker{})
	s.do("PATCH", "/api/v1/appearance", `{"title":"Lab","mode":"dark","background":"/uploads/x.jpg","background_blur":4,"light":{"accent":"#111","bg":"#fff"},"dark":{"accent":"rgb(1 2 3 / 50%)"},"custom_css":".x{}"}`, 200)
	got := s.do("PATCH", "/api/v1/appearance", `{"light":{"bg":null,"text":"#222"}}`, 200)
	light := got["light"].(map[string]any)
	if len(light) != 2 || light["accent"] != "#111" || light["text"] != "#222" {
		t.Fatalf("tokens were not merged: %v", light)
	}
	if got["title"] != "Lab" || got["custom_css"] != ".x{}" || got["mode"] != "dark" {
		t.Fatalf("fields that were not sent changed: %v", got)
	}

	for _, body := range []string{
		`{"light":{"accnt":"red"}}`, `{"dark":{"accent":"red;} body{display:none"}}`, `{"dark":{"accent":"rgb(1,2,3"}}`,
		`{"mode":"blue"}`, `{"background_blur":31}`, `{"background":"linear-gradient(red, blue)"}`,
		`{"background":"images/x.png"}`, `{"background":"/etc/x.png"}`, `{"theme":{}}`,
		`{"custom_css":"` + strings.Repeat("x", maxCustomCSSBytes+1) + `"}`,
	} {
		s.do("PATCH", "/api/v1/appearance", body, 400)
	}
	for _, bg := range []string{"#1a1a2e", "rebeccapurple", "rgb(0 0 0 / 50%)", "https://example.com/a(1).jpg", ""} {
		s.do("PATCH", "/api/v1/appearance", `{"background":"`+bg+`"}`, 200)
	}

	s.do("PATCH", "/api/v1/appearance", `{"background":"#123456"}`, 200)
	got = s.do("DELETE", "/api/v1/appearance", "", 200)
	if got["title"] != "" || got["custom_css"] != "" || len(got["light"].(map[string]any)) != 0 || got["background"] != "#123456" {
		t.Fatalf("unexpected reset: %v", got)
	}
}

// The browser's saves are partial, so they must leave everything else alone.
func TestUIConfigEndpoint(t *testing.T) {
	s := newServer(t, testToken, fakeDocker{})
	s.do("PATCH", "/api/v1/appearance", `{"title":"Lab","background":"#123456"}`, 200)
	s.do("PATCH", "/api/v1/containers/db", `{"hidden":true}`, 200)

	got := s.do("POST", "/api/config", `{"services":[{"name":"A","url":"http://a","icon":""}]}`, 200)
	if got["background"] != "#123456" || got["theme"].(map[string]any)["title"] != "Lab" || got["containers"] == nil {
		t.Fatalf("a save from the UI lost settings: %v", got)
	}
	if id := got["services"].([]any)[0].(map[string]any)["id"]; id == "" {
		t.Fatal("no ID assigned")
	}

	// No token on this route, so it may not set styling, only reset it.
	got = s.do("POST", "/api/config", `{"theme":{"custom_css":"*{display:none}"}}`, 200)
	if got["theme"].(map[string]any)["custom_css"] != nil {
		t.Fatal("custom CSS was set without a token")
	}
	if got = s.do("DELETE", "/api/theme", "", 200); got["theme"] != nil || got["background"] != "#123456" {
		t.Fatalf("unexpected reset: %v", got)
	}
}

// The UI endpoints have no login, so another website must not be able to use them
// through the browser of someone who can reach the dashboard.
func TestOtherWebsitesAreRefused(t *testing.T) {
	s := newServer(t, testToken, fakeDocker{})
	send := func(method, path string, headers map[string]string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Host = "dash.example.com"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, target := range [][2]string{{"POST", "/api/config"}, {"DELETE", "/api/theme"}, {"POST", "/api/upload"}} {
		for _, h := range []map[string]string{
			{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
			{"Origin": "http://evil.example"}, // over plain http browsers leave out Sec-Fetch-Site
		} {
			if code := send(target[0], target[1], h); code != http.StatusForbidden {
				t.Errorf("%v %v: got %d, want 403", target, h, code)
			}
		}
	}
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "same-origin", "Origin": "https://dash.example.com"},
		{"Origin": "http://dash.example.com"},
		{}, // not a browser
	} {
		if code := send("POST", "/api/config", h); code != http.StatusOK {
			t.Errorf("own page with %v: got %d, want 200", h, code)
		}
	}
	if code := send("GET", "/ws", map[string]string{
		"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13",
		"Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Origin": "https://evil.example",
	}); code != http.StatusForbidden {
		t.Errorf("websocket from another website: got %d, want 403", code)
	}
}

func TestUploadsAreInert(t *testing.T) {
	rec := newServer(t, "", fakeDocker{}).raw("GET", "/uploads/x.html", "", "")
	if !strings.HasPrefix(rec.Header().Get("Content-Security-Policy"), "sandbox;") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing headers: %v", rec.Header())
	}
}

// Assistants only know what the document says, so it must match the real routes.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	var spec struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas struct {
				Tokens struct {
					PropertyNames struct {
						Enum []string `json:"enum"`
					} `json:"propertyNames"`
				} `json:"Tokens"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(spec.Components.Schemas.Tokens.PropertyNames.Enum, config.ThemeTokens) {
		t.Error("the token list differs from config.ThemeTokens")
	}

	s := newServer(t, testToken, fakeDocker{})
	for path, methods := range spec.Paths {
		for method := range methods {
			if method == "parameters" {
				continue
			}
			req := httptest.NewRequest(strings.ToUpper(method), strings.NewReplacer("{id}", "x", "{name}", "x").Replace(path), nil)
			if _, pattern := s.mux.Handler(req); pattern == "/" || pattern == "/api/v1/" || pattern == "" {
				t.Errorf("%s %s is documented but has no route", method, path)
			}
		}
	}
}
