# Changelog

All notable changes to PaperMCDash will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.2.0-beta.52] - 2026-12-28

### Added

- Ask AI can search encrypted tick history by player or time, measure recurring spikes and check matching slow-tick profiles across Paper and dashboard restarts. Retention defaults to 90 days and can be set to 1–365 days.

## [0.2.0-beta.51] - 2026-12-28

### Changed

- Ask AI now gathers dashboard diagnostics, saved knowledge, past investigations and current page details automatically. Enter or Send starts the conversation immediately. Models can use read-only tools to investigate across dashboard sources and follow up on findings. File editor questions include the selection or current draft. Automatic investigation settings are unchanged.
- Streaming Responses requests now prefer WebSockets with HTTP fallback before dispatch. Chat replies show which transport was used.

## [0.2.0-beta.50] - 2026-12-26

### Added

- Optional hybrid tick sampling captures early runnable stacks and switches to detailed sampling at 30 ms by default or when the thread blocks or waits. Detailed mode remains the default and is recommended for investigations because hybrid can miss changes in a lock owner's stack during a single wait.
- The dashboard marks samples without lock information and reserves room for early and detailed evidence when sharing tick profiles with AI investigations.

### Changed

- The companion reads Linux bandwidth counters in bulk and refreshes cached network adapters on other platforms. The sampling interval and chart history are unchanged. No configuration changes are required.

## [0.2.0-beta.49] - 2026-12-23

### Changed

- Ask AI and investigations can wait up to one hour for a response. Live Pooler connections send a WebSocket ping every 15 seconds and stay available for 30 minutes between turns.

### Fixed

- The dashboard recognizes a final completion event when a provider closes the stream without a trailing blank line.
- Interrupted investigations preserve partial answers marked as incomplete and distinguish timeouts, dropped connections and missing completion events.

## [0.2.0-beta.48] - 2026-12-21

### Added

- Admins can dismiss stale plugin installs from pending updates and review them under **Dismissed attempts** without changing JARs or backups.

## [0.2.0-beta.47] - 2026-12-21

### Added

- Enable `spike-profiler` in the updated Paper companion to retain slow tick call paths, CPU, lock contention, GC pause overlap and nearby tick timings. Explore a flame graph and ask AI about a selected tick.
- Compare slow ticks with bundled Spark timing statistics and available background method samples without starting a manual profile.
- Opt in to automatic investigations for isolated or repeated tick spikes, with separate permission to share call paths.
- Simulate sustained lag from Investigations with a local detector check and an optional AI test, without changing gameplay or the automatic cooldown.

## [0.2.0-beta.46] - 2026-12-21

### Added

- Opt in to server knowledge suggestions from Ask AI replies and investigations. Review and edit proposed facts before saving shared notes.

## [0.2.0-beta.45] - 2026-12-21

### Fixed

- Allow interactive Ask AI requests to run for 30 minutes over HTTP or WebSocket, including silent reasoning time. Show interrupted text separately and identify provider output limits.
- Accept live Pooler replies that finish with `response.done` or contain text only in earlier events. Check advertised message limits and explain connection failures and provider rejections without exposing private error details.
- Keep Ask AI previews available when server notes, a profile or matching investigations are missing. Show which optional data was skipped before sending.

## [0.2.0-beta.44] - 2026-12-21

### Fixed

- Save the automatic investigation preference for server knowledge even when the notes are empty.

## [0.2.0-beta.43] - 2026-12-21

### Added

- Keep shared server notes and record investigation resolutions. Attach dated history to a question or opt into same-incident recall for automatic investigations.
- Use optional live Codex Pooler context for incremental follow-ups, manual compaction and reviewed reconnection. HTTP remains available for all providers.
- Save encrypted Ask AI conversations across pages, with automatic saving, rename, copy, deletion and retention controls. Each OIDC admin has a separate history. New chats start temporary.

## [0.2.0-beta.42] - 2026-12-21

