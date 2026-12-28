# PaperMCDash roadmap

PaperMCDash is a separate web dashboard for inspecting Paper plugins, choosing where to get updates, and managing those updates through a restart. It can read the installed inventory while Paper is stopped.

## Already in place

### Dashboard and navigation

- Use the left sidebar to switch between **Dashboard**, **Updates**, **Sources**, **Console**, and **Files**, and open **Settings**. On narrow screens the same navigation opens from a single menu button.
- The dashboard lists each installed JAR, its declared plugin name, author, version, source, and release status. **Details** shows the plugin description, dependencies, file information, and checksums. Scans flag duplicate plugin names and invalid JARs.
- Run a scan on demand or on the configured interval. Offline scans still read JAR metadata and saved choices. Online scans also check upstream sources and releases for the configured Minecraft version.

### Source review and provider access

- Review unresolved plugins and alternate providers on **Sources**. Suggestions come from JAR metadata, publisher links, and provider searches. Exact matches compare the installed JAR's checksum with a published artifact and can identify renamed files.
- One source drives update decisions. A saved manual choice takes priority, otherwise the updater uses its primary exact match when available. Other exact matches remain visible as alternatives. An admin can also mark a plugin as locally managed.
- Provider failures keep the successful scan results visible. The source review shows the affected provider or repository, the reason and HTTP status when available, and whether a key or token is required, may help, or was already in use. Rate limits show a countdown when the provider supplies a retry time. After the countdown passes, another check determines whether the provider is accepting requests.
- **Settings → Source credentials** links to key or token creation for Modrinth, Hangar, GitHub, GitLab.com, Codeberg, and CurseForge. Saved credentials take effect on the next scan and can override environment settings.

### Update review

- **Updates** lists verified newer releases from tracked sources. **Needs review** surfaces tracked releases with uncertain version or compatibility information. Show the latest compatible release and the newest published release separately when they differ. Keep newer releases visible with **Compatibility unknown** or **Minecraft version not listed** where appropriate.
- **Review update** compares the installed and proposed versions, shows Minecraft compatibility, publication date, source evidence, and the installed JAR's dependencies when available. Open the version-specific release notes when the provider offers them, or use the available upstream page. Download a JAR directly when the eligible release has a direct link.
- Skip or restore a particular upstream version. Skipped versions are saved per server inventory and release. The direct download opens in the browser.

### Interactive console

- Read Paper's configured `latest.log` and follow the replacement file after rotation and restart. Mount the log directory read-only for Docker deployments.
- Configure RCON separately to give authenticated admins an interactive command box and show replies. The log view continues to show startup and ongoing messages independently of the RCON connection. This console workflow runs without a companion Paper plugin.

### Deployment branding

