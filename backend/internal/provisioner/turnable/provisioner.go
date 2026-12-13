// Package turnable provisions server-side state for the "turnable" kernel:
// https://github.com/TheAirBlow/Turnable (0.10+ config format)
//
// Upstream has no built-in user database or hot-reload, so sharing one
// process across every profile would drop every user's connection on any
// single edit — this runs one dedicated process per profile instead.
package turnable

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"wtpanel/internal/config"
	"wtpanel/internal/models"
	"wtpanel/internal/provisioner/common"
)

const (
	// serverID/providerID/routeID are the fixed keys of the single server, provider and route
	// embedded in every profile's config — there's only one of each per profile.
	serverID   = "main"
	providerID = "provider_main"
	routeID    = "main"
)

// platformNames are the display names written into generated client configs, keyed by upstream
// platform ID. The keys double as the set of platforms this panel knows how to configure.
var platformNames = map[string]string{
	"vkteams": "VK Teams",
	"vk":      "VK",
}

type Provisioner struct {
	cfg     *config.Config
	dataDir string

	mu          sync.Mutex
	supervisors map[uint]*common.ProcessSupervisor // keyed by profile ID
}

func New(cfg *config.Config) *Provisioner {
	return &Provisioner{
		cfg:         cfg,
		dataDir:     filepath.Join(cfg.DataDir, "turnable"),
		supervisors: make(map[uint]*common.ProcessSupervisor),
	}
}

func (p *Provisioner) Type() models.CoreType { return models.CoreTurnable }

func (p *Provisioner) AddProfile(ctx context.Context, profile *models.Profile) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	cc, err := p.applyLogicalDefaults(profile)
	if err != nil {
		return "", err
	}
	if err := p.ensureInfra(ctx, &cc); err != nil {
		return "", err
	}
	return p.writeAndStart(ctx, profile, cc, false)
}

func (p *Provisioner) UpdateProfile(ctx context.Context, profile *models.Profile) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	cc, err := p.applyLogicalDefaults(profile)
	if err != nil {
		return "", err
	}
	// No prior port/keys on record shouldn't normally happen — treat it as a fresh provision.
	if err := p.ensureInfra(ctx, &cc); err != nil {
		return "", err
	}
	return p.writeAndStart(ctx, profile, cc, true)
}

// Restore re-renders the config file (migrating a pre-0.10 profile on the way) and regenerates
// profile.KernelURI, since the client config format can change with the kernel version; the
// registry persists both fields when they changed. Infra (port, keys) is reused verbatim.
func (p *Provisioner) Restore(ctx context.Context, profile *models.Profile) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	cc, err := p.applyLogicalDefaults(profile)
	if err != nil {
		return err
	}
	if cc.Port == 0 || cc.PubKey == "" || cc.PrivKey == "" {
		return fmt.Errorf("profile %s has no turnable state to restore", profile.ExternalID)
	}
	uri, err := p.writeAndStart(ctx, profile, cc, false)
	if err != nil {
		return err
	}
	profile.KernelURI = uri
	return nil
}

func (p *Provisioner) RemoveProfile(ctx context.Context, profile *models.Profile) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if sup, ok := p.supervisors[profile.ID]; ok {
		_ = sup.Stop()
		delete(p.supervisors, profile.ID)
	}
	return os.Remove(p.configPath(profile.ExternalID))
}

func (p *Provisioner) Status(profile *models.Profile) (bool, int) {
	p.mu.Lock()
	sup, ok := p.supervisors[profile.ID]
	p.mu.Unlock()
	if !ok {
		return false, 0
	}
	return sup.IsRunning(), sup.PID()
}

func (p *Provisioner) Logs(profile *models.Profile, maxBytes int) (string, error) {
	p.mu.Lock()
	sup, ok := p.supervisors[profile.ID]
	p.mu.Unlock()
	if !ok {
		return "", nil
	}
	return sup.ReadLog(maxBytes)
}

func (p *Provisioner) Restart(profile *models.Profile) error {
	p.mu.Lock()
	sup, ok := p.supervisors[profile.ID]
	p.mu.Unlock()
	if !ok {
		return fmt.Errorf("profile %s has no tracked process to restart", profile.ExternalID)
	}
	return sup.Restart()
}