### Added

- Stream Ask AI replies with elapsed time, Stop, and provider activity, summaries and token counts when available. Follow automatic investigations live on Ask AI and Investigations.
- Opt in to sharing recent sampled plugin and method names with automatic investigations under Ask AI → Provider settings.

### Changed

- Ask AI, automatic investigations and MCP distinguish individual tick peaks from rolling average MSPT. Dashboard chat can attach the selected graph range and a separate main-thread profile.
- Update the Paper companion for ten-second breakdowns of individual tick peaks and overruns across the last minute, plus JVM collection counters and runtime metrics.

## [0.2.0-beta.41] - 2026-12-20

### Added

- Queue up to four images per Ask AI question by pasting or choosing files. Enlarge thumbnails and remove individual images before sending.
- Choose a separate model and reasoning effort for automatic investigations and see those settings on each new report.

## [0.2.0-beta.40] - 2026-12-20

### Added

- Review the latest 25 encrypted AI investigations, ask follow-up questions, and compare health readings when marking a report resolved.
- Opt into automatic investigations for high heap usage, Paper crashes, startup failures, repeated plugin errors and MariaDB availability or connection pressure. Automatic requests share the existing hourly limit.
- Attach recent performance trends in Ask AI or read them through the new `performance_trend` MCP tool.
- Ask AI from the server console, plugin details, Plugins, Plugin sources, Repositories, Install history, Network, Database and Notifications. Choose which details to attach and review the preview before sending.

## [0.2.0-beta.39] - 2026-12-20

### Added

- Open Ask AI directly from Dashboard, Logs and Errors. The new attachment section separates optional server data, log excerpts, error details and editor text from model and reasoning settings.
- Eligible Discord Gateway recipients can acknowledge test messages and alerts, including heartbeat and plugin error DMs, without an active dashboard session.
- Paste a screenshot into Ask AI on the dashboard or in the file editor. Preview or remove it before sending to an image-capable model.
- Subscribe to whitelist denials under **Notifications → Players**. In **Logs**, filter live or archived logs to whitelist denials and click a username to copy it.

### Changed

- Model discovery now filters hidden and internal entries, including Codex Auto Review, in provider settings and all Ask AI panels.

## [0.2.0-beta.38] - 2026-12-20

### Added

- Ask AI conversations and investigation reports now render Markdown tables, headings, lists, links and code blocks.
- Choose a model and reasoning level directly in the dashboard and file editor Ask AI panels. Provider settings also include a model list and manual ID entry for the shared default.

## [0.2.0-beta.37] - 2026-12-20

### Added

- Enable `PPU_AI_ENABLED=true` with dashboard sign-in to use **Ask AI**. Choose Codex Pooler, another provider preset or a custom endpoint. Review the question and any attached health or plugin details before sending.
- Opt in to **Ask AI** in the file editor to discuss selected lines or an unsaved draft. Review suggested edits in the existing diff viewer and decide what to save.
- Enable automatic investigations for sustained low TPS or high MSPT. View the latest report and evidence in **Ask AI**, and subscribe to completion alerts in Notifications. Automatic requests are limited to one per hour.
- Set a separate `PPU_MCP_TOKEN` to connect desktop or hosted MCP clients over Streamable HTTP at `/mcp`. The two read-only tools provide aggregate health and plugin inventory with release candidates. MCP and dashboard AI are independently disabled by default.

## [0.2.0-beta.36] - 2026-12-20

### Added

- Review Paper builds and change notes from the Dashboard. Enable **Paper updates available** in Notifications for alerts about newer stable builds for your Minecraft version.
- Stage a verified Paper server JAR for manual installation. Staging checks the file size and SHA-256 and leaves the running server, startup script and plugin queue untouched. A restart alone will not install the staged copy.
- Set `PPU_PAPER_UPDATES=notify` if your startup script already downloads Paper, or `off` to disable checks. The default `stage` mode allows manual staging.
- The sidebar shows the installed Paper build alongside the Minecraft version on every tab. Update the companion JAR and restart Paper for automatic detection, or set `PPU_MINECRAFT` and `PPU_PAPER_JAR` to identify the server JAR on disk.

