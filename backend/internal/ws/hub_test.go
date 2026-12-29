package ws

import (
	"encoding/json"
	"testing"

	"github.com/tuurk/dashboard/internal/config"
	"github.com/tuurk/dashboard/internal/docker"
	"github.com/tuurk/dashboard/internal/system"
)

func TestApplyOverrides(t *testing.T) {
	got := applyOverrides(
		[]docker.ContainerInfo{{Name: "a", Group: "Label", URL: "http://label"}, {Name: "b"}, {Name: "c", Group: "Label"}},
		map[string]config.ContainerOverride{"a": {URL: "http://override"}, "b": {Hidden: true}, "gone": {Group: "X"}},
	)
	if len(got) != 2 || got[0].URL != "http://override" || got[0].Group != "Label" || got[1].Name != "c" {
		t.Fatalf("unexpected result: %+v", got)
	}
}

// Hiding the last container must clear the list in the browser.
func TestEmptyContainerListIsSent(t *testing.T) {
	empty, _ := json.Marshal(Payload{Containers: []docker.ContainerInfo{}})
	if string(empty) != `{"containers":[]}` {
		t.Errorf("got %s", empty)
	}
	if none, _ := json.Marshal(Payload{}); string(none) != `{}` {
		t.Errorf("got %s", none)
	}
}

func TestHostInfo(t *testing.T) {
	inContainer := system.SysInfo{Hostname: "d50435f9f53f", IP: "172.19.0.4", Uptime: "1d"}
	onHost := system.SysInfo{Hostname: "pi5", IP: "192.168.1.10", Uptime: "1d"}

	if got := hostInfo(inContainer, "pi5"); got != (system.SysInfo{Hostname: "pi5", Uptime: "1d"}) {
		t.Errorf("in a container: got %+v", got)
	}
	if got := hostInfo(onHost, "pi5"); got != onHost {
		t.Errorf("with host networking: got %+v", got)
	}
	if got := hostInfo(inContainer, ""); got != inContainer {
		t.Errorf("Docker unavailable: got %+v", got)
	}
}
