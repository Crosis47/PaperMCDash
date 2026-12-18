package main

import (
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Only exact paths and bounded numeric/boolean values can enter a settings snapshot.
type settingSource struct {
	path string
	keys string
}

var paperReportFiles = []settingSource{
	{"server.properties", "view-distance simulation-distance max-players entity-broadcast-range-percentage network-compression-threshold sync-chunk-writes max-tick-time"},
	{"bukkit.yml", "spawn-limits.monsters spawn-limits.animals ticks-per.monster-spawns ticks-per.animal-spawns ticks-per.autosave"},
	{"spigot.yml", "world-settings.default.entity-activation-range.animals world-settings.default.entity-activation-range.monsters world-settings.default.entity-activation-range.villagers world-settings.default.entity-activation-range.misc world-settings.default.merge-radius.item world-settings.default.merge-radius.exp world-settings.default.mob-spawn-range"},
	{"config/paper-global.yml", "chunk-system.io-threads chunk-system.worker-threads chunk-loading-basic.player-max-chunk-send-rate chunk-loading-basic.player-max-chunk-load-rate chunk-loading-basic.player-max-chunk-generate-rate"},
	{"config/paper-world-defaults.yml", "chunks.max-auto-save-chunks-per-tick chunks.delay-chunk-unloads-by entities.spawning.per-player-mob-spawns tick-rates.mob-spawner tick-rates.grass-spread"},
}
var pluginReportFiles = []settingSource{
	{"LuckPerms/config.yml", "data.pool-settings.maximum-pool-size data.pool-settings.minimum-idle data.pool-settings.maximum-lifetime data.pool-settings.connection-timeout sync-minutes"},
	{"CoreProtect/config.yml", "mysql-hikaricp-pool-size maximum-radius default-radius"},
	{"Geyser-Spigot/config.yml", "mtu compression-level cache-images"},
	{"Plan/config.yml", "Data_gathering.Player_AFK_threshold Data_gathering.Ping_player_addresses"},
	{"BlueMap/core.conf", "render-thread-count"},
}
var settingValue = regexp.MustCompile(`^(?:true|false|default|disabled|auto|-?[0-9]{1,9}(?:\.[0-9]{1,6})?(?:ms|[smht])?)$`)
var reportIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.+()-][A-Za-z0-9_.+() -]{0,87}$`)

func reportSettings(directory string, sources []settingSource) map[string]string {
	result := map[string]string{}
	if directory == "" {
		return result
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return result
	}
	defer root.Close()
	const limit = 512 << 10
	for _, src := range sources {
		info, err := root.Lstat(src.path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
			continue
		}
		f, err := root.Open(src.path)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		f.Close()
		if err != nil || len(data) > limit {
			continue
		}
		allowed := strings.Fields(src.keys)
		values := map[string]string{}
		if strings.HasSuffix(src.path, ".yml") {
			var doc yaml.Node
			if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) != 1 {
				continue
			}
			for _, key := range allowed {
				node := doc.Content[0]
				for _, segment := range strings.Split(key, ".") {
					if node.Kind != yaml.MappingNode {
						node = nil
						break
					}
					var found *yaml.Node
					for i := 0; i+1 < len(node.Content); i += 2 {
						if node.Content[i].Value == segment {
							found = node.Content[i+1]
							break
						}
					}
					node = found
					if node == nil {
						break
					}
				}
				if node != nil && node.Kind == yaml.ScalarNode {
					values[key] = node.Value
				}
			}
		} else {
			for _, line := range strings.Split(string(data), "\n") {
				key, val, ok := strings.Cut(strings.SplitN(line, "#", 2)[0], "=")
				if ok {
					values[strings.TrimSpace(key)] = strings.TrimSpace(val)
				}
			}
		}
		for _, key := range allowed {
			if v := values[key]; settingValue.MatchString(v) {
				result[src.path+" / "+key] = v
			}
		}
	}
	return result
}

type diagnosticPlugin struct{ Name, Version string }

func (app *dashboard) diagnosticContext(w http.ResponseWriter, r *http.Request) {
	app.mu.Lock()
	directory, mc := app.state.Directory, app.state.Minecraft
	plugins := []diagnosticPlugin{}
	for _, p := range app.state.Plugins {
		if !reportIdentifier.MatchString(p.Name) {
			continue
		}
		v := p.Version
		if !reportIdentifier.MatchString(v) {
			v = ""
		}
		plugins = append(plugins, diagnosticPlugin{p.Name, v})
	}
	app.mu.Unlock()
	if !minecraftVersion.MatchString(mc) {
		mc = ""
	}
	result := map[string]any{"capturedUTC": time.Now().UTC(), "minecraft": mc, "installedJars": plugins,
		"paperSettings":  reportSettings(os.Getenv("PPU_REPORT_SERVER_DIR"), paperReportFiles),
		"pluginSettings": reportSettings(directory, pluginReportFiles)}
	if app.console != nil {
		if h, err := app.console.currentHealth(); err == nil && h.Live {
			if minecraftVersion.MatchString(h.Minecraft) {
				result["minecraft"] = h.Minecraft
			}
			result["maxHeapBytes"] = h.MaxHeap
			result["capacity"] = h.Capacity
		}
	}
	writeJSON(w, 200, result)
}

type tickEvidence struct {
	PeakHeap, MaxHeap                            int64
	MaxMSPT, MinTPS, MaxTick                     float64
	CPU, Process, Ping, Entities, Chunks         float64
	CPUCount, ProcessCount, PingCount, PlanCount int
}
type sampledProfile struct {
	End     int64
	Samples int
	Hits    map[string]int
}

func (b *analysisBucket) addMinecraft(h healthReport) {
	p := h.Samples[len(h.Samples)-1]
	if b.Minecraft == nil {
		b.Minecraft = &tickEvidence{MinTPS: p.TPS}
	}
	e := b.Minecraft
	e.PeakHeap = max(e.PeakHeap, p.Heap)
	e.MaxHeap = h.MaxHeap
	e.MinTPS = min(e.MinTPS, p.TPS)
	e.MaxMSPT = max(e.MaxMSPT, p.MSPT)
	if p.Ping != nil {
		e.Ping += *p.Ping
		e.PingCount++
	}
	if plan := h.Plan; plan != nil && p.Time-plan.Time <= 120000 {
		e.Entities += plan.Entities
		e.Chunks += plan.Chunks
		e.PlanCount++
	}
	if stats := h.Stats; stats != nil {
		if stats.CPU != nil {
			e.CPU += *stats.CPU
			e.CPUCount++
		}
		if stats.Process != nil {
			e.Process += *stats.Process
			e.ProcessCount++
		}
		for _, window := range stats.Windows {
			if window.Seconds == 60 {
				e.MaxTick = max(e.MaxTick, window.Max)
			}
		}
	}
	profile := h.Profile
	if profile == nil || profile.Running || profile.Samples == 0 || profile.End < b.Time-60000 || profile.End > b.Last+3000 {
		return
	}
	if len(b.Profiles) > 0 && b.Profiles[len(b.Profiles)-1].End >= profile.End {
		return
	}
	s := sampledProfile{profile.End, profile.Samples, map[string]int{}}
	for _, entry := range profile.Top {
		if reportIdentifier.MatchString(entry.Plugin) {
			s.Hits[entry.Plugin] += entry.Hits
		}
	}
	b.Profiles = append(b.Profiles, s)
}