### Fixed

- Exact plugin JAR matches now show **Up to date** with the tracked release label even when the plugin descriptor reports an older version. Details keeps the original descriptor version visible. Identical files are excluded from update offers and alerts.

## [0.2.0-beta.35] - 2026-12-20

### Added

- Choose a time range or drag across a Dashboard, Network or Database chart to zoom in. Related graphs stay aligned while you inspect an interval. Choose **Live** to resume scrolling.
- Select a specific Jenkins JAR under **Plugins → Details → Track a source**. Download and queue it directly from the dashboard. If a later build is missing the selected variant, the dashboard flags it for review.
- The sidebar shows the live connection status. Pages use WebSockets for updates, reconnect automatically and fall back to HTTP when needed. Reverse proxies should forward WebSocket upgrades for `/api/live` and `/api/files/live`.

### Changed

- Charts scroll smoothly between readings, including slower file-based updates. Summary metrics still show the latest report. Reduced motion keeps charts in snapshot mode.
- Dashboard panels adjust to the available window height and remember manual choices. Choose **Fit to window** to restore automatic sizing.
- The Discord bot clears alert DMs after successful acknowledgements, snoozes, reminders and confirmed update actions. Cancelled or failed actions leave the alert available.
- Automatic scans detect changes to installed plugin JARs between scheduled checks.

## [0.2.0-beta.34] - 2026-12-20

### Fixed

- The sidebar shows the plugin count and configured Minecraft version on every tab. The Plugins page also fits narrow screens without sideways page scrolling.
- Ping and MSPT graphs follow the selected color scheme. Tick and database charts repaint when the theme changes, and heap and lag profile bars have clearer contrast.
- Tick readings and release totals keep consistent text colors across schemes. Dashboard links share the same styling, and Console no longer repeats the Logs shortcut beside Server log.

## [0.2.0-beta.33] - 2026-12-20

### Added

- Open **Errors** to group repeated errors and warnings in the current log or a selected archive. Search by source or exception, sort by count or time, and expand the latest example.
- Read server crash reports on the Errors page with the same access controls as Logs. Docker users can mount the crash-reports directory read-only and set `PPU_CRASH_REPORTS` to its container path.
- **Tick consistency** shows the last minute’s average, 95th and 99th percentiles, maximum, budget counts, percentage within budget and longest overrun streak. Tooltips explain each reading. Update the companion JAR and restart Paper to enable the panel.
- Sort dashboard tables by column and keep the selected order during live updates.

### Changed

- Collapse dashboard panels independently. Detailed panels start closed on small screens, and the browser remembers your choices. Find pending updates and rollback controls in **Install history** and MariaDB metrics in **Database**.
- Live tick colors consider TPS, processing time and repeated overruns together so isolated spikes can stay green.

### Fixed

- Tick bars keep a consistent width while scrolling. When several ticks share a 50 ms slot, the tallest stays visible.

## [0.2.0-beta.32] - 2026-12-19

### Changed

- Network → Plugin sockets now shows how SQL traffic was matched to a plugin. The companion checks plugin packages and class loaders, recognizes relocated MySQL and MariaDB drivers, and labels matches based on pool or worker names as estimates.
- SQL traffic with missing or conflicting ownership clues stays under Unattributed · SQL. Update the dashboard and companion together and restart Paper. Existing `plugin-sockets` settings carry over.

## [0.2.0-beta.31] - 2026-12-19

### Added

- Reload companion settings with `/dashreload` or `/papermcdash reload`. Both commands require `papermcdash.reload`, granted to operators by default. Replacing the companion JAR still requires a Paper restart.
- The companion now checks `config-version` on startup and reload. It backs up older or incomplete configurations before adding missing defaults and preserves existing values and extra keys. Invalid or newer configurations are left untouched, and a failed reload keeps the previous settings active.