func (p *Provisioner) Stop(profile *models.Profile) error {
	p.mu.Lock()
	sup, ok := p.supervisors[profile.ID]
	p.mu.Unlock()
	if !ok {
		return nil
	}
	return sup.Stop()
}

func (p *Provisioner) Shutdown() {
	p.mu.Lock()
	sups := make([]*common.ProcessSupervisor, 0, len(p.supervisors))
	for _, sup := range p.supervisors {
		sups = append(sups, sup)
	}
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, sup := range sups {
		wg.Add(1)
		go func(sup *common.ProcessSupervisor) {
			defer wg.Done()
			_ = sup.Stop()
		}(sup)
	}
	wg.Wait()
}

// ensureInfra mints the port and keypair the first time a profile is provisioned.
func (p *Provisioner) ensureInfra(ctx context.Context, cc *profileCoreConfig) error {
	if cc.Port == 0 {
		port, err := common.FreePort()
		if err != nil {
			return fmt.Errorf("allocate turnable port: %w", err)
		}
		cc.Port = port
	}
	if cc.PubKey == "" || cc.PrivKey == "" {
		pub, priv, err := Keygen(ctx, p.cfg.TurnableBinPath)
		if err != nil {
			return err
		}
		cc.PubKey, cc.PrivKey = pub, priv
	}
	return nil
}

// applyLogicalDefaults parses the stored config, migrates pre-0.10 fields and fills defaults for
// everything that has one. RoutePort has no default — it depends on which local service this
// profile should reach.
func (p *Provisioner) applyLogicalDefaults(profile *models.Profile) (profileCoreConfig, error) {
	var cc profileCoreConfig
	var legacy legacyCoreConfig
	if profile.CoreConfig != "" {
		_ = json.Unmarshal([]byte(profile.CoreConfig), &cc)
		_ = json.Unmarshal([]byte(profile.CoreConfig), &legacy)
	}
	return normalize(cc, legacy, p.cfg.TurnableDefaultRouteHost)
}

func normalize(cc profileCoreConfig, legacy legacyCoreConfig, defaultRouteHost string) (profileCoreConfig, error) {
	if cc.RoutePort == 0 {
		return cc, fmt.Errorf("turnable profile requires route_port: which local port should this profile's traffic reach (e.g. your WireGuard or VLESS port)?")
	}
	if cc.RoutePort < 0 || cc.RoutePort > 65535 {
		return cc, fmt.Errorf("turnable route_port %d is out of range", cc.RoutePort)
	}

	if len(cc.Platforms) == 0 {
		// New profiles created via the API without platforms, and every profile saved before 0.10
		// (whose "vk.com" + call_id no longer exists): VK Teams is the one platform that works
		// without any client-side setup, unlike VK, which now needs an account on every client.
		cc.Platforms = []string{"vkteams"}
	}
	seen := make(map[string]bool, len(cc.Platforms))
	platforms := make([]string, 0, len(cc.Platforms))
	for _, id := range cc.Platforms {
		if _, ok := platformNames[id]; !ok {
			return cc, fmt.Errorf("unknown turnable platform %q (want vkteams or vk)", id)
		}
		if !seen[id] {
			seen[id] = true
			platforms = append(platforms, id)
		}
	}
	cc.Platforms = platforms

	if cc.Cloak == "" {
		// Pre-0.10 "proto" was the per-packet disguise; "none" maps over as is, srtp/dtls both
		// become srtp, the recommended cloak.
		if legacy.Proto == "none" {
			cc.Cloak = "none"
		} else {
			cc.Cloak = "srtp"
		}
	}
	switch cc.Cloak {
	case "srtp", "mask", "none":
	default:
		return cc, fmt.Errorf("unknown turnable cloak %q (want srtp, mask or none)", cc.Cloak)
	}

	if cc.Grace != "" {
		if d, err := time.ParseDuration(cc.Grace); err != nil || d <= 0 {
			return cc, fmt.Errorf("invalid turnable grace %q: want a positive duration like 30s or 5m", cc.Grace)
		}
	}

	if cc.Peers <= 0 {
		cc.Peers = 10
	}
	if cc.RouteAddr == "" {
		cc.RouteAddr = defaultRouteHost
	}
	if cc.RouteSocket == "" {
		// The form always sends it explicitly; this only matters when calling the API directly.
		cc.RouteSocket = "udp"
	}
	switch cc.RouteSocket {
	case "udp", "tcp":
	default:
		return cc, fmt.Errorf("unknown turnable route_socket %q (want udp or tcp)", cc.RouteSocket)
	}
	return cc, nil
}