- Configure a display name, a logo from a read-only mounted file, and an accent color at startup. Deployments can use independent branding with the same container image. The name and logo appear in the sidebar, mobile header, and browser tab.
- Use the PaperMCDash name, icon, and colors by default. A missing or invalid logo or an invalid accent uses the corresponding default and identifies the setting in the startup log. See the [Compose example](README.md#deployment-branding).

### Stage, queue, and roll back updates

1. **Review.** Show the source, release notes, current and proposed versions, compatibility, exact artifact, and destination. Keep uncertain releases reviewable and require an explicit decision before queuing one.
2. **Stage.** Download into updater-owned storage such as `data/staging/`. Verify any published checksum and inspect the JAR's plugin identity and platform. For manual or paid downloads, accept an admin-supplied JAR and run the same checks.
3. **Queue.** Automatically queue verified JARs as part of staging and ask for approval inline when review is required. Keep the installed JAR and its hash in the updater's backup storage before placing the approved replacement in Paper's configured update folder, which defaults to `plugins/update/`. The first version lets the admin restart Paper normally. In Docker, support a narrow writable mount for the update folder alongside read-only inventory and log mounts.
4. **Verify.** Check the installed JAR's hash after restart. Tie console evidence to the first startup after the replacement was queued and show whether the expected version enabled, Paper reported a load or enable failure, or the outcome remains unconfirmed. Show the relevant log lines and keep reading startup output while RCON reconnects.
5. **Roll back.** Record the original and replacement artifacts, update attempt, and restart outcome. Allow an admin to queue the previous JAR from the history. Plan separate recovery for config or data migrations that a JAR rollback cannot reverse.

The dashboard downloads direct artifacts from supported providers or accepts manual JARs through update review and plugin details. Repository releases with multiple eligible artifacts offer a JAR picker. The Paper 26.3 pilot used a renamed copy from the supplied archive to update LuckPerms from 5.5.88 to 5.5.95, verify startup, and restore 5.5.88 byte for byte.

### Server file manager

- Browse configured server directories, see file sizes and modification times, preview UTF-8 text, and download files. Symlinks and special files are skipped.
- Sign in with OIDC as a configured file admin to upload files or edit YAML. Review the destination before replacing an existing file. If it changes during confirmation, review it again.
- Validate YAML before saving and retain comments and formatting. Reload the file if another process changed it after the editor opened. See the [Files setup](README.md#server-files).

### OIDC login and authorization

- Use dashboard-wide OIDC sign-in with a branded login page and HTTPS callback. See the [Authentik setup](README.md#openid-connect-with-authentik).
- Map OIDC subjects or groups to viewer and admin roles. Dashboard and API authorization covers source credentials, update approvals, RCON, and server files.

## Planned milestones

### AI assistant and investigations

1. **Stream responses and activity (implemented in v0.2.0-beta.42).** Every Ask AI panel shows partial answers, elapsed time and Stop. Provider summaries, reported tool activity and token usage appear when available. Automatic investigations have a live progress view.
2. **Save conversations locally (implemented in v0.2.0-beta.43).** Optional encrypted SQLite history supports named chats, resume across pages, rename, copy, delete and retention controls. OIDC accounts have separate histories. Shared admin logins share history. Screenshots and attachments are excluded.
3. **Reduce repeated context (implemented in v0.2.0-beta.43).** Opt-in native Codex Pooler WebSocket follow-ups reuse the original connection. Manual compaction and reviewed reconnection are available alongside HTTP.
4. **Remember server context (implemented in v0.2.0-beta.43).** Editable server knowledge, resolution notes and dated investigation recall are available in Ask AI. Automatic checks have separate sharing controls.
5. **Expand troubleshooting.** Interactive chat now uses bounded read-only dashboard tools and shows what it checked. Separately enabled web research with citations remains planned. Require approval before changing server state.

### Optional PostgreSQL storage

Keep SQLite as the default. The AI milestones above can ship independently of PostgreSQL.

- Introduce a shared storage interface, then support an external PostgreSQL server or a bundled Compose service with a persistent volume, internal networking and no published database port by default. Keep MariaDB monitoring independent.
- Add versioned schema upgrades, backup and restore, and a verified SQLite migration that preserves encrypted records and user ownership. Test rollback before offering migration.
- Bundle pgvector with the optional service. Enable semantic search separately after verifying embedding provider support. Apply the same access, deletion and retention rules to embeddings as to their source records.

### Release policy and batch planning

- Let admins pin a version and opt into prereleases or CI builds per plugin. Stable release selection remains the default.
- Use dependency metadata to warn about missing requirements and propose groups of plugins that need to update together. Review the full set and its individual artifacts before queuing a batch.
- Add a **Plan Minecraft upgrade** view for a proposed target version. Show which plugins have compatible releases, which need a replacement, and which have insufficient compatibility information and need testing.

### Multi-server rollout

- Give each server its own inventory, tracked sources, update history, and policy. Compare versions across servers to see drift.
- Promote a batch tested on one server to another using the same artifact hashes. Tie promotion to the staging and post-restart verification workflow.
- Include rollouts that need attention in [per-user notifications](#per-user-notification-agents).

### Per-user notification agents

- Add notification settings to each signed-in user's account. Let users choose their destinations, which servers and events to follow, and whether to receive immediate alerts or a digest. Send events only for servers the user can access.
- Start with **Discord webhooks** and **SMTP email**. Users can add a Discord webhook or choose an email recipient. An admin configures the shared SMTP relay. Keep webhook URLs and SMTP credentials out of messages and delivery logs.
- Start with newly available plugin updates. Add staging, verification, and rollback failures as those workflows become available. Deduplicate release alerts so repeat scans of the same version do not send the same notification again.
- Offer a test delivery for each destination and show the last delivery result. Keep delivery retries separate from scans and update operations.

### Optional server integration

Revisit a Paper companion only if a future workflow needs data or actions from inside the running server, such as live enabled status, player-aware restart scheduling, in-game maintenance announcements, or plugin-specific health checks. The planned update verification uses the existing file and console access.

## Verification

- Use the supplied plugin archive early in real-world testing. Compare its hashes with the original baseline and keep deterministic fixtures for provider errors, release comparisons, and compatibility edge cases.
- Prove the complete update and rollback workflow on a disposable Paper server, including startup success, an enable failure, missing log evidence, and update-folder configuration.
- Verify the admin flows through both the dashboard and the API. Exercise native and Docker deployments where each feature depends on filesystem mounts, log rotation, or access to the identity provider.
