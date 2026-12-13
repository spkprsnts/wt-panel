package turnable

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wtpanel/internal/config"
	"wtpanel/internal/models"
)

func parse(t *testing.T, raw string) (profileCoreConfig, legacyCoreConfig) {
	t.Helper()
	var cc profileCoreConfig
	var legacy legacyCoreConfig
	if err := json.Unmarshal([]byte(raw), &cc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		t.Fatal(err)
	}
	return cc, legacy
}

func TestNormalizeMigratesLegacyProfile(t *testing.T) {
	// As saved by the panel for Turnable 0.7.
	cc, legacy := parse(t, `{"connection_type":"relay","call_id":"abc","peers":12,"platform_id":"vk.com",
		"proto":"none","encryption":"handshake","route_addr":"127.0.0.1","route_port":51820,
		"route_socket":"udp","route_transport":"mpath","mask":"off","port":40000,"pub_key":"P","priv_key":"K"}`)

	got, err := normalize(cc, legacy, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	want := profileCoreConfig{
		Platforms: []string{"vkteams"}, Peers: 12, Cloak: "none",
		RouteAddr: "127.0.0.1", RoutePort: 51820, RouteSocket: "udp",
		Port: 40000, PubKey: "P", PrivKey: "K",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	// Re-encoding drops every pre-0.10 field.
	encoded, _ := json.Marshal(got)
	var fields map[string]any
	_ = json.Unmarshal(encoded, &fields)
	for _, k := range []string{"call_id", "platform_id", "proto", "encryption", "route_transport", "mask", "connection_type"} {
		if _, ok := fields[k]; ok {
			t.Errorf("legacy field %q survived re-encoding", k)
		}
	}
}

func TestNormalizeDefaultsAndValidation(t *testing.T) {
	cc, legacy := parse(t, `{"route_port":443,"route_socket":"tcp","platforms":["vk","vkteams","vk"]}`)
	got, err := normalize(cc, legacy, "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Platforms, []string{"vk", "vkteams"}) || got.Cloak != "srtp" || got.Peers != 10 || got.RouteAddr != "10.0.0.1" {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	for name, raw := range map[string]string{
		"no route port":    `{}`,
		"unknown platform": `{"route_port":1,"platforms":["vk.com"]}`,
		"unknown cloak":    `{"route_port":1,"cloak":"dtls"}`,
		"bad grace":        `{"route_port":1,"grace":"soon"}`,
		"bad socket":       `{"route_port":1,"route_socket":"sctp"}`,
	} {
		cc, legacy := parse(t, raw)
		if _, err := normalize(cc, legacy, "127.0.0.1"); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// TestGenerateClientURIWithBinary runs the rendered config through a real Turnable binary:
// WTP_TEST_TURNABLE_BIN=/path/to/turnable go test ./internal/provisioner/turnable/
func TestGenerateClientURIWithBinary(t *testing.T) {
	bin := os.Getenv("WTP_TEST_TURNABLE_BIN")
	if bin == "" {
		t.Skip("WTP_TEST_TURNABLE_BIN not set")
	}
	ctx := context.Background()
	pub, priv, err := Keygen(ctx, bin)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{PublicIP: "203.0.113.45", TurnableListenHost: "0.0.0.0"}
	profile := &models.Profile{ExternalID: "550e8400-e29b-41d4-a716-446655440000", Name: "Home"}
	cc, err := normalize(profileCoreConfig{Platforms: []string{"vkteams", "vk"}, RoutePort: 51820, Port: 56000, PubKey: pub, PrivKey: priv}, legacyCoreConfig{}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.MarshalIndent(renderServerFile(cfg, profile, cc), "", "  ")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	uri, err := GenerateClientURI(ctx, bin, path, profile.ExternalID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := GenerateClientURI(ctx, bin, path, profile.ExternalID)
	if err != nil {
		t.Fatal(err)
	}
	if uri != again {
		t.Fatalf("link is not stable across regenerations:\n%s\n%s", uri, again)
	}
	t.Logf("config:\n%s\nlink: %s", data, uri)
}

func TestRenderServerFile(t *testing.T) {
	cfg := &config.Config{PublicIP: "203.0.113.45", TurnableListenHost: "0.0.0.0"}
	profile := &models.Profile{ExternalID: "550e8400-e29b-41d4-a716-446655440000", Name: "Home"}
	cc := profileCoreConfig{
		Platforms: []string{"vkteams", "vk"}, Peers: 15, Cloak: "srtp", Grace: "2m",
		RouteAddr: "127.0.0.1", RoutePort: 51820, RouteSocket: "udp",
		Port: 56000, PubKey: "PUB", PrivKey: "PRIV",
	}

	data, err := json.Marshal(renderServerFile(cfg, profile, cc))
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	_ = json.Unmarshal(data, &got)
	_ = json.Unmarshal([]byte(`{
	  "servers": {"main": {
	    "provider": "provider_main",
	    "platforms": {
	      "vkteams": {"platform": "vkteams", "vkteams": {"type": "turn"}, "turn": {"peers": 15}, "name": "VK Teams", "priority": 20},
	      "vk": {"platform": "vk", "vk": {"type": "turn"}, "turn": {"peers": 15}, "name": "VK", "priority": 10}
	    },
	    "pub_key": "PUB", "priv_key": "PRIV",
	    "listen_addr": "0.0.0.0:56000", "gateway": "203.0.113.45:56000",
	    "cloak": "srtp", "grace": "2m"
	  }},
	  "providers": {"provider_main": {
	    "type": "raw",
	    "routes": {"main": {"target": "127.0.0.1:51820", "socket": "udp", "name": "Home"}},
	    "users": {"550e8400-e29b-41d4-a716-446655440000": {
	      "routes": {"allowed": ["main"]},
	      "servers": {"main": {"allowed": ["vkteams", "vk"]}}
	    }}
	  }}
	}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %s", data)
	}
}
