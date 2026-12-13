package turnable

// serverFile mirrors Turnable's server config.json (docs/server/CONFIG.md, 0.10+ format).
// One is rendered per profile — its own process and port, with exactly one server, one route and
// one user embedded (the "raw" provider) — so editing one never touches another's process.
type serverFile struct {
	Servers   map[string]serverEntry   `json:"servers"`
	Providers map[string]providerEntry `json:"providers"`
}

type serverEntry struct {
	Provider   string                   `json:"provider"`
	Platforms  map[string]platformEntry `json:"platforms"`
	PubKey     string                   `json:"pub_key"`
	PrivKey    string                   `json:"priv_key"`
	ListenAddr string                   `json:"listen_addr"`
	Gateway    string                   `json:"gateway"`
	Cloak      string                   `json:"cloak,omitempty"`
	Grace      string                   `json:"grace,omitempty"`
}

// platformEntry is one way of reaching the server. Upstream keeps each platform's own options in a
// section named after it ("vk": {...}, "vkteams": {...}) next to the shared "turn" section, so the
// entry is a plain map rather than a struct — see platformEntryFor.
type platformEntry map[string]any

type providerEntry struct {
	Type   string                `json:"type"`
	Routes map[string]routeEntry `json:"routes"`
	Users  map[string]userEntry  `json:"users"`
}

type routeEntry struct {
	Target string `json:"target"` // host:port
	Socket string `json:"socket"` // "udp" or "tcp"
	Name   string `json:"name,omitempty"`
}

type userEntry struct {
	Routes  access            `json:"routes"`
	Servers map[string]access `json:"servers"`
}

type access struct {
	Allowed []string `json:"allowed,omitempty"`
}

// profileCoreConfig is what we store (as JSON) in models.Profile.CoreConfig for CoreTurnable
// profiles.
//
// Port/PubKey/PrivKey are infra: minted once in AddProfile, never re-minted by UpdateProfile,
// since the client's turnable:// config already bakes in the gateway port and public key.
// RouteAddr/RouteSocket fall back to config.TurnableDefault*/"udp" when left empty.
//
// Platforms lists the platform IDs the client may reach the server through, most preferred first
// ("vkteams" needs nothing on the client; "vk" needs a VK account logged in on every client).
// Turnable 0.10 starts its own call on the platform, so there is no call ID any more.
type profileCoreConfig struct {
	Platforms []string `json:"platforms"`
	Peers     int      `json:"peers"`
	Cloak     string   `json:"cloak,omitempty"` // "srtp" (default/recommended), "mask" or "none"
	Grace     string   `json:"grace,omitempty"` // session recovery window, e.g. "1m"; empty = upstream default

	RouteAddr   string `json:"route_addr,omitempty"`   // host only, e.g. "127.0.0.1"
	RoutePort   int    `json:"route_port,omitempty"`   // required, no default
	RouteSocket string `json:"route_socket,omitempty"` // "udp" or "tcp"

	Port    int    `json:"port"`
	PubKey  string `json:"pub_key"`
	PrivKey string `json:"priv_key"`
}

// legacyCoreConfig holds the pre-0.10 fields still sitting in profiles saved by older panel
// versions. Turnable 0.10 dropped all of them without a compatibility layer; migrateLegacy maps
// the ones with a sensible successor and the rest are discarded on the next save.
type legacyCoreConfig struct {
	PlatformID string `json:"platform_id"`
	CallID     string `json:"call_id"`
	Proto      string `json:"proto"`
}
