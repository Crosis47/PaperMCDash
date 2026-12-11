# Paper Plugin Updater

Inspect an existing Paper server's plugin JARs, find matching upstream releases, and track where each plugin comes from. The dashboard runs separately from Paper and can scan the directory while the server is stopped.

This initial build provides inventory and release previews. Update staging, rollback and live plugin status are planned. It reads plugin files and stores source choices and provider credentials in its own SQLite database.

## Start the dashboard

With Go 1.26 installed, run this from the repository. Use your actual Minecraft version to enable Modrinth release checks.

```sh
go run . -plugins "/path/to/paper/plugins" -minecraft 1.21.11
```

Open `http://127.0.0.1:8080`. The app scans at startup and every 30 minutes. **Scan plugins** refreshes the inventory on demand. Provider results are cached for 15 minutes. Use `-offline` to keep the scan local when you only want JAR metadata and saved choices.

The app also builds into a native executable with `go build -o paper-plugin-updater .` (use `paper-plugin-updater.exe` on Windows).

## Run with Docker

Mount the Paper plugins directory read-only and give the dashboard its own persistent volume. Paper can run natively on the Docker host or in another container with access to the same directory.

```sh
docker build -t paper-plugin-updater .
docker run --rm --name paper-plugin-updater -p 127.0.0.1:8080:8080 \
  --mount type=bind,source=/path/to/paper/plugins,target=/plugins,readonly \
  --mount type=volume,source=paper-plugin-updater-data,target=/data \
  -e PPU_MINECRAFT=1.21.11 paper-plugin-updater
```

The container runs as a non-root user. Give that user read access to the mounted directory and JARs. Keep the dashboard bound to loopback for local use. For remote access, configure an HTTPS reverse proxy and set `PPU_PASSWORD` to enable HTTP Basic authentication with username `admin`.

## Source credentials

Open **Settings** in the dashboard to enter, replace, or remove a credential. Changes take effect on the next scan. A saved value overrides its environment variable. Removing the saved value restores the environment variable when one is set.

| Source | Credential | Environment variable |
| --- | --- | --- |
| Modrinth | Personal access token | `PPU_MODRINTH_TOKEN` |
| Hangar | API key | `PPU_HANGAR_API_KEY` |
| GitHub | Personal access token | `PPU_GITHUB_TOKEN` |
| GitLab.com | Access token with `read_api` access | `PPU_GITLAB_TOKEN` |
| Codeberg | Access token with `read:repository` access | `PPU_CODEBERG_TOKEN` |
| CurseForge | API key | `PPU_CURSEFORGE_API_KEY` |

GitHub tokens can raise the API rate limit. A CurseForge key enables its current API, including Minecraft Mods lookups. SpigotMC via Spiget, BukkitDev via ServerMods, and GeyserMC use public endpoints. Lookups that support anonymous access can run without credentials.

The dashboard reports where each credential is configured and never returns its value. Saved values are encrypted in SQLite using `provider-credentials.key` in the state directory. Keep both files private and include both when moving that directory. Use settings over a local connection, or set `PPU_PASSWORD` and serve the dashboard over HTTPS for remote use. Docker setups where requests reach the app from a bridge address also require `PPU_PASSWORD` for the settings screen.

## Read the results

| Status | Meaning |
| --- | --- |
| Exact file match | A provider lists the same SHA-512 or SHA-256 for the JAR. This can identify renamed JARs and files published for several platforms. |
| Confirmed source | An admin chose a project URL. This records which project to track. |
| Suggested match | A recognized project link came from the JAR metadata and is available for review. |
| Unknown | Discovery found no confirmed source. The plugin can still be inventoried. |
| Locally managed | An admin opted out of release checks for the plugin. |

The inventory lists the providers found for each plugin. Open **Details** to compare each source's versions, review the source evidence, and pick which project to track. The inventory's release status follows the tracked project. Results from a catalog search stay suggestions until you confirm the source or the publisher's checksum verifies the installed JAR. If the newest stable version differs from the latest compatible release, both are shown. Missing compatibility data is labeled **Compatibility unknown**, and a version that lists other Minecraft releases is labeled **Minecraft version not listed**.

| Source | Discovery and release previews |
| --- | --- |
| Modrinth | Checks SHA-512, then previews stable releases for the configured Minecraft version and a Paper-family loader. |
| SpigotMC | Searches resource titles through Spiget and previews the current listing version for confirmed sources. |
| BukkitDev | Searches project names and slugs through the ServerMods API and previews published JARs for confirmed sources. |
| CurseForge | Tracks Minecraft Bukkit Plugins and Mods links. Bukkit Plugins use ServerMods without a key. Add a key in **Settings** to use CurseForge's current API and preview Mods listings. |
| GitLab.com and Codeberg.org | Recognizes repository links and suggests public repositories when the repository name and owner match the plugin name and author. Previews releases with JAR assets from confirmed repositories. |
| GeyserMC | Checks the Spigot SHA-256 for Floodgate and Geyser builds and previews the published build. |
| Hangar | Searches Paper projects, previews stable Paper releases, and checks SHA-256 when Hangar publishes a checksum. |
| GitHub | Follows supported project links, previews releases with attached JARs, and checks SHA-256 when GitHub reports an asset digest. |
| Voxel.shop (Polymart) | Searches Paper-family listings and previews release history without an API key. Downloads use the publisher's listing. |
| Guizhan Resources | Finds Paper-family plugins, checks Minecraft compatibility and published SHA-256 or SHA-512 hashes, and links to hosted JARs. |
| LuckPerms | Reads the official version and links to the matching Bukkit download. |
| Blob Builds | Accepts a project channel URL such as `https://blob.build/project/Slimefun4/Dev`, previews its latest build, and checks its published SHA-256. |
| Jenkins | Accepts a confirmed job URL on CodeMC, Athion, or Ender Zone. Reports the latest successful build and links the JAR when one artifact matches the plugin's name. |
| Maven | Accepts a confirmed artifact directory URL on Maven Central or the EssentialsX releases repository. Shows the published release version. |
| BuiltByBit, MineBBS, HiMCBBS, MCModels, and ModRepo | Keeps a link to the listing or download page in Details. |

If Spiget lacks a release version, the updater tries SpigotMC's public version endpoint for the same resource. You can also confirm an HTTPS publisher URL as a source. The updater displays arbitrary publisher links without fetching them.

The scanner reads top-level JARs, including those with duplicate declared plugin names. It skips subdirectories such as `update` and `.paper-remapped`. Online discovery sends JAR hashes to Modrinth, searches plugin names in public catalogs including Voxel and Guizhan Resources, and uses declared authors to look up Codeberg repositories. The updater compares published GeyserMC, Guizhan Resources, and Blob Builds checksums locally. Use `-offline` to disable provider requests.

| Option | Environment | Default |
| --- | --- | --- |
| `-plugins` | `PPU_PLUGINS` | Required |
| `-data` | `PPU_DATA` | `data` |
| `-listen` | `PPU_LISTEN` | `127.0.0.1:8080` |
| `-minecraft` | `PPU_MINECRAFT` | Compatibility checks disabled until configured |
| `-interval` | | `30m`, or `0` to disable periodic scans |
| `-offline` | | Off |
| | `PPU_PASSWORD` | HTTP Basic authentication disabled |