## [0.2.0-beta.30] - 2026-12-19

### Added

- The Network page shows host bandwidth, a stacked graph of Minecraft packet types, and per-player rates and session totals. Player and plugin details require roster access. Update the companion JAR and restart Paper to enable these details.
- Inspect plugin messaging traffic by player and channel, including VoxyServerSide’s `lss:` channels.
- Optional JVM socket monitoring estimates traffic from BlueMap’s built-in web server and other identifiable plugin, HTTP and database connections. Set `plugin-sockets: true` in `plugins/PaperMCDash/config.yml` and restart Paper. This adds recording overhead and is disabled by default.

### Fixed

- Bedrock ping now uses the client’s connection to local Geyser when available. Missing readings for identified Bedrock players appear as unavailable and no longer lower the average or affect latency alerts.

## [0.2.0-beta.29] - 2026-12-18

### Added

- Server health now graphs incoming and outgoing bandwidth on the Paper host or container over the last two minutes. Update the companion JAR and restart Paper to enable the graph.

### Changed

- Live tick duration playback runs about one second behind the feed so individual ticks scroll into view between updates. The reading above the graph follows the newest visible bar.
- Health and database graphs show their time ranges. The MSPT card identifies its five-second average, and Plan history explains the delay since the latest recorded minute.

### Fixed

- Overlapping tick reports and spacing based on tick timestamps reduce random gaps in the duration graph while keeping server stalls visible.

## [0.2.0-beta.28] - 2026-12-18

### Added

- Compare database load with sampled Paper tick times, CPU, heap, ping, Plan counts and completed profiles. Optionally include installed plugins and selected settings for version-specific AI recommendations.
- Collect optional per-database statement totals and mean timings with column-level Performance Schema access.
- Export MariaDB diagnostics from Performance analysis as an AI-ready JSON handoff, structured JSON, offline HTML or CSV. Reports hide database names by default.
- Analysis now includes companion tick readings, schema storage, MariaDB version, connection peaks, scans, joins, temporary tables and dirty pages when available.

## [0.2.0-beta.27] - 2026-12-18

### Added

- Database performance analysis with 7-day and 30-day trends, observed configuration changes, optional statement timing, workload summaries and matched before-and-after comparisons.
- Admin-only per-database inventory and 24-hour graphs for storage, tables, estimated rows and optional MariaDB table I/O.

## [0.2.0-beta.26] - 2026-12-18

### Added

- Database sidebar page with 24 hours of local MariaDB history, interactive graphs and read-only maintenance suggestions.

### Fixed

- Restored spacing between MariaDB health and the dashboard release filters.
- MariaDB health checks explain connection and status errors without exposing raw driver messages. Missing InnoDB counters no longer hide other readings.

## [0.2.0-beta.25] - 2026-12-18

### Added

- Optional monitoring for one shared MariaDB instance, with dashboard metrics, health alerts, TPS/MSPT context and an admin-only Discord `/database` command.
- Discord admins can confirm `/fwhitelist add` and `/fwhitelist remove` for Bedrock players through RCON or the updated tmux bridge.

## [0.2.0-beta.24] - 2026-12-18

### Added

- Optional Discord Gateway with guild commands, interactive DM alerts, per-recipient snoozing, update reminders and a live status channel.
- Link Discord in Notifications with a five-minute code, `/link` and dashboard confirmation. Commands respect dashboard roles and optional Discord ID and role restrictions. Unlinking revokes access and clears that DM subscription.
- The Discord bot follows Paper's status and rotates player counts, tick performance and pending updates every 30 seconds. It stays connected while appearing offline.
- Player activity, startup and shutdown, restart countdown, repeated plugin error, memory, latency, disk and daily or weekly health notifications.
- Restricted tmux bridge commands and manual 30-second companion profiles. Update the bridge for the new console actions and the companion for long captures and first-join reporting.

