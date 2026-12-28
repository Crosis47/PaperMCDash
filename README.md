# PaperMCDash

Inspect an existing Paper server's plugin JARs, find matching upstream releases, and track where each plugin comes from. The dashboard runs separately from Paper and can scan the directory while the server is stopped.

The dashboard provides plugin inventory, source review, update staging and rollback, and an optional server console. Install the [Paper companion](#paper-companion) for live health readings and restarts when the server is empty. It stores source choices, provider credentials, and update history in its own SQLite database. See the [roadmap](ROADMAP.md) for planned features.

Download binaries and SHA-256 checksums from [GitHub Releases](https://github.com/Crosis47/PaperMCDash/releases). See the [changelog](CHANGELOG.md) for release notes and upcoming changes.

## Start the dashboard

With Go 1.26 installed, run this from the repository. Use your actual Minecraft version to enable Modrinth release checks.

```sh
go run . -plugins "/path/to/paper/plugins" -minecraft 1.21.11
```

Open `http://127.0.0.1:8080`. The app scans at startup and every 30 minutes. It also checks for changes to top-level plugin JARs every second and rescans once the changes settle. Use `-interval 0` to disable both kinds of automatic rescans. **Scan plugins** refreshes the inventory on demand. Provider results are cached for 15 minutes. Use `-offline` to keep the scan local when you only want JAR metadata and saved choices.

Choose **Light**, **Dark**, or **Auto** and a color scheme in the sidebar. Auto follows your device's appearance. The dashboard remembers your choices in your browser. **Deployment default** uses the configured deployment accent when one is set.

The app also builds into a native executable with `go build -o papermcdash .` (use `papermcdash.exe` on Windows).

## Run with Docker

### Docker Compose

Save [compose.example.yaml](compose.example.yaml) as `compose.yaml` and [.env.example](.env.example) as `.env` in the same directory. Set `PAPER_DIR` to the server folder containing `plugins/` and set `PPU_MINECRAFT` to your server version. The sample pulls a prebuilt Linux image for amd64 or arm64 from [GitHub Container Registry](https://github.com/Crosis47/PaperMCDash/pkgs/container/papermcdash).

For an existing installation, replace the dashboard's `build:` block (including `context:`) with this line under `dashboard:`. Keep your environment, mounts, data volume, and terminal override.

```yaml
    image: "ghcr.io/crosis47/papermcdash:${PAPERMCDASH_TAG:-beta}"
```

Set `PAPERMCDASH_TAG=beta` in `.env` to follow beta releases, or pin a version with `PAPERMCDASH_TAG=v0.2.0-beta.1`. Version tags also work without the leading `v`. The `alpha`, `beta` and `rc` tags each follow their own series. Only stable releases update `latest`. Each tag becomes available with its first image release.

Run these commands for the initial deployment and each update.

```sh
docker compose config --quiet
docker compose pull dashboard
docker compose up -d --no-deps dashboard
```

Open `http://127.0.0.1:8080`. The default setup mounts plugins read-only and stores dashboard state in the `papermcdash-data` volume. For remote access, configure [Authentik](#openid-connect-with-authentik) or a dashboard password in `.env` and point your HTTPS reverse proxy on the host at the local port. Optional log and update mounts are commented in the Compose file.

### File ownership on Linux

The image runs as `updater` with UID and GID `1000:1000`. The dashboard replaces edited files with temporary files, so running as root makes both new files and saved edits belong to root.

1. Check `id -u minecraft` and `id -g minecraft` on the host. If both are 1000, remove any root override from Compose and leave `PAPER_USER` unset. For other IDs, set `PAPER_USER=UID:GID` in `.env` using the actual numbers and use `user: "${PAPER_USER:-updater}"` under `dashboard`. Keep any terminal `group_add` setting.
2. Fresh installs with the default IDs need no migration. If upgrading from the old `100:101` account or root, or using custom IDs, change ownership of the dedicated dashboard data volume once. Verify that `/data` holds only dashboard state before running these commands.

   ```sh
   docker compose stop dashboard
   docker compose run --rm --no-deps --user 0:0 --entrypoint chown dashboard -Rh "$(id -u minecraft):$(id -g minecraft)" /data
   docker compose up -d --no-deps --force-recreate dashboard
   docker compose exec dashboard id
   ```

3. Confirm the UID and GID match. The target directory must also be mounted read-write and writable by `minecraft`. Check a newly saved file on the host with `stat -c '%U:%G %n' /path/to/file`. For existing root-owned files or folders that belong to Paper, use `sudo chown -h "$(id -u minecraft):$(id -g minecraft)" -- /path/to/file` on the affected paths. The volume command only changes dashboard state.

### Docker CLI

Mount the Paper plugins directory read-only and give the dashboard its own persistent volume. Paper can run natively on the Docker host or in another container with access to the same directory.

```sh
docker run --rm --name papermcdash -p 127.0.0.1:8080:8080 \
  --mount type=bind,source=/path/to/paper/plugins,target=/plugins,readonly \
  --mount type=volume,source=papermcdash-data,target=/data \
  -e PPU_MINECRAFT=1.21.11 ghcr.io/crosis47/papermcdash:beta
```

The container runs as a non-root user. Give that user read access to the mounted directory and JARs. Keep the dashboard bound to loopback for local use. For remote access, use an HTTPS reverse proxy with [OpenID Connect sign-in](#openid-connect-with-authentik) or set `PPU_PASSWORD` for HTTP Basic authentication with username `admin`.

When upgrading an existing installation, reuse its data directory or Docker volume. If you used the previous Docker example, keep mounting `paper-plugin-updater-data` at `/data` to carry over source choices, credentials, and skipped versions. The app still reads its `PPU_*` environment settings.

## Deployment branding

Set any of these optional environment variables before starting the dashboard. Each deployment can use its own settings with the same image or executable.

| Variable | Value |
| --- | --- |
| `PPU_BRAND_NAME` | Display name in the sidebar, mobile header, and browser tab. Defaults to PaperMCDash. |
| `PPU_BRAND_LOGO` | Path accessible to the dashboard process. Use a PNG or JPEG up to 1 MiB and 1024 × 1024 pixels. This appears next to the name and as the browser icon. |
| `PPU_BRAND_ACCENT` | Six-digit hex color such as `#79b8ff`. Quote the value in Compose. |

For a custom Docker deployment, put this in `compose.yaml`. Adjust the host paths and give the container user read access to the logo. Omit the branding variables and the logo mount to use the default name, icon, and colors.

```yaml
services:
  dashboard:
    image: ghcr.io/crosis47/papermcdash:beta
    ports:
      - "127.0.0.1:8080:8080"
    environment:
      PPU_BRAND_NAME: "Copper Ridge Paper"
      PPU_BRAND_LOGO: /branding/logo.png
      PPU_BRAND_ACCENT: "#79b8ff"
    volumes:
      - /path/to/paper/plugins:/plugins:ro
      - ./branding/logo.png:/branding/logo.png:ro
      - papermcdash-data:/data

volumes:
  papermcdash-data:
```

Branding is loaded at startup. Recreate the container after changing its environment, or restart the dashboard after replacing the logo file. An invalid or unreadable logo or an invalid accent uses the corresponding default and identifies the setting in the startup log.

## OpenID Connect with Authentik

1. In Authentik, create an application with an OAuth2/OpenID Provider and choose the **Confidential** client type. Add the dashboard's exact public callback URI, for example `https://paper.example.com/auth/callback`, with strict matching.
2. Under **Advanced protocol settings**, use the default issuer mode based on the application slug. Select an RSA signing key, keep the `openid` and `profile` scope mappings, and enable **Include claims in id_token** for group-based access. The default Authentik `profile` mapping sends group names in the `groups` claim. See the [Authentik OAuth2/OpenID provider documentation](https://docs.goauthentik.io/add-secure-apps/providers/oauth2/).
3. Set the following environment variables on the dashboard process or container and restart it. Use the public dashboard URL for the callback. The reverse proxy should preserve the public `Host` header and serve the dashboard at the root of that hostname. The process or container must be able to reach Authentik's discovery, token, and signing-key endpoints.

| Environment | Value |
| --- | --- |
| `PPU_OIDC_ISSUER` | Exact issuer, including Authentik's trailing slash. Example `https://sso.example.com/application/o/papermcdash/` for application slug `papermcdash`. |
| `PPU_OIDC_CLIENT_ID` | Authentik provider client ID |
| `PPU_OIDC_CLIENT_SECRET` | Authentik provider client secret |
| `PPU_OIDC_REDIRECT_URL` | Exact registered callback, for example `https://paper.example.com/auth/callback` |
| `PPU_OIDC_ADMIN_GROUPS` | Comma-separated group names, for example `Paper Admins` |
| `PPU_OIDC_VIEWER_GROUPS` | Comma-separated group names, for example `Paper Viewers` |
| `PPU_OIDC_ADMIN_SUBJECTS` | Comma-separated OIDC `sub` values for individual admins |
| `PPU_OIDC_VIEWER_SUBJECTS` | Comma-separated OIDC `sub` values for individual viewers |

Configure at least one group or subject. Group names and subject IDs are case-sensitive. Admin membership takes priority when both roles match. Viewers can browse inventory, sources, and available updates. Admins can also run scans, change sources and credentials, manage updates, access the console and RCON when configured, and browse or change configured server files.

Dashboard OIDC takes precedence over `PPU_PASSWORD` and `PPU_FILE_OIDC_*`. To migrate file admins, register the new callback and map the intended dashboard admins using `PPU_OIDC_ADMIN_GROUPS` or `PPU_OIDC_ADMIN_SUBJECTS`. PaperMCDash checks the ID token and group membership at sign-in. Your role stays active until you sign out or the dashboard restarts. The browser keeps a cookie for one year and PaperMCDash renews it during use. Clearing cookies requires a fresh sign-in. Authentik may use its existing SSO session on the next sign-in.

## Ask AI and MCP

Both integrations start disabled. You can run either one independently. Neither can run console commands, save files, queue updates, or restart Paper.

### Dashboard and editor

1. Enable dashboard OIDC or `PPU_PASSWORD`. Set `PPU_AI_ENABLED=true` and restart the dashboard without `-offline`. Use HTTPS for remote access. Only dashboard admins can see **Ask AI**.
2. Under **Ask AI → Provider settings**, choose a preset or **Custom**. Enter the complete API endpoint and an API key if required. **Codex Pooler** uses the Responses format by default. Enter your own Pooler URL ending in `/v1/responses`. Custom endpoints can use Responses, Chat Completions or Anthropic Messages. Streaming is on by default. Single JSON replies also work. If the endpoint rejects streaming requests, select **Use single JSON replies** and save. The dashboard will never automatically retry a rejected prompt.
3. For a private endpoint, a nonstandard port or HTTP, set `PPU_AI_TRUSTED_ENDPOINT` in the deployment to the **exact** URL entered in the dashboard. For example, an Ollama service on the same private Compose network could use `http://ollama:11434/v1/chat/completions`. Loopback in Docker points to the dashboard container. Use HTTP only on a trusted local network. Other endpoints must use public HTTPS on port 443. Redirects are rejected.
4. Choose **Load models** and select a model from the provider’s list. This requests the corresponding `/models` endpoint without sending a prompt or server data. If the provider does not list your model, choose **Enter ID manually**.
5. Save the settings. Type your question and press **Enter** or choose **Send**. Shift+Enter adds a line. Sending immediately shares context with the configured provider. Use a provider you trust with server data. A question can involve multiple billable requests.

After you send a question, the panel shows elapsed time and partial text as it arrives. **Stop** cancels the dashboard request and keeps the draft and attachments. The provider may still bill work already started. If a stream fails, the panel keeps the partial answer visible until you send again or clear the chat. Only completed replies enter the conversation or offer a draft edit. Interactive Ask AI requests and automatic investigations can run for up to one hour, including time spent waiting silently for a response. The dashboard sends a keepalive to the browser every 15 seconds while streaming. Providers and proxies may impose shorter limits. Expand **Provider activity** to review any public reasoning summary or reported tool activity. Token counts appear when supplied. If replies arrive all at once, check whether the provider or reverse proxy buffers streaming responses.

Watch automatic investigations on **Investigations** or **Ask AI**. Live previews are temporary and visible to dashboard admins. The completed report replaces the preview.

Admins share the provider settings and investigation history. The dashboard encrypts both in SQLite with the local `provider-credentials.key`. Protect the key and database together. A blank API key keeps the previous key only for the same provider, endpoint and format. **Remove provider** clears settings, tick history, investigation history and all admins’ saved chats for this server and login configuration. Disabling the environment flag hides the feature and stops requests while retaining saved settings.

Ask AI builds a fresh, read-only snapshot locally for each question, including follow-ups. You can ask about the whole server from any panel. Depending on what the dashboard can read, the snapshot includes these details.

- Paper health, network rates, MariaDB metrics, recent performance, slow ticks and sampled plugin and method names.
- Installed plugins and dependencies, source checks, available releases, Paper builds, recent install and rollback attempts, and repository access status.
- Known performance settings from the dashboard’s diagnostic report, your notification channels and events, saved server knowledge and earlier investigations.
- Recent Paper warnings and errors and the latest crash report name. The dashboard can also include recent log lines matching your question, up to 50 lines for log or failure questions, and a crash excerpt for crash questions.

Opening Ask AI from another screen adds what you’re looking at, such as an open plugin, a selected investigation, a filtered list, a graph range or expanded error examples. Logs and Console use selected Paper log text or the last 50 displayed lines. Terminal input and command history are excluded. The Paper log itself can contain commands, names and IP addresses.

Ask AI can follow up on what it finds. It uses the same health, performance and plugin readers as external MCP clients without requiring an MCP token. Its additional read-only tool can search current and archived Paper logs, grouped errors with examples, crash reports, retained tick profiles, plugin details, skipped releases, update history, MariaDB samples, historical database and tick measurements, settings, notification subscriptions for the current admin, and prior investigations. Lookups show up under **Provider activity**. For example, a model can identify a plugin from a stack trace and check its dependencies and version before answering.

Use a model and endpoint that support function calling. The model chooses which lookups to make, with up to 12 calls over six rounds per question. The initial text budget is 96 KiB. Lookups return bounded excerpts and can report partial or unavailable data. Tools cannot run commands, change the server, execute arbitrary queries or open arbitrary files. Dashboard summaries exclude provider keys, notification destinations and player filters. Logs and editor contents can still contain sensitive data. Automatic investigations and external MCP retain separate access rules.

**WebSocket connections.** Ask AI prefers a live WebSocket for streaming Responses endpoints ending in `/responses`, including OpenAI and compatible custom providers. The dashboard connects to the configured host and path using `wss` for HTTPS or `ws` for trusted HTTP. The Codex Pooler preset maps `/v1/responses` to `/backend-api/codex/responses` under the same path prefix. Its native route and `/backend-api/codex/v1/responses` alias are used directly. The same endpoint restrictions apply to both transports.

If the server cannot upgrade the connection or its advertised message limit is too small, the dashboard can send the request once over HTTP. It stops on authentication refusals, redirects and rate limits. Once a WebSocket write starts, the dashboard never automatically resends that prompt. Check the provider before retrying an interrupted request. Each reply shows the transport used. Uncheck **Prefer WebSocket** to use HTTP for the current chat. Chat Completions, Anthropic Messages and **Use single JSON replies** use HTTP. Automatic investigations and simulations use the same transport preference with separate, single-use connections.

Live follow-ups send the new question and snapshot with the previous response ID on the same connection. The provider can retain prior images and text. Codex Pooler also offers **Compact context**, which may incur a charge and lose details. The next turn includes Pooler’s encrypted result. The local transcript stays intact.

Live state stays in dashboard memory. Idle sessions expire after 30 minutes. The dashboard pings the WebSocket every 15 seconds and allows 45 seconds for a pong. Changing models, clearing or resuming a chat, leaving the page or changing provider settings ends continuity. If the dashboard detects an expired session before dispatch, it reconnects with recent text. A live continuation cannot silently fall back to HTTP because it depends on the original connection.

New conversations are temporary. To keep a chat, expand **Saved chats** in any Ask AI panel, name it, choose 7, 30 or 90 days and select **Save chat**. You can do this before the first reply or after several exchanges. The dashboard saves completed questions, replies and any knowledge suggestions and automatically appends future exchanges. It excludes drafts, activity, screenshots and attached text. Replies can still quote sensitive information.

Select a chat and choose **Resume** on any page to reopen it. Edit the name or retention and choose **Save changes**. **Save a copy** creates a separate conversation. **Stop saving** continues locally. **Clear chat** starts fresh and leaves the saved copy intact. **Delete chat** removes the saved copy and keeps the open transcript temporary.

The dashboard encrypts names and transcripts in SQLite using the existing local key. OIDC admins have separate histories. Everyone using a shared admin login can read and change its chats. Each login can keep 50 chats per server, up to 100 exchanges and 1 MiB each. Chats expire after the selected period since the last save (30 days by default). Expired records are hidden immediately and cleaned up at startup and hourly. Opening a chat does not extend retention or contact the model.

HTTP follow-ups and reconnections include up to six recent exchanges, trimmed to the request size limit. The dashboard refreshes the snapshot instead of resending old snapshots and attachments. Resuming restores questions, answers and any suggestions for local review. Automatic redaction masks common credentials but may miss unusual secrets. The provider also receives a fixed instruction to give advisory recommendations and treat attachments as untrusted data.

Enable **Offer Ask AI in the file editor** separately. When editing a writable file, choose **Ask AI**. For example, ask “I'm setting up ExamplePlugin 1.2. Which options here would I change to enable per-world permissions?” Sending automatically includes selected text or, without a selection, the current draft including unsaved edits. Oversized editor text is skipped with a notice. You can select a smaller range for a focused edit. Other file contents are excluded. If it returns one fenced code block for an unchanged, unredacted attachment, **Apply to draft and review** opens the usual diff. Check the rest of the file, undo in the editor if needed, and use the normal **Save** button when ready.

Use **Model for this answer** and **Reasoning effort** in any chat header to change how the next question is answered. Opening a configured chat requests the provider’s model list. If the list is unavailable, the saved model remains usable. Switching models resets reasoning to **Provider default**, which omits the effort setting. Supported levels vary by model. These choices leave the shared default and automatic investigations unchanged.

Model discovery filters out entries marked hidden, internal or unavailable through the API, plus known internal Codex IDs such as `codex-auto-review`. A previously saved or manually entered model stays available.

In any Ask AI panel, paste images into the question box or choose **Add images** to select multiple files. Queue up to four PNG, JPEG or WebP images per question. Select a thumbnail to enlarge it or use its **×** button to remove just that image. **Secrets inside images are not redacted.**

Each input can be up to 16 MiB. The browser converts it to JPEG at up to 2048 pixels on the longest side, with a 3 MiB limit per converted image. Use a model that supports the number of images you select. Images are sent in order only after confirmation. Screenshots are never resent automatically. If a reverse proxy enforces a request size limit, allow at least 17 MiB for `/api/ai/ask` to accommodate four base64-encoded images and the conversation.

### Investigating tick spikes

**Capture spikes without starting a manual profile**

1. Update the dashboard and replace the PaperMCDash companion JAR, then restart Paper. The companion adds missing settings and backs up the previous configuration when migrating.
2. In `plugins/PaperMCDash/config.yml` set `spike-profiler: true` and run `dashreload`. The recorder is off by default. It works independently of the eight-second `auto-profile` capture. Continuous sampling has a CPU and memory cost, so check the impact on your server.
3. Open **Dashboard → Server health → Slow tick profiler**. Select a time range, plugin or individual tick. Flame graph width represents retained main-thread sample counts. Select a frame to zoom. Expand a path below the graph for the stack from caller to leaf, time offsets, thread state and lock owner when available.
4. Use **Ask AI about this tick** to focus on one capture. Other questions automatically include up to three of the longest retained ticks. Each includes up to 40 neighboring ticks summarized on either side, measured main-thread CPU when supported, GC pause overlap and a bounded selection of sampled paths. The chat identifies missing or expired captures.
5. For unattended use, enable **Ask AI → Provider settings → Automatic investigations → Tick spikes**. Also enable **Include slow tick call paths in automatic investigations** to share plugin and method labels, sampled paths and thread IDs with the configured provider. Save settings. The first switch alone sends timing data and ordinary health context. The second applies to all triggers and includes up to three of the longest retained slow ticks in the past minute. The shared one-hour cooldown still applies.

The companion samples the main thread at roughly 10 ms intervals during ticks. JVM Flight Recorder (JFR) adds concurrent worker execution samples and records GC pauses, monitor contention, parking, sleeps and selected file/socket waits. The recorder can also sample an identified lock owner. No Spark command or uploaded profile is needed. Without JFR, main-thread sampling remains available. Tick numbers match the companion chart and are local to this run.

**Bundled Spark integration**

**Optional hybrid sampling**

The default `spike-sampling-mode: detailed` requests thread and lock details on every eligible poll. Set `spike-sampling-mode: hybrid` and run `dashreload` to try early stack-only capture. Switch back to `detailed` the same way. Changing the mode or threshold keeps the archive and JFR stream running.

Both modes skip the first 3 ms and idle time between ticks. Hybrid uses a stack-only sample for a runnable thread until `spike-escalation-ms: 30` (integer, 3–50). At or after that age, or when a poll observes blocking or waiting, it requests full thread details. Repeated observations of the same wait capture the owner stack once per tick. An owner may change what it is doing during that wait. State and stack reads can also miss brief transitions. Only the nearest 48 frames are retained, although Java can allocate the entire stack first.

Use an updated dashboard to see the unavailable-lock marker. When both phases exist, the archive prioritizes the earliest lightweight stack and a detailed path, favoring one with a lock owner. AI sharing still uses the existing limits of two wall paths per tick and a byte budget. Compare equivalent workloads for allocation, CPU, tail tick times and attribution before adopting hybrid.

When `spike-profiler` is enabled, the companion reads [Spark](https://docs.papermc.io/paper/profiling/) locally if available. The public Spark API supplies 10-second TPS and average and peak MSPT near capture time. With a compatible background execution sampler, expand **Spark background profile** for up to five server-thread methods ranked by approximate self sample share. These are aggregates over the displayed portion of Spark’s one-minute window. Use the per-tick stack and waits to determine which activity actually coincided with the spike. A method can appear in the same window without running during the slow tick.

The call tree uses a best-effort read-only adapter to Paper’s bundled Spark internals. Versions, sampler engines and thread grouping can differ. If Spark is disabled, incompatible or occupied by a manual profile, the companion continues collecting tick data. It never starts, stops or exports Spark profiles. Some engines publish after a window rotates. The companion checks again for up to two minutes, without resending earlier AI requests. Spark method names follow the slow tick call-path sharing choice. Timing-only automatic investigations omit them.

**Searching earlier sessions in Ask AI**

With Ask AI enabled and a provider saved, the dashboard records the companion’s individual tick timings locally for 90 days by default, even with the browser closed and automatic investigations off. Ask a question like “While Alex was playing earlier today, what caused ticks to exceed 50 ms every three to five seconds for about three minutes?” The model can search by player or time, count consecutive spike intervals without crossing gaps in coverage, and compare matching stack samples, CPU time and garbage collection pauses. The live chart can stay on its current range.

The dashboard encrypts tick batches, server-specific player name hashes and slow-tick profiles in SQLite. Within the chosen retention window, it keeps the latest 2,048 profiles and samples older captures across 15-minute intervals. Hourly cleanup keeps up to 64 profiles per interval in addition to any protected recent captures. Individual timings remain searchable even when a detailed profile has been removed. A 90-day test at 20 TPS with 20 players and one synthetic 24-frame profile per minute used about 2.3 GiB in SQLite. Larger or more frequent stack profiles and larger rosters need more space.

Set `PPU_AI_TICK_RETENTION_DAYS` to a whole number from 1 to 365 and restart the dashboard (recreate the container for Compose). Provider settings show the active duration. Shortening it permanently removes expired samples during cleanup. SQLite reuses freed space. Increasing it preserves future data and cannot bring back deleted samples.

The search uses sampled presence at the end of each batch. Session boundaries are approximate. Searches return matches without sharing the roster. Expired history is hidden and cleaned up hourly. Removing the provider clears it. Recording itself makes no provider calls.

**Restart persistence.** Keep the dashboard data directory (`PPU_DATA`, or `/data` in Docker) on persistent storage. The Compose example uses the `dashboard-data` named volume. Reuse that volume when replacing the container. Back up `inventory.sqlite` and `provider-credentials.key` together with the dashboard stopped. Keep the same plugins mount path and login configuration so the dashboard opens the same server history.

Committed samples survive Paper and dashboard restarts within the configured window. The dashboard checks for updates every five seconds and makes a final save on companion WebSocket disconnect or graceful dashboard shutdown. A sudden stop can lose readings that have not yet been published or committed. The search treats gaps and tick counter resets as separate periods.

Timing data needs companion health reports. For stack samples, enable the companion’s `spike-profiler` and make its snapshot readable by the dashboard. Heavy bursts can displace profiles before collection. Missing samples, recorder downtime and disabled profiling limit what can be attributed. Older saved investigations can supply isolated observations, but cannot recreate missing tick sequences.

The companion retains up to 24 ticks over 50 ms for ten minutes, favoring both recent and long ticks. It waits about three seconds for delayed events, then publishes a bounded `plugins/PaperMCDash/spikes.json` snapshot. The dashboard needs read access to this file even with live telemetry. The snapshot includes class and method names, plugin labels and numeric thread IDs. It excludes thread names, raw file paths, socket addresses and arguments. Treat the file and the JVM's local JFR repository as sensitive. Turning off the recorder with `dashreload` stops collection and clears the snapshot. Previously saved investigation evidence remains in encrypted history.

Sampling can miss short operations. The recorder keeps up to 48 frames per path and up to eight main-thread paths, four wait paths and four worker paths per tick. AI attachments further limit path counts and depth. CPU attributed to a sampled path is an estimate. A busy worker alone does not establish that it delayed Paper. Look for matching lock owners, measured waits, GC pauses and recurring main-thread frames. A missing event cannot rule out a cause. Compare elapsed time with main CPU and nearby ticks before making changes.

**Additional graph and health context**

On **Dashboard**, zoom the tick chart if needed, then open **Ask AI**. The question includes a summary of that exact range, including the observed tick count, gaps, percentiles, counts over 50 ms, the longest run over budget and up to 12 longest ticks with their end times. This snapshot stays fixed while you type. Reopen the chat before sending a question to capture a different range.

The snapshot includes up to two minutes of performance trends and the companion’s individual 5, 10 and 60 second tick statistics when available. The trend’s `maxMSPT` and snapshot’s `recentMaxMSPT` are maxima of sampled rolling averages. Use the individual tick maxima to assess spikes. Warm-up, missing batches and buffering can make the visible chart cover a different period from the live readings.

Update the companion JAR and restart Paper for per-interval peak timestamps, counts over budget, Java major version, initial heap, available processors and JVM garbage collection counters. Older companions still supply their existing tick windows. Collection counters show activity across sample intervals. They cannot establish the length or cause of a server pause. The dashboard does not collect JVM command-line arguments.

For plugin leads, run `dashprofile 30` in the Paper console while the issue recurs. Ask AI automatically includes the latest available main-thread profile with sampled plugin and method names. Check that the profile and spike times overlap. MCP performance tools exclude profile names.

### Server knowledge and investigation history

Under **Ask AI → Provider settings → Server knowledge**, record stable facts such as a backup schedule, hardware limits or a known plugin conflict. Save up to 4,000 characters. Clear the text and save to remove it. These notes are shared with dashboard admins and encrypted in SQLite with the provider settings. Keep credentials and personal details out of notes.

In **Investigations**, add an optional resolution note of up to 1,000 characters when marking a report resolved. Describe what changed and how you checked recovery. **Save note** updates the note without replacing the resolution snapshot. Reopening clears both. Notes expire with their report in the 25-report history.

Enable **Suggest server knowledge from chats and investigations** to ask the model to identify a lasting fact in each new answer when supported by evidence. This optional instruction uses the same provider request. This setting only controls suggestions. Review suggestions in Ask AI panels, saved chats or investigation reports. Choose **Review suggestion**, verify the fact, edit or replace outdated lines and select **Save server knowledge**. Saving changes the shared notes and ends live AI sessions. **Dismiss** hides the suggestion in the current view. Saved chats and reports retain suggestions with their encrypted source until it expires or is removed. Temporary chat suggestions disappear when cleared. Suggestions are excluded from dashboard-generated follow-up history and report excerpts. A live Pooler session may retain its own previous output.

Chat questions include saved knowledge when available. Ask AI uses local keyword matching against incident types, resolution notes and findings to include up to three related investigations. If none match, it uses recent reports. Each entry includes dates, selected measurements, admin notes and a short excerpt of earlier AI findings. Failed requests are excluded. No embedding service is used.

Automatic checks have separate switches for server knowledge and prior investigations. Both start off. The server knowledge checkbox stays checked if you clear the notes. While checked, it includes any notes you save in future investigations. Automatic recall uses up to three earlier successful reports of the same incident type. It includes dates, selected metrics and admin resolution notes. It excludes previous AI replies, raw evidence and profile samples. Notes you write can mention names or other sensitive details. Changing the provider, endpoint or API format in the dashboard resets both switches.

Sharing a note or investigation can leave its contents in the current conversation or a provider response. Clearing a note does not remove earlier copies. Start a fresh chat to drop the previous context.

### Automatic investigations

To test sustained lag, open **Investigations → Simulate incident**. The dashboard runs three synthetic samples through the performance detector locally, even when monitoring is off. Review the prompt, provider, investigation model and reasoning effort. **Run test investigation** sends one potentially billable request using the automatic investigation timeout of one hour. The test includes a synthetic sleep and example stack. It excludes live data, notes, prior reports and real profile samples. Closing the dialog cancels a pending request and clears the temporary result. The provider may bill work already started. Tests never change gameplay, consume the hourly cooldown, send alerts, save reports or suggest server knowledge.

To share profiler results automatically, go to **Ask AI → Provider settings → Automatic investigations**, check **Include sampled plugin and method names in automatic investigations** and save. This applies to all enabled triggers for the shared provider. It sends up to five sampled plugins, their top methods, hit counts and capture times when the companion has a nonempty profile ending within the last minute of live readings. It does not start profiling or send the installed plugin list. Names remain in saved investigation evidence even after you turn sharing off. Changing the provider, endpoint or API format in the dashboard clears this checkbox.

Under **Ask AI → Provider settings**, select each automatic check separately. All start off. Upgrading preserves the existing performance setting and leaves new checks off.

Under **Automatic investigations**, choose the **Investigation model** and **Investigation reasoning effort**, then save settings. These apply to every automatic trigger for the shared provider. **Use default chat model** follows the saved chat model. **Provider default** omits the effort parameter. These are the upgrade defaults. Use **Load models** to refresh both lists, or enter a model ID manually. Check that the chosen model supports the requested effort. Changing the model or reasoning level in an individual chat has no effect on automatic checks. New investigations record the requested model and effort with the report.

| Check | Trigger |
|---|---|
| Tick spikes | A new tick of at least 150 ms or three ticks of at least 75 ms in one minute, with a new qualifying tick in the last 20 seconds |
| Performance | Three consecutive fresh companion readings below 18 TPS or at least 50 MSPT |
| Memory | Three consecutive fresh companion readings at or above 90% heap usage |
| Paper log | New crash, startup failure, watchdog timeout or three recognized server-thread errors from one plugin within a minute |
| MariaDB | Three consecutive fresh database checks unavailable or at least 90% of connections in use |

The dashboard checks every five seconds. Performance, memory and database detectors count distinct samples and rearm after three healthy observations. Tick spikes use newly recorded tick timestamps. The log detector follows new entries in the configured Paper log and skips existing lines on startup. All automatic checks share a one-hour cooldown, including failures and restarts. Triggers during cooldown are skipped. Provider charges may apply.

Automatic requests include the incident type, aggregate health, version, player counts, scan counts and up to two minutes of recent performance readings. When available, these include tick peaks and timing, JVM and CPU metrics, GC counter changes and Plan entity and chunk counts. Database incidents include connection and query metrics. Requests exclude player identities, raw logs, SQL and files. Automatic profile sharing, server knowledge and historical recall are off by default. Subscribe to **Notifications → Server activity → AI investigations** for completion or failure notices without report text.

**Investigations** keeps the newest 25 reports, including failed requests. Select a report to review its findings and evidence. Open **Ask AI** for a follow-up with the selected findings and evidence included. **Mark resolved** records a local snapshot for side-by-side comparison. This is an admin assessment of recovery. Reopening clears the resolution snapshot and note. Neither action contacts the provider or changes Paper.

### External MCP clients

Set `PPU_MCP_TOKEN` to a dedicated random secret of at least 32 characters, different from the dashboard password. Restart the dashboard and configure a desktop or hosted client that supports **Streamable HTTP** and a bearer token. Use the dashboard URL with `/mcp` appended, for example `https://dashboard.example.com/mcp`. Supply the secret in the client's secure token field so it sends `Authorization: Bearer <token>`. Keep it out of URLs. A hosted client needs a reachable HTTPS endpoint and a reverse proxy that forwards the authorization header.

The read-only tools are `server_health` for aggregate diagnostics, `performance_trend` for up to two minutes of TPS, MSPT, heap and player counts in ten-second intervals, and `plugin_inventory` for installed names, versions and release candidates. Ask AI also includes the trend automatically when available. The client controls what goes to its model. No dashboard provider key is needed. Browser-origin requests and dashboard credentials are rejected. OAuth-only clients and stdio connections are unsupported. To revoke access, unset or rotate the token and restart the dashboard.

## Shared MariaDB monitoring

Open **Database** in the sidebar to explore the last 15 minutes, hour, six hours or day. Hover over a chart or focus it and use the arrow keys to inspect readings. Gaps indicate unavailable samples. History starts when this version begins monitoring. The dashboard keeps 24 hours of aggregate readings in local SQLite, grouped by database host and port. No application tables are scanned.

Maintenance suggestions use the selected window and never change settings or run maintenance. Treat them as prompts for investigation. For example, the buffer pool suggestion requires at least 10,000 logical reads, physical reads in three intervals and a physical-to-logical read ratio of at least 1%. These are screening thresholds, not sizing rules. Confirm sustained disk pressure and available host memory before tuning.

Set these variables on the dashboard container to monitor one MariaDB instance. Leave the host unset to disable monitoring. The host must be reachable from the dashboard container. Use the database service name on a shared Docker network.

```dotenv
PPU_MARIADB_HOST=mariadb
PPU_MARIADB_PORT=3306
PPU_MARIADB_USERNAME=papermcdash_monitor
PPU_MARIADB_PASSWORD=replace_with_a_unique_password
PPU_MARIADB_TLS=false
```

Use a dedicated account. Replace the example source IP with the dashboard client address as seen by MariaDB and use the same unique password in both places. No application table grants were needed on MariaDB 11.4.

```sql
CREATE USER 'papermcdash_monitor'@'192.0.2.10' IDENTIFIED BY 'replace_with_a_unique_password';
```

Set `PPU_MARIADB_TLS=true` for encrypted connections with certificate and hostname verification. Use a trusted private network when TLS is off. Recreate the dashboard container after changing its environment.

The dashboard reads global status counters and the connection limit every 15 seconds over one pooled connection, even when Paper is offline. Metrics include the monitor itself and all clients. Latency measures the status query including any connection setup. Rates require two consecutive samples. These readings can help investigate lag but cannot attribute it to a particular plugin.

Enable **Database health and recovery** in Notifications. An alert fires when any one of these conditions persists for three consecutive checks.

- The status query fails.
- Response time reaches 200 ms.
- Connections reach 90% of the limit.
- At least five slow queries occur per sample.
- At least ten row lock waits or one deadlock occur per sample.

Recovery and detected restarts are reported immediately. TPS and MSPT alerts include the latest database summary. Linked Discord admins can use `/database`.

### Individual databases

Signed-in dashboard administrators can filter the database list and select a row for 24 hours of table counts, estimated rows, data and index allocation, and table read and write rates. Sampling runs once per minute. The instance graphs and Discord summary remain server-wide. Only the local dashboard SQLite database stores the sampled names and statistics.

The monitor discovers non-system databases visible to its account. A new account with no grants can have an empty list. On MariaDB 11.4 the following grant exposed metadata without allowing access to application rows. Substitute an exact database name and the existing monitoring account's host. Escape wildcard characters in database grants. Repeat for each database you want to monitor.

```sql
GRANT REFERENCES ON `luckperms`.* TO 'papermcdash_monitor'@'192.0.2.10';
```

Optional activity graphs need Performance Schema enabled with table I/O instrumentation. Check with `SHOW VARIABLES LIKE 'performance_schema';`. The following additional grant exposes instance-wide table names and I/O counters to the monitoring account. The dashboard only displays activity for databases already visible in its inventory.

```sql
GRANT SELECT ON performance_schema.table_io_waits_summary_by_table
TO 'papermcdash_monitor'@'192.0.2.10';
```

Rates count table operations, so one SQL statement may account for multiple reads or writes. Missing counters, restarts and gaps leave rates blank until two suitable samples are available. The monitor never reads plugin table contents or changes MariaDB settings.

### Performance analysis

Open **Database → Performance analysis** as a signed-in administrator. The dashboard samples once a minute and saves up to 30 days of local aggregates in intervals of up to 15 minutes. Choose 7 or 30 days. Collection starts on upgrade. Analysis includes visible database names and operation totals, aggregate player counts when the companion is live, and selected global settings. No SQL text or player names are collected for this feature.

For SQL timing, enable Performance Schema and grant access to the aggregate statement summary using the existing monitoring account's exact host.

```sql
GRANT SELECT ON performance_schema.events_statements_summary_global_by_event_name
TO 'papermcdash_monitor'@'YOUR_EXISTING_HOST';
```

The SQL duration is the change in recorded statement time divided by the change in statement count, including monitoring queries. It depends on the server's instrumentation. The separate monitor response graph includes network time. Missing or reset counters leave gaps. The workload table uses the table I/O grant above. At least 80% reads or writes is labeled read-heavy or write-heavy respectively.

The dashboard observes adaptive hashing, buffer pool size, connection limit, table cache, flush-at-commit mode, slow query threshold and Performance Schema status. Changes are timestamped when first observed. No settings are changed automatically. Allow 48 hours before and after a single change. Select a change to compare up to 48 hours on each side, stopping at adjacent changes. Each interval needs at least ten minutes of throughput and SQL timing and ten live player readings. Matching pairs use similar player counts (within one) and queries per second (within 20%). Each interval is used once.

Confidence labels are heuristics. Fewer than eight pairs, multiple simultaneous changes, less than 70% directional agreement or a mean difference below 5% are inconclusive. Higher confidence requires 96 pairs and 85% agreement. Workload mix and external load can still affect the result.

### Exporting performance diagnostics

Under **Database → Performance analysis → Export diagnostic report**, choose the last hour, day, week, 30 days or a custom local time range. The export uses the recorded intervals inside that period, with UTC timestamps. Data collection begins on deployment. New metrics are unavailable in older intervals. The readiness indicator measures coverage and activity, not whether tuning is safe.

Choose **AI-ready report** to download a single JSON file with an analysis brief, units, coverage gaps, workload summaries, configuration comparisons, correlations and a compact interval table. Attach it to an agent of your choice and ask it to follow the analysis brief. Use a shorter period if the agent has file size or context limits. Standard JSON contains named fields per interval, HTML is a self-contained summary, and CSV contains interval metrics only.

The browser generates these files locally. Database names are replaced by aliases unless explicitly included. Timestamps, database settings, sizes and aggregate activity remain visible. Review the file before sharing it. Reports exclude credentials, connection strings, player identities and SQL text. All recommendations are advisory. Correlation cannot establish causality or attribute SQL time to individual plugins.

For plugin and Minecraft recommendations, enable **Include installed plugin names, versions, profile labels and selected Minecraft and plugin settings**. This adds a current snapshot, which may differ from the configuration that produced the historical samples. The dashboard reads selected tuning values from supported LuckPerms, CoreProtect, Plan, BlueMap and Geyser-Spigot files when available. Set `PPU_REPORT_SERVER_DIR` to the directory containing the Paper settings to include server.properties, Bukkit, Spigot and Paper defaults. See the optional read-only file mounts in compose.example.yaml. Unavailable or unsupported values are omitted. The export does not run a profiler or change settings.

Collect at least a day including busy periods. Existing companion telemetry supplies tick, CPU, heap and ping samples, Plan counts when available and summaries of completed profiles. For optional statement timing by default database, grant the existing monitoring account access to just three additional columns with Performance Schema enabled. Substitute the host from the account's existing grants.

```sql
GRANT SELECT (SCHEMA_NAME, COUNT_STAR, SUM_TIMER_WAIT)
ON performance_schema.events_statements_summary_by_digest
TO 'papermcdash_monitor'@'YOUR_EXISTING_HOST';
```

This groups statements by the connection's default database. Statements without a default schema are excluded. Cross-database queries and incomplete digest coverage can skew attribution. The totals do not identify specific queries or measure individual query percentiles.

## Personal notifications

Open **Notifications** in the sidebar. Each dashboard OIDC account has its own settings for this server. Basic authentication uses one shared admin profile. Without authentication, only a local loopback connection can manage a separate local profile. No destinations are enabled by default.

For a **Discord channel**, paste a webhook URL, choose events and select **Save changes**. Leave the masked webhook blank to keep it. **Send test** tests the current fields without saving. **Remove** deletes the destination and pending messages.

**Discord direct messages** has its own event selection. For example, send update announcements to a channel and receive low TPS, high MSPT and startup failures privately.

1. Create a bot in the [Discord Developer Portal](https://discord.com/developers/applications) and install it in a server you share with recipients. The dashboard uses Discord's HTTP API and needs no privileged gateway intents.
2. Set `PPU_DISCORD_BOT_TOKEN` to the raw bot token in the dashboard container environment and recreate the container. The example Compose file passes this variable through from `.env`. Keep the token secret. Removing it hides the DM option and pauses delivery.
3. In Discord, enable **User Settings → Advanced → Developer Mode**. Right-click your profile and choose **Copy User ID**. Allow DMs from members of the shared server.
4. In **Notifications → Discord direct messages**, paste your own user ID or link your account using the Gateway below. Select events, choose **Send test** and then **Save changes**. With the Gateway enabled, eligible recipients can acknowledge new alerts and tests even with a manually entered ID or expired dashboard session. Guild membership, ID and role checks still apply. Other actions require linking.

**Active** means the subscription is enabled. Use **Send test** to verify delivery. An HTTP 401 indicates a token problem. Discord code 10013 means the user ID was not found, 50278 means the bot and recipient have no shared server, and 50007 means Discord blocked the DM. Check the recipient’s server privacy settings and blocked users. [Discord error codes](https://docs.discord.com/developers/topics/opcodes-and-status-codes#json-json-error-codes)

#### Optional Discord Gateway

Use a dedicated Discord app for one dashboard and one Discord server. With Gateway disabled, the existing bot DMs and channel webhooks still work. With it enabled, the dashboard opens an outbound WebSocket, registers guild slash commands and adds interactive DM buttons. No inbound port or privileged intents are required. The dashboard upserts its own command names, so avoid sharing an app with unrelated commands of the same name.

1. In the [Discord Developer Portal](https://discord.com/developers/applications), install the bot in your Discord server with the `bot` and `applications.commands` scopes. Leave the Interactions Endpoint URL blank for [Gateway delivery](https://docs.discord.com/developers/interactions/overview). Enable Discord Developer Mode, right-click your server and copy its server ID. Copy user IDs separately.
2. Enable dashboard sign-in with OIDC or `PPU_PASSWORD`. Keep your existing `PPU_DISCORD_BOT_TOKEN`. Add the following variables to the dashboard container. This example limits commands to one viewer for a first trial.

```dotenv
PPU_DISCORD_GATEWAY_ENABLED=true
PPU_DISCORD_GUILD_ID=YOUR_DISCORD_SERVER_ID
PPU_DISCORD_VIEWER_IDS=YOUR_DISCORD_USER_ID
PPU_DISCORD_ADMIN_IDS=
PPU_DISCORD_ROLE_IDS=
PPU_DISCORD_STATUS_CHANNEL_ID=
```

3. Recreate the dashboard container. Sign in and open **Notifications → Discord direct messages → Link Discord account**. Run `/link` in the configured Discord server and paste the private code into its code field. Never post the code in chat.
4. Return to Notifications, verify your Discord username and ID and choose **Confirm link** within five minutes of generating the code. Cancel if either is wrong. Try `/status`. Save your DM event choices separately. Existing subscriptions with the same ID continue working.

Each dashboard account can link one Discord account in the configured server and vice versa. OIDC links persist, but commands require a current dashboard session. Sign back in after a dashboard restart. A shared password gives everyone the same dashboard administrator account and one shared link. Use OIDC for individual accounts. **Unlink Discord** revokes command access and removes that account’s DM subscription, queued DMs and pending confirmations. Other notification channels are unaffected.

With both ID lists empty, linked users inherit their dashboard role. If either list is set, callers must appear on a list and administrative commands require both dashboard admin access and membership in `PPU_DISCORD_ADMIN_IDS`. Separate IDs with commas. If `PPU_DISCORD_ROLE_IDS` is set, callers also need one listed server role. DM button presses check current guild membership.

| Commands | Access and behavior |
| --- | --- |
| `/link code` | Submit a one-time code for confirmation in Notifications. Available before linking. |
| `/status`, `/tps`, `/performance`, `/profile` | Viewers and admins can inspect live readings and the latest profile. |
| `/updates`, `/plugin name` | Browse the current scan, select a plugin and open release notes. Reminders require an existing DM subscription for the release type and expire if the update disappears. |
| `/alerts settings`, `/alerts pause`, `/alerts resume` | Filter existing DMs addressed to your Discord ID. Pauses last 15 minutes, 1 hour, 8 hours or 24 hours. Resume ends the pause and preserves individual mutes. Filtered alerts are discarded. Manage subscriptions on the dashboard. |
| `/players`, `/pending`, `/logs errors`, `/logs search` | Admins can see player pings, queued and staged updates, and up to ten matching lines from the last 64 KiB. Logs and reports may contain sensitive information even after filtering. |
| `/profile duration:8s`, `/profile duration:30s` | Admins can request a capture. Run `/profile` again to inspect the result. The 30-second capture spreads up to 400 samples over a longer window. Automatic captures remain eight seconds. |
| `/restart now`, `/restart empty`, `/restart cancel`, `/stop` | Admins can request a one-second UltimateAutoRestart countdown, wait for 30 empty seconds, cancel a live companion wait or send `uar stop`, and stop Paper. Confirm the specific operation shown. |
| `/kick`, `/whitelist add`, `/broadcast` | Admins use exact player names or plain broadcast text. Selectors and multi-line input are rejected. |
| `/fwhitelist add`, `/fwhitelist remove` | Admins enter a Bedrock Gamertag (e.g. `Example Player#1234`) without quotes or a Floodgate UUID. Requires a server-side `fwhitelist` command. Works with FloodgateXBOXLookup. Update the host bridge if using tmux. |

Command replies are private. Server changes and global update actions require a single-use confirmation from the same admin within one minute. The dashboard logs the Discord ID and confirmed action. Staging downloads only eligible, directly downloadable releases and runs the dashboard's JAR checks. A verified compatible release queues automatically. Manual artifacts and release review stay in the dashboard. Skipping applies to everyone. Acknowledging an alert records your acknowledgement and leaves monitoring on. Snoozing pauses your DMs for 15 minutes.

The bot deletes the original alert DM after **Acknowledge**, **Snooze 15m** or **Remind tomorrow** succeeds. **Stage update** and **Skip version** clear the alert only after you confirm and the action succeeds. Opening a profile, log, crash report or release notes leaves the alert available. Cancelled, expired and failed actions also leave it in place. If Discord rejects deletion, the bot tries to replace the alert and its buttons with a short handled notice.

**Server controls** use the configured tmux bridge first or RCON when no bridge is configured. Install the matching `paper-terminal` binary for the new bridge commands. As with the dashboard controls, tmux submissions clear the shared command line. Check the console for completion. Update the companion for 30-second profiling and first-time join alerts. Set `PPU_CONSOLE_LOG` for log searches. Optionally mount Paper’s crash-reports directory read-only and set `PPU_CRASH_REPORT_DIR` for the crash DM’s latest report excerpt. See `compose.example.yaml`.

**Bot presence** follows Paper automatically when the Gateway is enabled. Discord users who can see the bot can also see its activity, which rotates every 30 seconds between player counts, TPS and MSPT, and the number of unskipped updates. This works independently of the status channel.

| Discord presence | Paper state |
| --- | --- |
| Online | Fresh companion readings. Scheduling a restart while players are online keeps this state until the empty countdown starts. |
| Idle | The bridge reports starting or stopping, the empty restart countdown is active, or the dashboard is waiting for telemetry. |
| Do Not Disturb | One-minute TPS below 18 or average MSPT at least 50 ms for three fresh checks. Three healthy checks clear each incident. |
| Offline | The bridge reports stopped, the configured log indicates a crash, or telemetry has been missing for 30 seconds since the last live check without a running process confirmed by the bridge. |

The bot connects invisibly and stays connected while Paper is offline so it can still send alerts and answer commands. If Java is running but companion data is unavailable, the bot stays idle. Without a bridge or a fresh reading at startup it appears offline until telemetry arrives.

**Status channel** is optional. Set `PPU_DISCORD_STATUS_CHANNEL_ID` to a channel in the configured server and grant the bot View Channel, Send Messages and Embed Links there. Everyone who can read that channel can see aggregate health. The dashboard edits one message each minute and remembers its ID across restarts. Check the timestamp if the dashboard goes offline. Disabling the Gateway stops handling commands. Discord may still display the registered commands.

#### Other destinations

For **Telegram**, create a bot with [@BotFather](https://t.me/BotFather). Start a conversation with it or add it to a group. Enter its bot token and the numeric chat ID, including the minus sign for a group. Use a dedicated bot that can send messages to that chat. See the [Telegram Bot API](https://core.telegram.org/bots/api#sendmessage).

For **ntfy push**, subscribe in the [ntfy app](https://ntfy.sh/) to a random topic on ntfy.sh. Enter the identical topic in the dashboard. Use 20–64 letters, digits, underscores or hyphens. Anyone with that topic can read or publish messages. Use a password manager to generate a unique topic and avoid this channel for sensitive alerts.

Telegram tokens and ntfy topics are encrypted with the dashboard's notification settings. Leave the masked field blank when editing an existing subscription to retain it. Choose events, then select **Save changes**.

**SMS** is optional. [SMS Gateway for Android in local mode](https://docs.sms-gate.app/getting-started/local-server/) can send through an Android phone with an active SIM instead of a separate commercial SMS account. The phone must stay reachable from the dashboard. Carrier charges, multipart messages and retries can apply. Use a dedicated gateway phone if you do not want recipients to see your personal number.

Set the following in the dashboard container and recreate it. The URL must point to the gateway's message endpoint. Prefer HTTPS. Plain HTTP is accepted only for private or loopback IP addresses and exposes credentials on that network. Use it only on a trusted, isolated network. Never expose the phone's API to the internet.

```dotenv
PPU_SMS_URL=http://192.168.1.50:8080/message
PPU_SMS_USERNAME=gateway-user
PPU_SMS_PASSWORD='replace-with-gateway-password'
PPU_SMS_RECIPIENTS=+12025550123,+12025550124
```

The comma-separated list controls which numbers dashboard users may text. An approved number must include its country code and leading plus sign. SMS starts with no events selected. Choose only essential alerts. Each event is shortened to at most 150 characters and submitted separately. A successful test means the gateway accepted the request. Confirm receipt on the destination phone.

**Email via SMTP** appears only when the dashboard container has a valid SMTP configuration. Enter a **Recipient address**, choose the alerts you want and use **Send test** to check delivery. Email changes save automatically when you leave the address field or toggle an event. Clear all events to pause delivery or clear the address to remove the subscription.

To enable email, use the SMTP entries in `compose.example.yaml`, set these variables in `.env` and recreate the dashboard container.

```dotenv
PPU_SMTP_HOST=smtp.example.org
PPU_SMTP_PORT=587
PPU_SMTP_FROM=alerts@example.org
PPU_SMTP_USERNAME=alerts@example.org
PPU_SMTP_PASSWORD='your-app-password'
```

The host must be public. Port 587 is the default. Ports 587, 2525 and 25 require STARTTLS. Port 465 uses implicit TLS. Supply both credentials for PLAIN authentication over TLS or omit both for an unauthenticated relay. Only the recipient and event choices are user-specific. Existing recipients and subscriptions are retained, and previously saved server credentials are ignored. Without valid SMTP settings the dashboard suspends email delivery and queues no new emails.

| Event group | When alerts arrive |
| --- | --- |
| Plugin checks | The next scan reports matching updates and releases needing review once per release. Skipped updates are excluded. Scan problems and recovery are separate from release alerts. |
| Installation (admins) | Updates and rollbacks queued or unstaged, verified installs, startup failures, interrupted publication and unexpected JAR changes. Verification needs the Paper startup log. |
| Server activity | The companion heartbeat goes stale or recovers, the last player leaves, or a restart becomes pending. A stale heartbeat means telemetry is unavailable. Paper may be paused. |
| Server crashes and recovery | Paper logs a fatal server exception, crash report, startup failure or watchdog timeout. One alert per incident, followed by recovery when Paper logs a successful startup. |
| Performance | Choose low TPS and high MSPT independently. Three consecutive fresh checks below 18 TPS or at least 50 MSPT trigger the corresponding alert. Each metric recovers after three checks back within limits. The dashboard checks the companion every five seconds. |
| Players (admins) | Roster changes between five-second checks, first joins reported by the companion and whitelist denials from latest.log. Filter by comma-separated exact player names. Short visits between samples may be missed. |
| Server events | Paper startup and shutdown, three plugin errors from the same plugin within a minute, empty restart countdown and completion. Completion and lifecycle alerts require latest.log. |
| Resource alerts | Three checks at 90% heap usage or 200 ms average ping, or less than 10% free space on the plugins volume checked once per minute. Recovery alerts follow. |
| Summaries | At midnight UTC daily or Monday for the previous week. When subscribed, the dashboard collects one live sample per minute, including recent Plan entity and chunk counts when available. Reports cover observed minutes only and require the dashboard to be running at midnight. |

Enable **Server crashes and recovery** for each desired destination. The dashboard checks new lines in Paper's standard `latest.log` every five seconds. Configure `PPU_CONSOLE_LOG` and mount the logs directory as described under Console. Monitoring starts at the end of the existing file. The companion is optional and adds player count, TPS, MSPT and heap usage from a sample less than a minute old. Alerts omit raw log text. Normal shutdowns and brief watchdog warnings are ignored. A forced process kill or power loss can leave no crash message. Enable **Companion disconnected or restored** separately to catch telemetry loss while the dashboard stays running.

Performance alerts include the observed duration, current and worst one-minute TPS and average tick time, online players, average ping when available, JVM heap usage and uptime. The recovery message summarizes the incident. At 20 TPS each tick has a 50 ms budget. The one-minute TPS reading may still be low after tick time improves. These measurements cannot identify which plugin caused a slowdown.

With a profiling-capable companion, alerts also include up to three plugins and the leading plugin’s most frequently observed method when a capture overlaps the incident and has at least 20 samples. Expand **Lag profile** under **Server health** for the full breakdown.

Delivery runs in the dashboard while the browser is closed. The dashboard groups pending alerts and retries failures after one and two minutes. Reopen **Notifications** to see the most recent delivery result. Saving changes clears pending messages for that channel. Back up the dashboard encryption key with its database. Subscriptions persist across sign-outs and restarts. Remove subscriptions before retiring an OIDC account because the dashboard does not receive account removal events from the identity provider.

## Server console

### Native terminal with tmux on Linux

Use this mode when Paper runs in tmux on the dashboard's Linux host. The dashboard streams the actual pane through a local bridge and xterm.js 6.0.0. Tab, arrow keys and line editing go to Paper. The browser shares the input line with SSH users. Closing the page detaches its control client. Reopening restores the visible screen and up to 1,000 lines of history.

Update both the dashboard and the host bridge for automatic sizing. The terminal fits the browser panel and rechecks its size when the tab regains focus. With a dedicated single-pane window and automatic tmux sizing, an attached SSH client controls the size Paper sees. Once it detaches, tmux returns to the browser's requested size. While both are connected, long lines and cursor positioning can reflect the SSH terminal's width. Older bridges still work at the shared pane size.

1. In your Paper startup script, use `exec java` in place of `java` on the final launch line, keeping your JVM options and JAR name. If you start from a shell in tmux, run the script with `exec ./start.sh` too. Apply this at the next scheduled server restart. The pane's original PID must belong to Java so the pane closes when Paper stops. Leave tmux's `destroy-unattached`, `exit-unattached` and `synchronize-panes` off. Exit copy mode before connecting.

2. As the account that owns tmux, identify the session, window and pane. The bridge uses the default tmux socket. The example service targets `=paper:0.0` (exact session name, window 0, pane 0).

   ```sh
   tmux list-panes -a -F '#{session_name}:#{window_index}.#{pane_index} #{pane_pid} #{pane_current_command}'
   ```

3. From this checkout on the host, build and install the bridge. Edit the service's `User`, `Group` and `-target` to match your server before starting it. Use the account that owns the tmux session and a group whose members can be trusted with console access.

   ```sh
   docker build --target terminal-bridge --output type=local,dest=./dist .
   sudo install -m 0755 dist/paper-terminal /usr/local/bin/paper-terminal
   sudo install -m 0644 cmd/paper-terminal/paper-terminal.service /etc/systemd/system/
   sudoedit /etc/systemd/system/paper-terminal.service
   sudo systemctl daemon-reload
   sudo systemctl enable --now paper-terminal
   stat -c %g /run/paper-terminal/console.sock
   ```

4. Set `TERMINAL_GID` in Compose's `.env` to the number from `stat`. Configure dashboard OIDC with admin access or set `PPU_PASSWORD`. In your existing Compose service enable the following entries, merging them with your existing settings. Dashboard image upgrades can reuse the installed host bridge.

   ```yaml
   services:
     dashboard:
       image: "ghcr.io/crosis47/papermcdash:${PAPERMCDASH_TAG:-beta}"
       group_add:
         - "${TERMINAL_GID}"
       environment:
         PPU_TERMINAL_SOCKET: /paper-terminal/console.sock
       volumes:
         - "/run/paper-terminal:/paper-terminal:ro"
   ```

5. Run `docker compose up -d --pull always dashboard`. For a reverse proxy, enable WebSocket upgrades on `/api/console/terminal` and preserve the external Host header. Use HTTPS for remote access. Sign in as an admin, open **Console** and try typing `lis` followed by Tab and Enter. If the connection retries, check `journalctl -u paper-terminal -n 30` and the socket's group permissions.

Only the bridge directory needs to be shared with Docker. Access to its socket grants interactive console control. The log viewer and RCON are optional and available separately when configured. Update verification still uses `PPU_CONSOLE_LOG`.

### Server controls and UltimateAutoRestart

#### Install or update the bridge from Console

With `PPU_TERMINAL_SOCKET` configured, dashboard admins see **Install bridge** when the control socket is unavailable or **Update bridge** when a release includes a newer bridge. The container uses a separate host installer socket in the existing shared directory. The installer works even while Paper and the terminal bridge are stopped.

1. Click the button and download **bridge-installer.py**. Copy it to the Linux host. For an existing standard systemd installation the helper reads the service user and keeps the tmux target. For a new installation the defaults are `minecraft` and `minecraft:0.0`. Override them with `--user` and `--target`.
2. Run `sudo python3 -I bridge-installer.py --launcher /absolute/path/to/start.sh` once. Use your actual executable detached tmux launcher. Omit `--launcher` if the service already has `PAPER_START_SCRIPT`. This step enables `papermcdash-bridge.socket` under `/run/paper-terminal`. Share that directory with the dashboard using the group and read-only mount above.
3. Select **Check again**, then confirm. The host downloads the matching Linux amd64 or arm64 binary from PaperMCDash GitHub Releases, verifies its SHA-256 checksum, restarts the bridge, and checks its control socket. If the new service fails verification, the installer restores the previous binary. The terminal reconnects automatically.

The installer requires systemd, Python 3, tmux and the standard `/usr/local/bin/paper-terminal` and `/run/paper-terminal/console.sock` paths. Restrict socket group membership to trusted admins. Disable future installations with `sudo systemctl disable --now papermcdash-bridge.socket`. For manual installation, follow the steps below.

#### Manual bridge configuration

The Console banner checks the Java process in the configured tmux pane every three seconds. **Running** means Java owns the pane. Paper may still be loading plugins. The controls use a separate socket beside the terminal socket and work while the browser terminal is disconnected. If the host bridge is unreachable, the banner shows an unknown state and disables the buttons.

Install the updated dashboard and host bridge together. Reuse your existing socket directory mount and group. For an existing systemd installation, run `sudo systemctl edit paper-terminal` and add the following under the service section, substituting the path to **your detached tmux launcher**.

```ini
[Service]
Environment=PAPER_START_SCRIPT=/srv/minecraft/start.sh
KillMode=process
ExecStopPost=/usr/bin/rm -f /run/paper-terminal/console.sock.control
```

Use the actual socket path with `.control` appended. Run `sudo systemctl daemon-reload` and `sudo systemctl restart paper-terminal`. The service must be able to execute the launcher as the tmux account. Keep the launcher outside directories that the dashboard can edit.

- **Start** runs that fixed executable in its own directory. It must create or resume the configured detached tmux pane, launch Java and return. A script that directly runs Java in the foreground needs a wrapper. For example, a launcher for `=paper:0.0` can run `exec tmux new-session -d -s paper -c /srv/minecraft 'exec ./run-paper.sh'` where `run-paper.sh` ends in `exec java …`. Start is disabled until a launcher is configured.
- **Restart** sends `uar now <interval> [reason]` to the shared Paper prompt, replacing any unfinished line. Confirm the preview in the dialog. UltimateAutoRestart owns the countdown and calls its configured restart commands. Verify the plugin reply and configure Paper's restart script to bring back the same tmux target. The dashboard reports delivery separately from the actual restart. [UltimateAutoRestart commands](https://norska.dev/docs/free/uar/cmds/)
- **Stop** sends SIGTERM to the verified Java process after confirmation. Paper runs its shutdown hooks and saves the worlds.

The restart dialog defaults to 60 seconds and an empty reason. Override either value per request or set these defaults in the dashboard service's Compose `environment` and recreate the container.

```yaml
PPU_RESTART_INTERVAL: "300"
PPU_RESTART_REASON: "Plugin updates"
```

The interval accepts positive seconds or `HH:MM`. The optional reason accepts a single line up to 256 UTF-8 bytes.

### Dashboard layout

The dashboard adjusts as you resize the window. It keeps the server health overview and plugin update filters in view when space allows, then opens **Tick performance**, **Network bandwidth** and **Plan history** in that order. On very short screens, **Server health** can collapse to its heading.

Open or close a panel to save that choice in this browser. Other panels still adjust automatically. Choose **Fit to window** to clear saved panel choices and restore automatic sizing. Selecting a release category opens **Plugin updates**. Use **Database** for MariaDB metrics and **Install history** for pending updates, verification and rollback.

#### Chart controls

Choose a time range to keep a rolling window in view. Drag horizontally across a chart in either direction to zoom into a fixed interval. Related graphs on the page share the selection. Click **↺ Live** or double-click a graph to return to the previous rolling window. New readings continue to arrive while you inspect an interval.

Dashboard health and Network charts offer ranges from 15 seconds to 10 minutes. Tick duration has a separate range from 2 seconds to 1 minute. Longer ranges fill as the tab collects readings. Empty space indicates missing history. Database charts use the available saved history and support the same drag and reset controls.

### Paper server updates

Open the **Paper** button next to **Check for updates** to compare the current build with the newest stable Paper build for the same Minecraft version. Expand a build to see the commit messages and links published by [PaperMC](https://docs.papermc.io/misc/downloads-service/). The dashboard checks at startup, during scans and when the companion reports a different build. Repeated scans within a minute reuse the previous check. Under **Notifications → Server activity**, enable **Paper updates available** to receive one alert per new stable build on each selected channel.

Install the updated companion and restart Paper for automatic build detection. Alternatively, set `PPU_MINECRAFT` and point `PPU_PAPER_JAR` at a readable copy of the installed server JAR. In Docker, enable the matching read-only mount and environment variable in `compose.example.yaml`. The dashboard compares its SHA-256 with the official build list. This identifies the file on disk, which can differ from the running server. A live companion takes priority. With only the Minecraft version, you can read release notes, but staging and alerts require a known build. Forks and unnumbered builds reported by the updated companion are excluded.

Set `PPU_PAPER_UPDATES=notify` if your startup script already downloads Paper. This keeps checks and alerts enabled and disables staging. Use `off` to disable both. Offline mode also disables Paper checks and staging.

In the default `stage` mode, an administrator or a direct localhost user without authentication can select **Stage Paper**. PaperMCDash rechecks the build, downloads the official server JAR, verifies its size and SHA-256, and saves one copy under `paper/` in the dashboard data directory. The filesystem must support hard links. **Staged file details** shows its location. Use **Download staged JAR** to retrieve it from a container or **Remove staged copy** to discard it.

Staging leaves the startup script, active server and plugin queue untouched. A restart alone will not apply the update. Back up the server, stop it, replace the server JAR your launcher uses with the staged copy under the same filename, then start the server and check the reported build. Keep the previous server JAR and backup until you verify the update.

### Paper companion

Place one copy of `papermcdash-companion-<version>.jar` in Paper's `plugins/` folder and restart Paper. Use the matching dashboard release. The plugin targets Paper 1.21.11 and newer and was tested on Paper 26.3. To build locally with Java 21 or newer and Maven, run `mvn -f companion/pom.xml package` and use the JAR in `companion/target/`.

#### Companion configuration and reload

After editing `plugins/PaperMCDash/config.yml`, run `dashreload` in the server console or `/papermcdash reload` in game. Both forms require `papermcdash.reload` (operators by default). Reload applies all companion settings, including the live URL, Plan history, LAN ping filtering, automatic profiling and player and socket monitoring. Unchanged monitors keep their counters. Turning monitoring off clears the corresponding counters. Replacing the plugin JAR still requires a Paper restart.

The companion checks `config-version` at startup and on reload. Unversioned configs start at version 0. When upgrading or restoring missing keys, it creates a `config.yml.v<old-version>-*.bak` backup beside the file and adds the bundled defaults. Existing values and extra keys are retained. Current, complete files are left untouched. Leave the version number to the companion.

If a file is malformed, contains duplicate settings, fails validation or uses a newer config version, correct the file and run `dashreload` again. A failed reload leaves the active settings in place. At startup monitoring waits for a valid configuration.

#### Live player list

Choose **Server health → View players** to search online names and sort by name or ping. The side panel updates with the health feed. It shows each player's ping in milliseconds and marks anyone excluded from the average because of a local or unavailable address. The summary covers everyone online, even during a search.

The dashboard shows the list to admins and direct localhost users on installations without authentication. Read-only dashboard viewers receive aggregate metrics only. The updated companion includes the latest names and pings in its WebSocket reports and in `plugins/PaperMCDash/health.json`. Restrict access to that file accordingly. The roster contains no IP addresses.

#### Network bandwidth

**Server health → Network bandwidth** shows incoming and outgoing traffic in bits per second over the selected range, initially two minutes. The companion samples network counters about once per second on the Paper host or container. The solid blue and dashed orange lines share a scale set by the highest rate in either direction.

The totals include other applications using the same interfaces. Loopback is excluded. Virtual adapters and bridges can count traffic more than once. The graph appears after two usable counter readings and stays hidden on older companions or systems without supported counters. Counter resets and interface changes leave gaps. Interface names stay local.

On Linux the companion reads `/proc/net/dev` in the server's network namespace, with `/sys/class/net` as a fallback. Windows and other platforms refresh cached OSHI counters and check for new adapters about every 30 seconds. No configuration changes are needed. See the [bandwidth benchmark](companion/BANDWIDTH.md) for measurements and reproduction steps.

Open **Network** for the host graph and a breakdown of traffic. Only users with player roster access can view the following details. Use the matching companion and restart Paper after updating it.

- **Player traffic** graphs incoming and outgoing game traffic combined by packet category. Select an online player or all players. The graph follows the host bandwidth time range. History builds in the open tab. The table shows current rates and shares. Categories are inferred from packet classes. Traffic that cannot be classified appears under Other packets.
- **Online players** ranks active sessions by rate, bytes transferred or name. Received and sent are from Paper’s perspective. Monitoring starts at join or companion enable and ends on disconnect or plugin restart. The counters measure play frames after compression when enabled, before length prefixes and transport overhead. Login, proxy overhead and Bedrock translation are outside this measurement. Local Floodgate or Geyser detection can identify Bedrock sessions. Java protocol also includes undetected proxy connections.
- **Plugin channels** groups custom payloads by registered channel owner or a known namespace such as VoxyServerSide’s `lss:`. Select a player above to narrow the table. Counts are already included in player traffic. A channel label is a hint, since other plugins or clients can send on the same channel. The companion tracks up to 24 named channels per connection and groups additional names together.
- **Plugin sockets** is optional. Set `plugin-sockets: true` in `plugins/PaperMCDash/config.yml` and run `dashreload` to enable JVM Flight Recorder socket events. The table counts bytes since monitoring started, including loopback. It recognizes BlueMap’s built-in web server and attempts to match plugin packages, HTTP clients and MySQL or MariaDB drivers on the call stack. Asynchronous work may lose the originating plugin. External web servers, CDN traffic and other processes are outside the JVM. These counters can overlap player and host traffic. Do not add the three totals.

**SQL attribution** uses MySQL or MariaDB driver frames to identify database traffic. Each SQL row lists the matching methods observed since socket monitoring started. A plugin package or class loader can identify code outside the main plugin package, including bundled pool libraries. If the stack lacks a unique owner, a worker or pool name beginning with a distinct enabled plugin name can provide an estimated match. For example, `Plan Connection Pool-1 housekeeper` points to Plan. A generic `HikariPool-1` worker alone does not identify a plugin.

**Unattributed · SQL** keeps traffic with no identifiable owner or conflicting matches. The dashboard counts each transfer once in the socket table. The JVM socket events do not identify a database schema. Multiple plugins can share a database connection, so the companion never assigns traffic based on the server address alone.

Player monitoring defaults to enabled. Set `player-traffic: false` and run `dashreload` to disable the connection observers. They rely on Paper and Netty internals and may be unavailable on a modified server. They count sizes without saving packet contents. Socket recording defaults to disabled because recording all socket events and stack traces can increase overhead. JVM recording data may temporarily contain socket addresses and stack traces on disk. Only source labels, match methods, byte counts and timing are exported for socket events. Protect `plugins/PaperMCDash/health.json`, which also contains names, channel identifiers and session totals. Oversized reports drop network details to preserve the health feed.

#### Plan history

When Plan (Player Analytics) is enabled on the same Paper server at startup, **Server health** and TPS/MSPT incident and recovery notifications include the latest recorded minute of peak players, entities, loaded chunks and TPS. The comparison averages available samples from the preceding hour, excluding the latest minute. It appears with at least five prior samples. Check the sample age when investigating lag. A sample can predate the incident, and changes in counts alone cannot identify its cause.

The companion uses Plan's QueryService with a read-only query scoped to this server's UUID. A separate worker checks every 30 seconds. No Plan web login, database credentials or player records are needed. Tested with Plan 5.9.3904. If Plan is missing, incompatible or more than three minutes behind, live monitoring continues without the comparison. To opt out, set `plan-history: false` in `plugins/PaperMCDash/config.yml` and run `dashreload`. Existing configurations default to enabled.

#### Main-thread profiling

After two consecutive readings below 18 TPS or at least 50 MSPT, the companion samples Paper’s main thread for eight seconds. Sampling starts before the dashboard’s notification threshold so the alert can include useful evidence. It occurs even without an open dashboard or notification subscription. Three healthy readings rearm automatic capture. Captures start at most once per minute. Set `auto-profile: false` in `plugins/PaperMCDash/config.yml` and run `dashreload` to disable automatic captures. Run `dashprofile` in the server console for a manual capture with the same cooldown.

The companion samples approximately every 18–32 ms from a background thread. Each stack counts toward at most one plugin, using the innermost frame with a uniquely identifiable plugin class loader. Expand the latest profile in **Server health** to see up to five plugins, each plugin’s share of all samples, and its most frequent method. The remaining samples may include server work, idle time, other plugins or unrecognized loaders. Only the latest aggregate is kept in `health.json`. No raw stacks are sent or uploaded.

A high share can indicate expensive work or time spent waiting inside a plugin call. Use the results as leads for investigation. Sampling cannot establish CPU ownership, diagnose background tasks or capture a freeze that prevents the first slow readings from arriving.

#### Health readings

The Dashboard charts individual ticks over the last ten seconds by default. It also shows short-term TPS (about half a second), TPS for 5 seconds and 1, 5 and 15 minutes, and average, minimum and maximum MSPT over 5, 10 and 60 seconds. Hover over a row for its tick count. Windows use available readings during warm-up. The CPU readings cover the system and Java process. Heap shows used, committed and maximum memory. The health rating and alerts continue to use Paper’s one-minute TPS and average tick time.

For Bedrock players connected through local Geyser, **View players** shows the Bedrock client’s round trip to Geyser. The companion reads Geyser’s session ping directly. Geyser ping forwarding can stay disabled. If Geyser has no positive reading, or Floodgate identifies a Bedrock player without an accessible Geyser session, the roster shows **Unavailable** and excludes that reading from averages and latency alerts. Connections that neither API identifies use Paper’s ping.

The companion defaults to `exclude-lan-ping: true`. It excludes loopback, private IPv4, unique-local IPv6, link-local and unavailable player addresses from the ping average only. The count beside ping shows how many online players contributed. A dash means there are no eligible measurements. LAN players still count for capacity, empty-server alerts and restarts. The filter uses Geyser’s upstream address when available and otherwise uses the address Paper sees. If a proxy masks all clients with its own private address, configure player IP forwarding or set `exclude-lan-ping: false` in `plugins/PaperMCDash/config.yml` and run `dashreload`. Existing config files can add this option directly.

| Rating | Threshold |
| --- | --- |
| Lagging | TPS below 18 or MSPT at least 50 |
| Under load | TPS below 19.5 or MSPT at least 40, unless already lagging |
| Healthy | Neither threshold reached |
| Unavailable | No fresh readable report |

The tick-end listener records a timestamp and duration in a fixed buffer. Bukkit player and server reads stay on Paper’s thread. A worker calculates the rolling values, encodes data and handles network and disk I/O. When a browser watches the live dashboard, the companion batches tick readings about every 250 ms and refreshes player ping every 10 ticks. With no live viewers the feed drops to about one update per second.

Health and network graphs scroll between reports. They buffer about half a second for direct WebSocket readings, 1.4 seconds for file readings over WebSocket and 2.2 seconds during HTTP fallback. The summary metrics show the latest report. Playback stops at the last available reading. With reduced motion enabled, charts update as snapshots.

Tick duration bars use fixed 50 ms slots. During catch-up the tallest reading in a slot stays visible, while the number above shows the latest completed tick in playback. Missing ticks and long stalls can still leave gaps.

**Tick consistency** uses the companion’s rolling 60-second sample, including ticks outside the graph. Hover or focus any reading for its definition and thresholds. The 95th and 99th percentiles show the time within which at least 95% and 99% of observed ticks finished. Exactly 50 ms counts as within budget. The longest streak counts consecutive ticks over budget. The denominator reflects ticks actually observed, including during startup. Older companions omit this panel until upgraded.

Green means healthy, amber means watch and red suggests investigation. The live dashboard checks TPS, average processing time and repeated overruns together before applying warning colors. A single high maximum or a brief dip in live TPS can stay green. The graph still shows the measured height above the 50 ms line. Historical Plan readings and notification rules are independent.

The dashboard enables warnings when at least two signs agree (low TPS, elevated processing time or repeated overruns), or when both 5-second and 1-minute TPS fall below 19.5. Stronger evidence can trigger colors on its own, including TPS below 18 over either window, average processing time of 50 ms or more, five consecutive overruns, or at least 5% of ticks over budget. A 99th percentile of at least 75 ms with at least 1% over budget also qualifies. Percentage checks require three or more overruns.

Once confirmed, individual readings use their own thresholds. Average time and the 95th percentile change at 40 and 50 ms, the 99th percentile at 50 and 100 ms, and individual peaks at 75 and 200 ms. Overrun frequency changes at 1% and 5%, and streaks at 2 and 5 ticks.

The companion connects to `ws://127.0.0.1:8080/api/health/push` by default. If the dashboard listens elsewhere, set `live-url` in the companion config and run `dashreload`. Use `wss://your-dashboard.example/api/health/push` for other hosts. Only loopback supports plain WebSockets. The dashboard must be able to read `plugins/PaperMCDash/live.key` from the same plugins directory. The companion rotates this key at startup and the endpoint only accepts telemetry. Keep the key private and use matching file permissions. A reverse proxy must allow WebSocket upgrades and pass the `X-PaperMCDash-Key` header.

Set `live-url: ''` to use files only. The companion refreshes `plugins/PaperMCDash/health.json` about every five seconds while connected and about every second otherwise. The dashboard automatically falls back to this file and treats samples older than 15 seconds as stale. Keep the existing read-only plugins mount. For monitoring while empty, set `pause-when-empty-seconds=-1` in `server.properties` and restart Paper if necessary.

Each page opens a read-only WebSocket at `/api/live` for the data it needs. Files uses `/api/files/live` for the current folder. Health readings, MariaDB samples, log lines, error groups and folder changes stream directly. For changes such as plugin scans and install history, the browser fetches the affected data over HTTP when notified. An open editor keeps your unsaved text. The sidebar shows connection status. If the connection drops, the browser checks for updates over HTTP and reconnects automatically.

Reverse proxies should forward WebSocket upgrades and preserve the external Host header. The older `/api/health/live` endpoint remains available. The companion feed and interactive terminal use separate connections.

#### Restart when empty

1. Check that `settings.restart-script` in `spigot.yml` points to a working script that relaunches Paper in the same tmux target. The plugin checks that the script exists. Test the launcher separately.
2. For dashboard buttons, update the authenticated `paper-terminal` bridge along with the dashboard. Health reporting works without the bridge.
3. After queuing JARs, choose **Restart when empty** on the dashboard. The companion waits for 30 continuous seconds with zero online players. A join resets the timer. **Cancel restart** clears this request and leaves the JARs queued. The dashboard shows confirmation from the next plugin report.
4. Alternatively, run `papermcdash:dashrestart wait` or `papermcdash:dashrestart cancel` at the Paper console. These are console-only commands.

The companion checks the online player list again immediately before requesting Paper's native restart. Closing the dashboard leaves the request active. Restarting Paper or disabling the plugin clears it. This is independent of UltimateAutoRestart, so existing UAR schedules can still run. The regular Console restart button continues to use UAR.

### Errors and crash reports

**Errors** updates groups as lines arrive in the current Paper log. The crash report list updates when reports appear or disappear. Pick a dated rotation, including a `.log.gz` archive, to scan it on demand. Use **Refresh** to rescan an archive. Filter by severity, plugin, message or exception, sort by any column and expand a group to inspect its latest example. The first and last times are from the selected log. **Open log** opens the same file in **Logs**.

Groups use the severity, source hint, message and exception, ignoring timestamps, UUIDs and changing task numbers. Source labels come from log text and may identify a logger rather than the responsible plugin. The scan reads the latest 16 MiB of a plain log or the first 16 MiB of a decompressed archive. It keeps up to 500 groups, skips lines over 64 KiB and marks partial scans. Examples are limited to 8 KiB.

The same page lists Paper server reports named like `crash-2026-12-20_11.11.11-server.txt`, newest first. Choose a report to read up to 2 MiB. If the configured log is in a directory named `logs`, the dashboard looks for `crash-reports` beside that directory. Set `PPU_CRASH_REPORTS` or `-crash-reports` to override it or enable reports without logs. In Docker, mount the server’s crash report directory read-only and point the setting at the path inside the container. Both features use the same access restrictions as Logs. Check reports for private information before sharing them.

### Log viewer and RCON

Open **Logs** to follow the configured live log under `latest.log` or browse dated Paper rotations, including compressed archives. Search scans the entire selected file and pauses live following. Toggle severity buttons to hide levels, or enter comma-separated text in the exclusion field to hide matching lines. Filters ignore case. **Previous** and **Next** page through results. The list updates automatically after a rotation. Use **Refresh logs** to reload it manually.

Select **Whitelist denials only** to search the selected log for players who could not join. Click the username beside a matching line to copy it. Turn **Follow latest** back on to watch new denials. To receive alerts, enable **Notifications → Players → Whitelist denials** on your preferred destination. Leave the player filter blank to include unfamiliar names. The dashboard sends at most one alert per username per minute, without IP addresses. It watches new lines in `PPU_CONSOLE_LOG` and recognizes common English Paper whitelist messages and the `multiplayer.disconnect.not_whitelisted` key. Custom disconnect messages without a recognizable whitelist reason or username may be missed. No companion update is required.

Choose **+ Add filter** to compare a message, full line, plugin tag or level. **Message** skips the Paper timestamp, thread, level and leading bracketed plugin tag. **Full line** keeps them. Choose **Match all** to require every rule or **Match any** to accept one or more. Quick search, exclusions and the severity buttons still apply to both modes.

- **Equal** and **Not equal** compare the entire selected field.
- **Like** and **Not like** find plain text anywhere. When a pattern includes wildcards, it matches the whole field. Use `%` for zero or more characters and `_` for one character.
- **Starts with** and **Ends with** also have negative options.

For example, use **Match all** with **Plugin tag → Equal → VoidGen** and **Message → Not like → loaded** to show tagged VoidGen lines without “loaded”. With **Follow latest** enabled, rules apply to the live tail. Turn it off to filter the entire current log.

Open **Console** to view recent Paper log output and, when RCON is configured, send commands. The console starts with the last 64 KiB of the configured log. The dashboard checks for new lines every 350 ms while connected and streams them to the browser. It follows Paper's new `latest.log` after a restart.

```sh
go run . -plugins "/path/to/paper/plugins" -console-log "/path/to/paper/logs/latest.log"
```

For Docker, add a read-only mount for the **directory** containing the log and set the path inside the container. Mounting the directory lets the updater see a replacement `latest.log`.

```sh
--mount type=bind,source=/path/to/paper/logs,target=/paper-logs,readonly \
-e PPU_CONSOLE_LOG=/paper-logs/latest.log
```

Logs are available to OIDC admins, or in deployments without dashboard OIDC, on a direct local connection or with a dashboard password.

To enable commands, set `enable-rcon=true` and a strong `rcon.password` in Paper's `server.properties`, then restart Paper. Set `PPU_RCON_ADDRESS` to the host and port reachable from the updater (for example, `127.0.0.1:25575` for a shared host, or `paper:25575` on a private Docker network). Set `PPU_RCON_PASSWORD` to Paper's RCON password and configure dashboard OIDC or set `PPU_PASSWORD`. RCON grants full server-console access and carries credentials and commands without encryption. Keep it on loopback or a private network and use HTTPS for remote dashboard access. RCON replies appear under **Commands** and the log pane continues to show Paper's output independently.

## Server files

Set `PPU_FILE_ROOTS` to a JSON object mapping names in **Files** to absolute paths on the dashboard host. In Docker, use paths inside the container. Mount directories read-only when they only need browsing and downloads.

For admin uploads to **Plugins → update** with `PPU_FILE_ROOTS='{"Plugins":"/plugins"}'`, keep `/plugins` read-only and add this entry under `dashboard.volumes` after creating the host folder.

```yaml
- "${PAPER_DIR}/plugins/update:/plugins/update:rw"
```

Keep the existing `/paper-update` mount and `PPU_UPDATE_DIR` for the update queue. Docker applies access modes separately to each mount, so the queue mount alone leaves the Files path read-only. Run `docker compose up -d dashboard` to apply the change. Paper can install JARs placed here on restart.

For example, to allow edits throughout the plugins folder while keeping logs read-only, use separate roots.

```yaml
environment:
  PPU_FILE_ROOTS: '{"Plugin configs":"/paper-configs","Server logs":"/paper-logs"}'
volumes:
  - ./paper/plugins:/paper-configs
  - ./paper/logs:/paper-logs:ro
```

Use the arrows in the folder pane to expand directories while keeping the current folder open. **Search this folder** filters file and folder names in the current directory. Sort the details list by name, date modified, type, or size. Select a file to preview or download it. Double-click or press Enter to open a file or folder. Admins can use **New folder** to create a directory in the current folder.

Text previews show up to 1 MiB of UTF-8 text. The file browser skips symlinks and special files. Dashboard OIDC admins can read and change files in configured roots. With dashboard OIDC disabled, reads require the dashboard password, a direct local connection, or a file admin session.

For file-only sign-in on a deployment without dashboard OIDC, register a confidential OpenID Connect web client that supports authorization code flow with S256 PKCE. Register the exact callback URL with the provider and set these environment variables.

| Environment | Value |
| --- | --- |
| `PPU_FILE_OIDC_ISSUER` | Provider issuer URL used for discovery |
| `PPU_FILE_OIDC_CLIENT_ID` | Web client ID |
| `PPU_FILE_OIDC_CLIENT_SECRET` | Web client secret |
| `PPU_FILE_OIDC_REDIRECT_URL` | Public callback URL, such as `https://paper.example.com/api/files/callback` |
| `PPU_FILE_OIDC_ADMIN_SUBJECTS` | Comma-separated `sub` claim values for file admins |

The dashboard discovers the provider at startup. File-only sessions use the same cookie lifetime as dashboard sessions. Use **Sign out** on the Files page to end the session.

Admins can drop one or more local files into the file list to upload to the current folder, or onto a folder in the list or sidebar to upload there. **Upload** also accepts multiple files. Each file can be up to 64 MiB. Uploading whole directories is unsupported. The dashboard confirms each replacement and asks again if the destination changes. Canceling skips that file and continues the batch.

Right-click a file or folder for actions, or right-click empty space for folder actions. Admins can rename with **F2**, copy with **Ctrl+C**, and paste with **Ctrl+V** in the file manager. Paste into the current folder or right-click a destination folder and choose **Paste**. Pasting a duplicate in the current folder creates a numbered copy as needed. Copies do not overwrite existing files.

Select a file or empty folder and press **Delete** or choose **Delete** from the menu. Check the server path before confirming. Deletion is permanent. Nonempty folders must be emptied first.

File admins can drag a file or folder from the list onto a folder row, a folder in the tree, a breadcrumb, or the **Up** arrow to move it. The destination highlights when you can drop. Moves stay within the same configured root and refuse name conflicts. Use **Copy** and **Paste** between roots.

Drag a file row onto **Download** or click **Download**. You can also drag the row or Download link directly to your desktop in browsers that support file drops outside the browser. If that fails, click **Save as…** or drag the row onto it to choose a local destination. This option appears when the browser provides a save picker. Downloading leaves the server copy in place.

### Editing and restoring files

Open a UTF-8 file of up to 1 MiB. The language selector starts with the filename extension. Choose another language for files with ambiguous extensions such as `.conf`. The choice applies to highlighting and validation for the current editing session.

| Extensions | Editor behavior |
| --- | --- |
| `.yml`, `.yaml`, `.json`, `.mcmeta`, `.jsonc`, `.toml`, `.xml` | Live syntax checks and validation on save. Minecraft metadata uses JSON. JSONC accepts comments and trailing commas. |
| `.ini`, `.properties` | INI checks section headers and key/value assignments. Java Properties permits bare keys and checks Unicode escapes. |
| `.conf`, `.hocon` | HOCON syntax checks skip standalone include directives and leave substitutions unresolved. |
| `.sh`, `.bash`, `.profile`, `.bashrc`, `.bash_profile`, `.bash_logout`, `.bash_aliases` | Shell and Bash highlighting and syntax checks without running scripts. A Bash shebang selects Bash for `.sh` files. Otherwise `.sh` defaults to POSIX shell. Change the language in the editor if needed. |
| `.md`, `.markdown`, `.txt` | Markdown highlighting or plain text editing without syntax checks. |
| `.log` | Read-only preview with severity colors. |

Use **Ctrl+F** to search and replace, including regular expressions. **Full screen** enlarges the editor. **Review changes** compares the open version and the draft side by side. Press **Ctrl+S** or **Save** to write the draft. If another process changed the file, copy any edits you need before reloading it.

Before each editor save, the dashboard stores the previous contents in its private SQLite database. It keeps the latest 20 backups per root path and filename. **Restore backup** loads a version for comparison. Saving it backs up the current file first. Upload replacements use the separate upload confirmation flow.

The bundled editor works offline. To rebuild it after changing its source, run `npm ci` and `npm run build` in `tools/yaml-editor`, then rebuild the Go application.

Give the dashboard user write access to the containing directory, and make sure the Paper user can read uploaded or replaced files. New uploads use mode `0644` on Unix and require hard-link support on the writable filesystem. A separate process writing to the destination can still race the final filesystem replacement.

## Source credentials

Open **Repositories** and select a provider to enter, replace, or remove a credential. Changes take effect on the next scan. A saved value overrides its environment variable. Removing the saved value restores the environment variable when one is set.

| Source | Credential | Environment variable |
| --- | --- | --- |
| Modrinth | Personal access token | `PPU_MODRINTH_TOKEN` |
| Hangar | API key | `PPU_HANGAR_API_KEY` |
| GitHub | Personal access token | `PPU_GITHUB_TOKEN` |
| GitLab.com | Access token with `read_api` access | `PPU_GITLAB_TOKEN` |
| Codeberg | Access token with `read:repository` access | `PPU_CODEBERG_TOKEN` |
| CurseForge | API key | `PPU_CURSEFORGE_API_KEY` |

GitHub tokens can raise the API rate limit. A CurseForge key enables its current API, including Minecraft Mods lookups. SpigotMC via Spiget, BukkitDev via ServerMods, and GeyserMC use public endpoints. Lookups that support anonymous access can run without credentials.

When a plugin has no GitHub link, the dashboard searches GitHub for public repositories in batches. It compares repository owners locally against the JAR's authors, manifest vendor, GitHub profile, main class package and matching Maven coordinates. Without owner evidence, a suggestion requires a unique name match among the returned Java, Kotlin or Scala projects and a Minecraft-related description or topic. Review **Author unverified** suggestions before choosing a source. Search limits are separate from GitHub release checks.

GitLab project search runs during source discovery even when no plugin tracks GitLab. If an authenticated public search receives an ordinary HTTP 403, the dashboard retries that search anonymously and uses anonymous discovery for the rest of the scan. Project release checks keep using the configured token. A project-specific denial affects only that project. Rate limits, browser challenges and HTML denial pages stop further GitLab requests for the scan. Check **Repositories → GitLab.com** for the specific issues.

The dashboard reports where each credential is configured and never returns its value. Saved values are encrypted in SQLite using `provider-credentials.key` in the state directory. Keep both files private and include both when moving that directory. For remote access, serve the dashboard over HTTPS and use dashboard OIDC or `PPU_PASSWORD`. Docker setups where requests reach the app from a bridge address also require dashboard authentication for the settings screen.

## Read the results

| Status | Meaning |
| --- | --- |
| Exact file match | A provider lists the same SHA-512 or SHA-256 for the JAR. This can identify renamed JARs and files published for several platforms. |
| Confirmed source | An admin chose a project URL. This records which project to track. |
| Suggested match | A recognized project link came from the JAR metadata and is available for review. |
| Unknown | Discovery found no confirmed source. The plugin can still be inventoried. |
| Locally managed | An admin opted out of release checks for the plugin. |

The **Plugins** page lists installed plugins, versions, authors, and sources. Select a row to open the side panel to compare each source's versions, review the source evidence, and pick which project to track. The inventory's release status follows the tracked project. Results from a catalog search stay suggestions until you confirm the source or the publisher's checksum verifies the installed JAR. If the newest stable version differs from the latest compatible release, both are shown. Missing compatibility data is labeled **Compatibility unknown**, and a version that lists other Minecraft releases is labeled **Minecraft version not listed**.

Open **Dashboard** to see all candidate releases from tracked sources. Select a status count to filter the list, search by plugin, filename or version, or sort by publication date. **Available** shows verified newer releases. Major, minor and patch labels describe numeric version changes only. **Needs review** shows other tracked releases with uncertain version or compatibility information. You can open the upstream release or plugin details, download a JAR when an eligible release has a direct link, and skip or restore a specific version. The updater saves skipped versions in SQLite, scoped to the plugins directory and upstream release. The download action opens the publisher's download in your browser for manual installation.

Select individual releases or use **Select eligible** for all visible compatible releases with a single direct download or a verified staged JAR. **Queue selected for restart** confirms the list once, reuses staged files and reports how many were queued. If a downloaded JAR needs extra review, the dashboard asks for approval during the same operation.

**Review** shows the installed and proposed versions, the Minecraft compatibility result, and the evidence for the tracked source. **Release notes** opens the version page on Modrinth, Hangar, GitHub, GitLab, or Codeberg. When the updater only has a general upstream link, the action is **View upstream**.

### Stage, queue, and roll back a JAR

1. Open **Updates → Review** and check the artifact and Paper queue destination. **Download and queue for restart** fetches a JAR supplied by the tracked provider. When a repository release has several eligible JARs, choose one in the review dialog. The dashboard checks the Paper or Bukkit descriptor, the plugin name, and any published checksum for the selected artifact.
2. Verified JARs are queued automatically after staging. If the release or artifact needs review, confirm the JAR and destination when prompted. Declining leaves the JAR staged. Use **Queue for restart** in **Install history** to approve it later or retry a failed queue operation. The updater saves and verifies the original JAR in its data directory before publishing the replacement. The queue preserves the installed filename, including custom names.
3. Restart Paper normally. The dashboard checks the installed SHA-256 after Paper consumes the queue. With `PPU_CONSOLE_LOG` configured, it uses Paper's startup log to report whether the expected version enabled or Paper reported a load or enable failure. A matching JAR with insufficient startup evidence is shown as **Installed · Startup unconfirmed**.
4. Select **Queue previous JAR** in the history and restart Paper again to restore the backed-up JAR. Plugin data and configuration migrations require their own recovery. Keep the updater's data directory to retain staged files, backups, and history.

Before Paper restarts, choose **Unstage** on a release or in **Install history** to remove a staged update or withdraw a queued update or rollback. This keeps the installed JAR and backups. A separately scheduled restart will still run.

Install history marks successful installs and rollbacks as archived 14 days after the dashboard confirms that Paper enabled the plugin and completed startup. This measures time since confirmation, not continuous uptime. Older records without a confirmation timestamp start their 14 days when the database is first opened after upgrading. Pending, unconfirmed and failed attempts appear above the verified installs on **Install history**.

If you replaced a JAR manually, choose **Dismiss** under **Install history → Pending and unconfirmed updates** to clear an unconfirmed, failed or externally changed install. This stops startup checks for that attempt and leaves installed files, queued files and backups untouched. Select **Dismissed attempts** in the history filter to review the original outcome and evidence. Dismissal does not verify the install.

Open **Install history** to search all verified installs by plugin, JAR, version or provider. Choose **Archived only** to see older entries. Archiving keeps startup evidence and backups available under the same rollback checks.

Direct staging covers Modrinth, free JARs mirrored by Spiget for SpigotMC, GitHub Releases, hosted Hangar JARs, BukkitDev, CurseForge, GitLab.com, Codeberg, GeyserMC, LuckPerms, Guizhan Resources, Blob Builds, and the supported Jenkins and Maven hosts when the release supplies a usable artifact. SpigotMC's published version must match the descriptor version from the mirror. When a provider supplies only a listing or hands off to an unsupported host, open the upstream release and use **Queue selected JAR for restart** in release review or plugin details.

### Premium SpigotMC updates

1. For a tracked SpigotMC release marked **Premium** by Spiget, click **Download from Spigot**. Sign in on SpigotMC and download your purchase. PaperMCDash never needs your Spigot password or session cookies.
2. Drop one JAR onto that update row or click **Drop or choose JAR**. If the download is a ZIP, extract the plugin JAR first.
3. PaperMCDash checks the plugin name and advertised version. These checks cannot authenticate the publisher. Confirm the source, compatibility and destination before approving the restart queue. The dashboard backs up the installed JAR and queues the replacement under its existing filename. Declining leaves the JAR staged until you queue it or choose **Unstage**.

The Paper update folder defaults to `plugins/update`. If Paper uses a custom folder, point `PPU_UPDATE_DIR` or `-update-dir` at that same directory as seen by the updater. Paper and the dashboard must both have access to the queue directory. The queue filesystem must support hard links so the updater can publish a complete file without replacing an existing queue entry.

In Docker, keep the inventory and logs read-only. Add a writable mount for only the update folder and configure dashboard authentication for admin access. For example, add the following to the Docker command above after creating the host queue directory.

```sh
--mount type=bind,source=/path/to/paper/plugins/update,target=/paper-update \
--mount type=bind,source=/path/to/paper/logs,target=/paper-logs,readonly \
-e PPU_UPDATE_DIR=/paper-update -e PPU_CONSOLE_LOG=/paper-logs/latest.log -e PPU_PASSWORD
```

Set `PPU_PASSWORD` in the environment before running the command. The container's updater user needs write access to the queue directory and read access to the other mounts.

Open **Sources** to review unresolved plugins, compare alternate providers, or change the tracked source. The page lists provider failures from the latest scan and explains when a key or token is required, might help, or is already in use. A specific repository failure also appears beside that source in the plugin’s details.

When a rate-limited response includes a retry time, the Sources page and source details count down to it. The countdown uses the provider's `Retry-After` header or a supported GitHub or GitLab reset header. An elapsed countdown means the provider's reported wait has passed. Run another check to see whether requests now succeed.

| Source | Discovery and release previews |
| --- | --- |
| Modrinth | Checks SHA-512, then previews stable releases for the configured Minecraft version and a Paper-family loader. |
| SpigotMC | Searches up to 100 Spiget results. Ranks project names using website and publisher evidence, including author and Java package matches. Titles with subtitles require supporting evidence. |
| BukkitDev | Searches project names and slugs through the ServerMods API and previews published JARs for confirmed sources. |
| CurseForge | Tracks Minecraft Bukkit Plugins and Mods links. Bukkit Plugins use ServerMods without a key. Add a key in **Repositories** to use CurseForge's current API and preview Mods listings. |
| GitLab.com and Codeberg.org | Recognizes repository links and suggests public repositories when the repository name and owner match the plugin name and author. Previews releases with JAR assets from confirmed repositories. |
| GeyserMC | Checks the Spigot SHA-256 for Floodgate and Geyser builds and previews the published build. |
| Hangar | Searches Paper projects, previews stable Paper releases, and checks SHA-256 when Hangar publishes a checksum. |
| GitHub | Follows project links or searches public repositories by plugin name and JAR manifest title. Previews releases with attached JARs and checks SHA-256 when GitHub reports an asset digest. |
| Voxel.shop (Polymart) | Searches Paper-family listings and previews release history without an API key. Downloads use the publisher's listing. |
| Guizhan Resources | Finds Paper-family plugins, checks Minecraft compatibility and published SHA-256 or SHA-512 hashes, and links to hosted JARs. |
| LuckPerms | Reads the official version and links to the matching Bukkit download. |
| Blob Builds | Accepts a project channel URL such as `https://blob.build/project/Slimefun4/Dev`, previews its latest build, and checks its published SHA-256. |
| Jenkins | Follow the latest successful build of a public job, including jobs inside folders. Select a specific JAR for direct staging. Automatic matching prefers a unique installed filename and supports direct staging on CodeMC, Athion, Ender Zone and ci.lucko.me. The dashboard compares SHA-256 for installed files up to 32 MiB, caches the digest for 24 hours per artifact and shows the verified build number beside the installed version. |
| Direct JAR | Reads the plugin descriptor and compares SHA-256 for a public download up to 128 MiB. The plugin name and main class must match. A changed file with the same version goes to review. The temporary JAR is removed after inspection and the result is cached for 15 minutes. |
| Maven | Accepts a confirmed artifact directory URL on Maven Central or the EssentialsX releases repository. Shows the published release version. |
| BuiltByBit, MineBBS, HiMCBBS, MCModels, and ModRepo | Keeps a link to the listing or download page in Details. |

If Spiget lacks a release version, the updater tries SpigotMC's public version endpoint for the same resource.

In **Plugins → Track a source**, paste a project, Jenkins job or `.jar` link. Recognized projects use their provider's release feed. Choose **Direct JAR download** to check the exact URL instead, including CI download endpoints without a file extension. Use a moving link such as `latest` to follow future releases. A pinned download can only track changes at that address. Other publisher pages remain links only.

For **Jenkins**, open **Plugins → Details → Track a source** and paste the job URL. Click **Load JARs** or pick from the last scan. For ProtocolLib on Paper, choose `build/libs/ProtocolLib.jar` and click **Save source**. You can also paste a Jenkins artifact URL to preselect its path, or enter a case-sensitive filename or relative path. A filename must match exactly one JAR. If the selection is missing or ambiguous, the dashboard flags it for review and never substitutes another variant. Choose **Automatic matching** to clear the selection.

When a different build is available, use **Download and queue for restart** in plugin details or the dashboard’s **Needs review** list. The dashboard fetches the selected JAR from the numbered build, checks the plugin identity and asks for confirmation before queuing. The running JAR stays in place until restart.

Custom checks and selected Jenkins downloads use public HTTPS on port 443 without repository credentials. Use links without secrets because dashboard users can see saved URLs. Other custom hosts require a manual upload for staging.

The scanner reads top-level JARs, including those with duplicate declared plugin names. It skips subdirectories such as `update` and `.paper-remapped`. Online discovery sends JAR hashes to Modrinth, searches plugin names in public catalogs including Voxel and Guizhan Resources, and uses declared authors to look up Codeberg repositories. The updater compares published GeyserMC, Guizhan Resources, and Blob Builds checksums locally. Use `-offline` to disable provider requests.

| Option | Environment | Default |
| --- | --- | --- |
| `-plugins` | `PPU_PLUGINS` | Required |
| `-data` | `PPU_DATA` | `data` |
| `-listen` | `PPU_LISTEN` | `127.0.0.1:8080` |
| `-minecraft` | `PPU_MINECRAFT` | Compatibility checks disabled until configured |
| | `PPU_PAPER_UPDATES` | `stage` for manual staging, `notify` for checks only, or `off` |
| | `PPU_PAPER_JAR` | Optional read-only path to the installed Paper JAR |
| `-interval` | | `30m`, or `0` to disable periodic scans |
| `-offline` | | Off |
| `-console-log` | `PPU_CONSOLE_LOG` | Console log viewing disabled |
| `-crash-reports` | `PPU_CRASH_REPORTS` | `crash-reports` beside the configured `logs` directory |
| | `PPU_TERMINAL_SOCKET` | Native tmux terminal disabled |
| `-update-dir` | `PPU_UPDATE_DIR` | `update` under the configured plugins directory |
| | `PPU_RCON_ADDRESS` | RCON commands disabled |
| | `PPU_RCON_PASSWORD` | Required when configuring RCON |
| | `PPU_PASSWORD` | HTTP Basic authentication disabled |
| | `PPU_AI_ENABLED` | Dashboard AI disabled |
| | `PPU_AI_TICK_RETENTION_DAYS` | 90 days (1–365) |
| | `PPU_AI_TRUSTED_ENDPOINT` | No private endpoint allowed |
| | `PPU_MCP_TOKEN` | Read-only MCP endpoint disabled |

## Publishing a release

1. Add user-facing changes under **Unreleased** in [CHANGELOG.md](CHANGELOG.md). Use one line per Markdown bullet under `### Added`, `Changed`, `Deprecated`, `Removed`, `Fixed`, or `Security`. Omit empty categories.
2. Open [Actions → Release](https://github.com/Crosis47/PaperMCDash/actions/workflows/release.yml) and select **Run workflow** on `main`. Enter a version such as `0.1.0-beta.1`, `0.1.0-rc.1`, or `0.1.0`. Leave publishing unchecked to preview the notes in the run summary and download the proposed changelog, binaries, and checksums from the run artifact.
3. Run the same version on the reviewed revision of `main` with publishing checked. After tests and builds pass, the workflow commits the dated changelog, creates the matching `v` tag, packages the checksummed Linux binaries in a multi-platform GHCR image, and publishes the binaries and checksums to GitHub Releases. On first publication, verify that the package visibility allows public pulls. If publication fails after tagging, rerun the failed job on the same run.

Versions increase in Semantic Versioning order. The `-alpha`, `-beta`, and `-rc` suffixes create GitHub prereleases and leave the latest stable release in place. Each suffix accepts an optional number, so `0.1.0-beta` comes before `0.1.0-beta.1`. A stable version combines Unreleased changes with the entries from its own prerelease series. Each published version keeps its own changelog section and comparison link.