func (p *Provisioner) writeAndStart(ctx context.Context, profile *models.Profile, cc profileCoreConfig, restart bool) (string, error) {
	if p.cfg.PublicIP == "" {
		return "", fmt.Errorf("public IP is not set: Turnable needs it as the gateway clients connect to (Settings → public IP)")
	}

	encoded, _ := json.Marshal(cc)
	profile.CoreConfig = string(encoded)

	data, err := json.MarshalIndent(renderServerFile(p.cfg, profile, cc), "", "  ")
	if err != nil {
		return "", err
	}
	configPath := p.configPath(profile.ExternalID)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		return "", err
	}

	// Generated before the process starts: it's also the check that the installed binary
	// understands this config format at all, which fails here with a readable error instead of
	// the process crash-looping.
	uri, err := GenerateClientURI(ctx, p.cfg.TurnableBinPath, configPath, profile.ExternalID)
	if err != nil {
		return "", err
	}

	sup, exists := p.supervisors[profile.ID]
	if !exists {
		sup = common.NewProcessSupervisor(fmt.Sprintf("turnable-%s", profile.ExternalID),
			p.cfg.TurnableBinPath, []string{"server", "-c", configPath}, p.dataDir)
		p.supervisors[profile.ID] = sup
	}

	var startErr error
	if restart || exists {
		startErr = sup.Restart()
	} else {
		startErr = sup.Start()
	}
	if startErr != nil {
		return "", fmt.Errorf("start turnable for profile %s: %w", profile.ExternalID, startErr)
	}

	return uri, nil
}

// renderServerFile builds the profile's server config: one server reachable through each of the
// profile's platforms (earlier = higher priority), one route to the local service, and the
// profile's ExternalID as the only user, explicitly allowed on both.
func renderServerFile(cfg *config.Config, profile *models.Profile, cc profileCoreConfig) serverFile {
	platforms := make(map[string]platformEntry, len(cc.Platforms))
	for i, id := range cc.Platforms {
		platforms[id] = platformEntryFor(id, cc.Peers, (len(cc.Platforms)-i)*10)
	}

	port := strconv.Itoa(cc.Port)
	return serverFile{
		Servers: map[string]serverEntry{
			serverID: {
				Provider:   providerID,
				Platforms:  platforms,
				PubKey:     cc.PubKey,
				PrivKey:    cc.PrivKey,
				ListenAddr: net.JoinHostPort(cfg.TurnableListenHost, port),
				Gateway:    net.JoinHostPort(cfg.PublicIP, port),
				Cloak:      cc.Cloak,
				Grace:      cc.Grace,
			},
		},
		Providers: map[string]providerEntry{
			providerID: {
				Type: "raw",
				Routes: map[string]routeEntry{
					routeID: {
						Target: net.JoinHostPort(cc.RouteAddr, strconv.Itoa(cc.RoutePort)),
						Socket: cc.RouteSocket,
						// The client config takes its display name from the route's, so it shows up
						// under the profile's name — same as the old URI's #fragment did.
						Name: profile.Name,
					},
				},
				Users: map[string]userEntry{
					profile.ExternalID: {
						Routes:  access{Allowed: []string{routeID}},
						Servers: map[string]access{serverID: {Allowed: cc.Platforms}},
					},
				},
			},
		},
	}
}

// platformEntryFor renders one platform entry. Both supported platforms keep their options in a
// section named after the platform ID, with "turn" as the only call mode that works.
func platformEntryFor(id string, peers, priority int) platformEntry {
	return platformEntry{
		"platform": id,
		id:         map[string]string{"type": "turn"},
		"turn":     map[string]int{"peers": peers},
		"name":     platformNames[id],
		"priority": priority,
	}
}

func (p *Provisioner) configPath(externalID string) string {
	return filepath.Join(p.dataDir, fmt.Sprintf("profile-%s.json", externalID))
}