## [0.2.0-beta.23] - 2026-12-18

### Fixed

- Discord requests identify the dashboard to Discord. Failed bot DMs now show which step failed, the HTTP status and Discord error code when available, and troubleshooting guidance.

## [0.2.0-beta.22] - 2026-12-18

### Added

- Opt into server crash and recovery notifications for each destination. The dashboard checks Paper's live log for fatal errors and watchdog timeouts and includes recent companion readings when available.

## [0.2.0-beta.21] - 2026-12-18

### Added

- Send personal alerts by Discord bot DM with a separate event selection from channel webhooks. Set `PPU_DISCORD_BOT_TOKEN` in the dashboard environment to enable it.
- Discover public GitHub repositories from plugin names and JAR metadata. Plugin details explain which owner information matched and flag suggestions with unverified authors.

### Fixed

- GitLab access denials during public plugin discovery no longer block unrelated project release checks. Public searches can retry without a rejected token. Repositories shows all lookup issues and distinguishes access denials, rate limits and browser challenges.

## [0.2.0-beta.20] - 2026-12-18

### Added

- Per-user Telegram bot and ntfy.sh push alerts, plus optional SMS through an Android gateway with an administrator-approved recipient list.

### Changed

- Email notifications now require container configuration via `PPU_SMTP_HOST` and `PPU_SMTP_FROM`, with optional port and credentials. The email panel is hidden until configured. Recipient and notification choices save automatically.

### Fixed

- Jenkins jobs with multiple JAR variants now prefer a unique installed filename match. The Plugins page shows the verified build number beside the installed version and removes matching builds from the update list.

## [0.2.0-beta.19] - 2026-12-18

### Added

- **View players** in Server health opens a live, searchable list of names, individual pings and average-ping exclusions. Requires the updated companion.
- Hover over a server health graph or focus it with Tab to see its time window, units and how to interpret it. Press Escape to dismiss the tooltip.
- Optional Plan history in Server health and TPS/MSPT alerts. Compare the last recorded minute with the preceding hour for peak players, entities, loaded chunks and TPS.
- File admins can drag files and folders to another folder within the same file root.
- Live tick chart, rolling TPS and MSPT statistics, system and JVM CPU readings, and a heap gauge. The companion streams to the dashboard with automatic file fallback. Replace the companion JAR and restart Paper.
- LAN players are excluded from average ping by default and still count toward the online total. Set `exclude-lan-ping: false` in the companion configuration to include them.

## [0.2.0-beta.18] - 2026-12-17

### Added

- PaperMCDash Companion can automatically sample the Paper main thread during slowdowns or on demand with `dashprofile`. Server health and overlapping TPS/MSPT alerts show plugin and method counts. Replace the companion JAR and restart Paper to enable profiling.
- Personal Discord webhook and SMTP email notifications with separate event selections, test messages and delivery status. Alerts cover plugin checks, installation results, server performance, companion connectivity, empty servers and scheduled restarts.
- Independent low TPS and high MSPT alerts include incident duration, worst readings, player count, average ping, heap usage, uptime and recovery details.

### Fixed

- Padded version numbers such as mcMMO’s `2.3.003` and plugin-prefixed titles such as `MyCommand v5.7.5` now compare correctly in the dashboard and update notifications.

## [0.2.0-beta.17] - 2026-12-17

### Added

- Track public Jenkins jobs and direct JAR downloads from plugin details. Saved Jenkins and JAR publisher links are recognized automatically. SHA-256 comparisons distinguish snapshot builds with identical version labels.
- The file editor supports Shell (sh) and Bash with syntax highlighting, live syntax checks and Bash shebang detection for `.sh` files.

## [0.2.0-beta.16] - 2026-12-17

### Changed

- SpigotMC discovery searches up to 100 listings and compares titles, project websites, authors and Java packages. The official mcMMO resource is suggested when the plugin name and Java entry point match. Existing source choices are preserved.

## [0.2.0-beta.15] - 2026-12-17

### Added

- Combine log filters with **Match all** or **Match any**. Compare messages, full lines, plugin tags and levels using exact matches, wildcard patterns, prefixes, suffixes or their opposites.
- Premium SpigotMC updates link to the resource in your browser. Drop the purchased JAR on its dashboard row or choose it from disk. PaperMCDash checks the plugin name and version, then asks for confirmation before backing up and queuing the update.

## [0.2.0-beta.14] - 2026-12-17

### Added

- Dashboard now opens with plugin updates and server health. Select a row on Plugins or Repositories to inspect details and manage sources or credentials in a side panel.
- The Logs page lists the live Paper log and dated archives with severity highlighting, full-file search, level filters and custom text exclusions.
- Use **Unstage** to withdraw a staged update or cancel a queued update or rollback before Paper applies it. Installed JARs and backups are preserved.

### Fixed

- Version comparisons ignore a leading `v` or `V` on numeric release tags, so `1.4` and `v1.4` no longer trigger an update review.
- The dashboard no longer offers older semantic versions for review. For example, RustBeds 1.12.1-SNAPSHOT is newer than 1.12.0 and can still upgrade to 1.12.1.

## [0.2.0-beta.13] - 2026-12-16

### Added

- Search verified installs and rollbacks in **Install history**. They leave **Updates** after 14 days. Pending, unconfirmed and failed attempts stay visible.

### Fixed

- Installed updates now leave the eligible list automatically when Paper applies the JAR. The dashboard also refreshes the inventory after a rollback.

## [0.2.0-beta.12] - 2026-12-16

### Added

- The optional PaperMCDash companion reports players, average ping, TPS, MSPT, heap use and uptime. Dashboard and Updates stream readings over WebSockets with automatic reconnection and HTTP fallback.
- **Restart when empty** waits for 30 seconds without players and resets on join. Install the companion and update the native terminal bridge to schedule or cancel from Dashboard or Updates.

### Changed

- Single and bulk updates now queue verified JARs for the next Paper restart as part of staging. JARs that need review prompt for approval immediately.

### Fixed

- The file editor uses a white cursor in dark themes.

## [0.2.0-beta.11] - 2026-12-16

### Added

- Select multiple compatible releases with a single direct JAR download and stage them together. Each staged JAR still needs individual approval before it goes into Paper's restart queue.

### Changed

- The Updates dashboard now shows available, review and skipped releases together. Filter by status or provider, search by plugin or version, and compare installed and proposed versions side by side.
- Review releases in a side panel and follow staged or queued updates directly to their history entries. Incomplete checks now name the affected providers.

## [0.2.0-beta.10] - 2026-12-15

### Changed

- The Docker image now runs as `1000:1000` by default. **Before upgrading** from `100:101` or root, [update ownership of the dashboard data volume](https://github.com/Crosis47/PaperMCDash#file-ownership-on-linux) so the dashboard can still write to its database. The Compose example supports other IDs through `PAPER_USER`.

## [0.2.0-beta.9] - 2026-12-13

### Added

- The source checkout includes `tools/setup-console.py` to preview and apply console setup on a Linux Docker host.

### Fixed

- Resizing the live console on smaller screens keeps the prompt visible without adding a second scrollbar around the terminal.

## [0.2.0-beta.8] - 2026-12-13

### Fixed

- The live console fits the available browser space and stays connected when SSH users resize tmux. Update the host bridge as well as the dashboard to enable automatic sizing.

## [0.2.0-beta.7] - 2026-12-13

### Added

- Log history shows the first and last timestamps for each visible archive, including compressed logs.

### Fixed

- Opening Updates, Sources, Console, or Files displays the selected page immediately without flashing the Dashboard.
- Saved themes apply before the first render, and dialog backdrops dim the selected theme without a green tint.
- Close icons are centered in their buttons.
- Files identifies read-only mounts and explains how to enable uploads to Plugins/update.

## [0.2.0-beta.6] - 2026-12-13

### Added

- Right-click files and folders for actions. Admins can rename with **F2**, copy and paste with **Ctrl+C** and **Ctrl+V**, and press **Delete** to confirm permanent deletion of a file or empty folder.
- Use **Save as…** in supported browsers to choose a local destination when desktop drag and drop is unavailable.

### Changed

- The file manager fills the available window space and resizes with the browser. The folder tree and file list scroll independently.

### Fixed

- YAML comments and values keep their highlighting when opening or reopening a file.
- The editor remains visible and scrollable when a browser blocks generated styles.
- Scrollbars leave room for rounded corners on dialogs, tables, and previews.

## [0.2.0-beta.5] - 2026-12-13

### Added

- Open **Console → Log history** to browse dated Paper logs, including compressed `.log.gz` archives, even while the server is stopped. Filter by date or filename and page through large logs with console colors and warning highlights.
- Log history uses the directory containing `PPU_CONSOLE_LOG`. Existing deployments that mount the full logs directory need no Compose changes.

## [0.2.0-beta.4] - 2026-12-13

### Added

- Console admins can install a missing or unreachable Paper terminal bridge and update an older bridge to match the dashboard release. The host verifies the download checksum and checks the control socket after restarting the bridge.
- Download the one-time Linux host installer from the Console dialog. Set the launcher path to enable Start while Paper is offline. [Host setup](https://github.com/Crosis47/PaperMCDash/blob/v0.2.0-beta.4/README.md#install-or-update-the-bridge-from-console)

## [0.2.0-beta.3] - 2026-12-13

### Added

- The Console now shows Paper's process status and provides Start, Restart and Stop controls even when the browser terminal is disconnected.
- Restart sends an UltimateAutoRestart command with an editable interval and reason. Set defaults with `PPU_RESTART_INTERVAL` and `PPU_RESTART_REASON`.
- Linux release assets now include the host bridge for amd64 and arm64. Install the matching `papermcdash-terminal` binary as `/usr/local/bin/paper-terminal` and update the service to enable controls. Set `PAPER_START_SCRIPT` to your detached tmux launcher for Start. [Server setup](https://github.com/Crosis47/PaperMCDash/blob/v0.2.0-beta.3/README.md#server-controls-and-ultimateautorestart)

## [0.2.0-beta.2] - 2026-12-13

### Added

- Drop multiple files into the file manager or onto a specific folder to upload them. Drag a file onto **Download** or out to the desktop in supported browsers.

## [0.2.0-beta.1] - 2026-12-13

### Added

- Pull prebuilt PaperMCDash images from GitHub Container Registry on Linux amd64 and arm64. Set `PAPERMCDASH_TAG` to pin a version or follow the `beta` channel in Docker Compose.

### Fixed

- Preserve 24-bit text and background colors in the live Paper terminal and after reconnecting.

## [0.2.0-beta] - 2026-12-13

### Changed

- Keep dashboard and file admin sessions active across OIDC token expiry and browser restarts. Use **Sign out** to end a session.

## [0.1.0-beta] - 2026-12-13

### Added

- Inspect Paper plugin JARs, flag duplicates, and match installed files to upstream releases.
- Review source suggestions, save provider credentials, and compare available versions with the configured Minecraft version.
- Stage updates, queue replacements for the next restart, verify startup results, and roll back to a saved JAR.
- Follow Paper logs and run commands through RCON.
- Browse configured server directories, upload files, and edit YAML with conflict detection.
- Sign in through OpenID Connect, including Authentik, with viewer and admin access by subject or group.
- Customize the dashboard name, logo, accent, and browser appearance.

[Unreleased]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.52...HEAD
[0.2.0-beta.52]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.51...v0.2.0-beta.52
[0.2.0-beta.51]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.50...v0.2.0-beta.51
[0.2.0-beta.50]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.49...v0.2.0-beta.50
[0.2.0-beta.49]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.48...v0.2.0-beta.49
[0.2.0-beta.48]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.47...v0.2.0-beta.48
[0.2.0-beta.47]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.46...v0.2.0-beta.47
[0.2.0-beta.46]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.45...v0.2.0-beta.46
[0.2.0-beta.45]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.44...v0.2.0-beta.45
[0.2.0-beta.44]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.43...v0.2.0-beta.44
[0.2.0-beta.43]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.42...v0.2.0-beta.43
[0.2.0-beta.42]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.41...v0.2.0-beta.42
[0.2.0-beta.41]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.40...v0.2.0-beta.41
[0.2.0-beta.40]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.39...v0.2.0-beta.40
[0.2.0-beta.39]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.38...v0.2.0-beta.39
[0.2.0-beta.38]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.37...v0.2.0-beta.38
[0.2.0-beta.37]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.36...v0.2.0-beta.37
[0.2.0-beta.36]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.35...v0.2.0-beta.36
[0.2.0-beta.35]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.34...v0.2.0-beta.35
[0.2.0-beta.34]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.33...v0.2.0-beta.34
[0.2.0-beta.33]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.32...v0.2.0-beta.33
[0.2.0-beta.32]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.31...v0.2.0-beta.32
[0.2.0-beta.31]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.30...v0.2.0-beta.31
[0.2.0-beta.30]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.29...v0.2.0-beta.30
[0.2.0-beta.29]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.28...v0.2.0-beta.29
[0.2.0-beta.28]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.27...v0.2.0-beta.28
[0.2.0-beta.27]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.26...v0.2.0-beta.27
[0.2.0-beta.26]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.25...v0.2.0-beta.26
[0.2.0-beta.25]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.24...v0.2.0-beta.25
[0.2.0-beta.24]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.23...v0.2.0-beta.24
[0.2.0-beta.23]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.22...v0.2.0-beta.23
[0.2.0-beta.22]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.21...v0.2.0-beta.22
[0.2.0-beta.21]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.20...v0.2.0-beta.21
[0.2.0-beta.20]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.19...v0.2.0-beta.20
[0.2.0-beta.19]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.18...v0.2.0-beta.19
[0.2.0-beta.18]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.17...v0.2.0-beta.18
[0.2.0-beta.17]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.16...v0.2.0-beta.17
[0.2.0-beta.16]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.15...v0.2.0-beta.16
[0.2.0-beta.15]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.14...v0.2.0-beta.15
[0.2.0-beta.14]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.13...v0.2.0-beta.14
[0.2.0-beta.13]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.12...v0.2.0-beta.13
[0.2.0-beta.12]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.11...v0.2.0-beta.12
[0.2.0-beta.11]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.10...v0.2.0-beta.11
[0.2.0-beta.10]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.9...v0.2.0-beta.10
[0.2.0-beta.9]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.8...v0.2.0-beta.9
[0.2.0-beta.8]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.7...v0.2.0-beta.8
[0.2.0-beta.7]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.6...v0.2.0-beta.7
[0.2.0-beta.6]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.5...v0.2.0-beta.6
[0.2.0-beta.5]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.4...v0.2.0-beta.5
[0.2.0-beta.4]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.3...v0.2.0-beta.4
[0.2.0-beta.3]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.2...v0.2.0-beta.3
[0.2.0-beta.2]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta.1...v0.2.0-beta.2
[0.2.0-beta.1]: https://github.com/Crosis47/PaperMCDash/compare/v0.2.0-beta...v0.2.0-beta.1
[0.2.0-beta]: https://github.com/Crosis47/PaperMCDash/compare/v0.1.0-beta...v0.2.0-beta
[0.1.0-beta]: https://github.com/Crosis47/PaperMCDash/releases/tag/v0.1.0-beta
