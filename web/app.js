const $ = (id) => document.getElementById(id);
const readOnly = document.body.hasAttribute('data-read-only');
const number = new Intl.NumberFormat();
const date = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });
const page = document.body.dataset.page;
const [scanID, statusID, scanError, sourceError] = ({
  dashboard: ['check-updates', 'updates-status', 'updates-scan-error', 'updates-source-error'],
  sources: ['scan-sources', 'sources-status', 'sources-scan-error', 'sources-error'],
})[page] || ['scan', 'scan-status', 'scan-error', 'source-error'];
const scanButton = $(scanID);
const scanStatus = $(statusID);
let state = { plugins: [], scanning: true };
let updates = [];
let updateHistory = [];
let historyReady = false;
let previousSnapshot = '';

let pendingRequest = false;
let selectedFile;
let reviewedUpdate;

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  if (className) node.className = className;
  return node;
}

const columnOrders = new Map();
const columnText = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

// Keep raw measurements separate from rounded, localized display strings.
function sortValues(row, ...values) {
  values.forEach((value, i) => { row.cells[i].sortValue = value; });
  return row;
}

function columnValue(cell) {
  if (cell.sortValue !== undefined) return cell.sortValue;
  const value = cell.textContent.trim();
  return value === '' || value === '—' || value === 'Unavailable' ? null : value;
}

function sortedRows(rows, index, direction) {
  return rows.map(row => ({ row, value: columnValue(row.cells[index]) }))
    .sort(({value:a}, {value:b}) => {
      if (a == null || b == null) return (a == null) - (b == null);
      return direction * (typeof a === 'number' && typeof b === 'number' ? a - b : columnText.compare(a, b));
    }).map(item => item.row);
}

function enableColumnSorting(table, key = table.tBodies[0].id) {
  const body = table.tBodies[0], headers = [...table.tHead.rows[0].cells];
  const presetId = {'player-rows':'player-sort', 'net-users':'net-sort', 'update-rows':'update-order'}[key];
  const preset = presetId && $(presetId);
  let original, indicator;
  // Live views replace the body rows. Observe only while sorted and ignore our own moves.
  const observer = new MutationObserver(refresh);
  function refresh() {
    original = [...body.rows];
    apply();
  }
  function apply() {
    observer.disconnect();
    const order = columnOrders.get(key);
    if (original.length > 1) {
      const rows = order ? sortedRows(original, order.index, order.direction) : original;
      if (rows.some((row, i) => body.rows[i] !== row)) body.replaceChildren(...rows);
    }
    if (order) observer.observe(body, {childList:true});
    else original = null;
  }
  function updateHeaders() {
    const order = columnOrders.get(key);
    for (const [index, th] of headers.entries()) {
      if (th.hasAttribute('data-actions')) continue;
      const active = order?.index === index;
      const button = th.firstElementChild;
      if (active) th.setAttribute('aria-sort', order.direction === 1 ? 'ascending' : 'descending');
      else th.removeAttribute('aria-sort');
      button.title = !active ? 'Sort ascending' : order.direction === 1 ? 'Sort descending' : 'Restore default order';
    }
    if (preset && order) {
      // Preserve the preset as the tie-breaker and make it selectable again.
      if (!indicator) {
        indicator = new Option('', preset.value);
        indicator.disabled = true;
        preset.add(indicator);
      }
      indicator.text = headers[order.index].textContent + (order.direction === 1 ? ' ↑' : ' ↓');
      indicator.selected = true;
    } else if (indicator) {
      if (indicator.selected) preset.value = indicator.value;
      indicator.remove();
      indicator = null;
    }
  }
  headers.forEach((th, index) => {
    if (th.hasAttribute('data-actions')) return;
    const button = element('button', th.textContent, 'sort-column');
    button.type = 'button';
    th.replaceChildren(button);
    button.onclick = () => {
      const current = columnOrders.get(key);
      if (!current) original = [...body.rows];
      const direction = current?.index === index ? current.direction : 0;
      if (direction === -1) columnOrders.delete(key);
      else columnOrders.set(key, {index, direction: direction === 1 ? -1 : 1});
      updateHeaders();
      apply();
    };
  });
  preset?.addEventListener('change', () => {
    observer.disconnect();
    original = null;
    columnOrders.delete(key);
    updateHeaders();
  });
  updateHeaders();
  if (columnOrders.has(key)) refresh();
}

for (const table of document.querySelectorAll('table:not(.files-table)')) enableColumnSorting(table);

function link(text, url) {
  const anchor = element('a', text);
  anchor.href = url;
  anchor.target = '_blank';
  anchor.rel = 'noopener noreferrer';
  return anchor;
}

function actionLink(text, url) {
  try {
    const parsed = new URL(url);
    if (parsed.protocol === 'https:' && !parsed.username && !parsed.password) {
      const anchor = link(text, parsed.href);
      anchor.classList.add('table-action');
      return anchor;
    }
  } catch {
    // A provider may supply only a project link.
  }
}

async function dashboardFetch(url, options) {
  const response = await fetch(url, options);
  if (response.status === 401 && document.body.hasAttribute('data-oidc')) {
    location.replace(`/auth/sign-in?${new URLSearchParams({ next: location.pathname })}`);
  }
  return response;
}

async function request(url, options) {
  const response = await dashboardFetch(url, options);
  if (response.ok) return response.json();
  const body = await response.json().catch(() => ({}));
  throw new Error(body.error || `Request failed (HTTP ${response.status}).`);
}

function sourceStatus(plugin) {
  const providers = new Set();
  const suggestions = new Set();
  for (const source of plugin.sources || []) {
    (source.match || source.confirmed ? providers : suggestions).add(source.provider);
  }
  const verified = [...providers].join(', ');
  const suggested = [...suggestions].filter((provider) => !providers.has(provider)).join(', ');
  if (plugin.choice?.provider === 'Local') return ['Locally managed', '', ''];
  if (plugin.sources?.some(source => source.tracked && source.match)) return ['Exact file match', verified, 'good', suggested];
  if (plugin.choice) return ['Confirmed source', verified, 'good', suggested];
  if (plugin.match) return ['Exact file match', verified, 'good', suggested];
  if (suggested) return ['Suggested match', suggested, 'review'];
  if (!plugin.key) return ['Unavailable', '', 'issue'];
  return ['Unknown', '', 'review'];
}

function releaseStatus(item) {
  switch (item.releaseState) {
    case 'current': return ['Up to date', 'good'];
    case 'same-version': return ['Same version installed', ''];
    case 'newer-release': return ['Newer release', 'good'];
    case 'installed-newer': return ['Installed build is newer', ''];
    case 'comparison-unknown': return ['Installed build unverified', 'review'];
    case 'version-required': return ['Set a Minecraft version', ''];
    case 'no-release': return item.release ? [] : ['No matching stable release', ''];
    case 'prerelease-only': return ['Prerelease only', 'review'];
    case 'no-published-release': return ['No stable JAR release found', ''];
    case 'build-channel': return ['Build channel', 'review'];
    case 'jenkins-jar-unavailable': return ['Check selected Jenkins JAR', 'review'];
    case 'changed-jar': return ['Same version, different JAR', 'review'];
    case 'listing-only': return ['Open listing for versions', ''];
    case 'api-key-required': return ['CurseForge API key required', 'review'];
    case 'check-failed': return ['Check unavailable', 'review'];
    default: return [];
  }
}

function releaseCompatibility(release) {
  if (release.compatibility === 'compatible') return [`Compatible with Minecraft ${state.minecraft}`, ''];
  if (release.compatibility === 'not-listed') return [`Minecraft ${state.minecraft} not listed`, 'review'];
  return ['Compatibility unknown', 'review'];
}

function releaseEntry(release, caption, linked) {
  const entry = element('div', '', 'release-entry');
  if (caption) entry.append(element('small', caption));
  entry.append(linked ? link(release.version, release.url) : element('span', release.version, 'version'));
  if (release.provider === 'Jenkins' && release.artifact) entry.append(element('small', release.artifact));
  if (release.premium) {
    entry.append(element('span', 'Premium', 'badge premium'));
    if (linked) entry.append(actionLink('Download from Spigot ↗', release.url));
  }
  const [compatibility, style] = releaseCompatibility(release);
  entry.append(element('small', compatibility, `source-release ${style}`));
  if (linked && release.download) {
    const download = element('small');
    download.append(link('Download JAR', release.download));
    entry.append(download);
  }
  return entry;
}

function renderReleaseCheck(cell, item, linked = false, emptyLabel = '—') {
  const { release, latestRelease } = item;
  if (latestRelease) cell.append(releaseEntry(latestRelease, 'Newest listed', linked));
  if (release) {
    const caption = latestRelease ? release.compatibility === 'compatible' ? 'Latest compatible' : 'Also listed' : '';
    cell.append(releaseEntry(release, caption, linked));
  }
  const [status, style] = releaseStatus(item);
  cell.sortValue = (latestRelease || release)?.version || status || null;
  if (status) cell.append(element('small', status, `source-release ${style}`));
  if (!status && !release) cell.append(element('small', emptyLabel));
}

function newestSuggestedSource(sources) {
  let newest;
  let newestDate = -Infinity;
  for (const source of sources || []) {
    const release = source.latestRelease || source.release;
    if (!release) continue;
    const published = Date.parse(release.published);
    if (!newest || published > newestDate) {
      newest = source;
      newestDate = Number.isFinite(published) ? published : -Infinity;
    }
  }
  return newest;
}

function needsReview(plugin) {
  return Boolean(plugin.key && !plugin.choice && !plugin.match);
}

function needsSourceReview(plugin) {
  return !plugin.duplicate && (needsReview(plugin) || plugin.sources?.some((source) => source.lookupIssue));
}

const filters = {
  all: () => true,
  review: needsReview,
  exact: (plugin) => Boolean(plugin.match),
  confirmed: (plugin) => Boolean(plugin.choice && plugin.choice.provider !== 'Local'),
  local: (plugin) => plugin.choice?.provider === 'Local',
  newer: (plugin) => plugin.releaseState === 'newer-release',
  issues: (plugin) => Boolean(plugin.issues?.length),
};

function installedVersion(plugin) {
  const tracked = plugin.sources?.find(source => source.tracked);
  const matched = tracked?.releaseState === 'current' ? tracked.release?.version : tracked?.match?.version;
  if (!matched || matched === plugin.version) return plugin.version;
  if (tracked.provider === 'Jenkins' && plugin.version) return `${plugin.version} (${matched})`;
  return matched;
}

function renderTable() {
  const query = $('search').value.trim().toLowerCase();
  const filter = filters[$('filter').value] || filters.all;
  const results = state.plugins.filter((plugin) => filter(plugin) && [
    plugin.name, plugin.filename, plugin.version, installedVersion(plugin), ...(plugin.sources || []).flatMap((source) => [
      source.provider, source.project, source.jenkinsJar, source.release?.version, source.latestRelease?.version,
    ]),
  ].some((value) => value?.toLowerCase().includes(query)));
  const rows = document.createDocumentFragment();
  for (const plugin of results) {
    const name = plugin.name || plugin.filename;
    const row = element('tr');
    const title = element('td');
    title.sortValue = name;
    title.append(element('strong', name));
    if (plugin.authors?.length) title.append(element('small', plugin.authors.join(', ')));
    if (plugin.name) title.append(element('small', plugin.filename));
    if (plugin.issues?.length) title.append(element('span', plugin.duplicate ? 'Duplicate plugin name' : 'JAR issue', 'badge issue'));
    const installed = element('td');
    installed.sortValue = installedVersion(plugin) || null;
    installed.append(element('span', installedVersion(plugin) || '—', 'version'));
    if (plugin.apiVersion) installed.append(element('small', `API ${plugin.apiVersion}`));
    const source = element('td');
    const [sourceLabel, provider, sourceStyle, suggested] = sourceStatus(plugin);
    source.append(element('span', sourceLabel, `badge ${sourceStyle}`));
    if (provider) source.append(element('small', provider));
    if (suggested) source.append(element('small', `Suggested: ${suggested}`));
    const upstream = element('td');
    const tracked = plugin.releaseState && plugin.sources?.find((listing) => listing.tracked);
    const suggestedRelease = !plugin.choice && !plugin.match ? newestSuggestedSource(plugin.sources) : undefined;
    if (suggestedRelease) upstream.append(element('small', `Suggested · ${suggestedRelease.provider}`, 'source-release review'));
    renderReleaseCheck(upstream, tracked || suggestedRelease || plugin);
    const action = element('td');
    const button = element('button', 'Details');
    button.type = 'button';
    button.dataset.file = plugin.filename;
    button.setAttribute('aria-label', `Details for ${name}`);
    button.addEventListener('click', () => openDetails(plugin));
    selectableRow(row, button, selectedFile === plugin.filename);
    action.append(button);
    row.append(title, installed, source, upstream, action);
    rows.append(row);
  }
  $('rows').replaceChildren(rows);
  $('table-scroll').hidden = !results.length;
  $('empty').hidden = Boolean(results.length);
  $('empty').textContent = state.plugins.length ? 'No plugins match these filters.'
    : state.scanning ? 'Waiting for the first scan.'
      : state.scanError ? 'Inventory unavailable.' : 'No JARs found in the plugins directory.';
}

function showMessage(id, message) {
  $(id).textContent = message || '';
  $(id).hidden = !message;
}

function retryCountdownText(retryAt) {
  const total = Math.ceil((retryAt - Date.now()) / 1000);
  if (total <= 0) return 'Retry window passed. Check sources again.';
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor(total / 60) % 60;
  const seconds = total % 60;
  return `Retry in ${hours ? `${hours}h ` : ''}${minutes || hours ? `${minutes}m ` : ''}${seconds}s`;
}

function lookupCountdown(issue) {
  if (!issue.rateLimited) return;
  if (!issue.retryAt) return element('small', 'The provider did not report a retry time.');
  const retryAt = issue.retryAt * 1000;
  const countdown = element('time', retryCountdownText(retryAt), 'lookup-countdown');
  countdown.dataset.retryAt = retryAt;
  countdown.dateTime = new Date(retryAt).toISOString();
  countdown.title = `Provider retry time: ${date.format(retryAt)}`;
  return countdown;
}

function refreshLookupCountdowns() {
  for (const countdown of document.querySelectorAll('[data-retry-at]')) {
    const text = retryCountdownText(Number(countdown.dataset.retryAt));
    if (countdown.textContent !== text) countdown.textContent = text;
  }
}

function lookupMessage(issue, showProvider = false) {
  const group = element('div', '', 'lookup-message');
  const title = showProvider ? `${issue.provider} · ${issue.reason}` : issue.reason;
  group.append(element('strong', issue.status ? `${title} (HTTP ${issue.status})` : title));
  const countdown = lookupCountdown(issue);
  if (countdown) group.append(countdown);
  group.append(element('p', issue.guidance));
  if (issue.credential && !readOnly) {
    const button = element('button', 'Source credentials');
    button.type = 'button';
    button.addEventListener('click', () => location.assign('/repositories?provider=' + encodeURIComponent(issue.credential)));
    group.append(button);
  }
  return group;
}

function renderSources() {
  const filters = {
    review: needsSourceReview,
    alternatives: (plugin) => plugin.sources?.some((source) => !source.tracked),
    all: () => true,
  };
  const query = $('source-search').value.trim().toLowerCase();
  const category = $('source-filter').value;
  const rows = document.createDocumentFragment();
  const results = state.plugins.filter((plugin) => filters[category](plugin) &&
    [plugin.name, plugin.filename, ...(plugin.sources || []).flatMap((source) => [source.provider, source.project, source.jenkinsJar])]
      .some((value) => value?.toLowerCase().includes(query)));
  for (const plugin of results) {
    const name = plugin.name || plugin.filename;
    const row = element('tr');
    const title = element('td');
    title.sortValue = name;
    title.append(element('strong', name), element('small', [installedVersion(plugin), plugin.filename].filter(Boolean).join(' · ')));
    const current = element('td');
    const tracked = plugin.sources?.find((source) => source.tracked);
    const [label, , style] = sourceStatus(plugin);
    current.append(element('span', label, `badge ${style}`));
    if (tracked) current.append(element('small', tracked.provider));
    if (tracked?.jenkinsJar) current.append(element('small', tracked.jenkinsJar));
    if (tracked?.lookupIssue) current.append(element('small', tracked.lookupIssue.reason, 'source-release review'));
    const alternatives = element('td');
    const otherSources = (plugin.sources || []).filter((source) => !source.tracked);
    for (const listing of otherSources) {
      const evidence = listing.match ? 'Exact match' : listing.confirmed ? 'Confirmed source' : 'Suggested';
      const issue = listing.lookupIssue ? ` · ${listing.lookupIssue.reason}` : '';
      alternatives.append(element('small', `${listing.provider} · ${evidence}${issue}`, listing.lookupIssue ? 'source-release review' : ''));
    }
    if (!otherSources.length) alternatives.append(element('small', '—'));
    const actions = element('td');
    const review = element('button', 'Review sources');
    review.type = 'button';
    review.dataset.file = plugin.filename;
    review.setAttribute('aria-label', `Review sources for ${name}`);
    review.addEventListener('click', () => openDetails(plugin));
    actions.append(review);
    row.append(title, current, alternatives, actions);
    rows.append(row);
  }
  const globalIssues = state.lookupIssues || [];
  $('lookup-issues').replaceChildren(...globalIssues.map((issue) => {
    const item = element('li');
    item.append(lookupMessage(issue, true));
    return item;
  }));
  $('provider-lookups').hidden = !globalIssues.length;
  $('source-rows').replaceChildren(rows);
  $('source-table-scroll').hidden = !results.length;
  $('source-empty').hidden = Boolean(results.length);
  $('source-empty').textContent = state.scanning && !state.scannedAt ? 'Checking plugin sources…'
    : query ? 'No plugins match this filter.'
    : category === 'review' ? 'No plugin sources need review.'
    : category === 'alternatives' ? 'No alternate sources found.'
    : 'No plugins found.';
}

function renderSidebar({minecraft, paper, scannedAt, plugins, pluginCount}) {
  $('server-version').textContent = paper ? `Paper #${paper.build} · Minecraft ${paper.minecraft}` :
    minecraft ? `Paper · Minecraft ${minecraft}` : 'Paper server';
  $('plugin-total').textContent = scannedAt ? number.format(pluginCount ?? plugins.length) : '';
}

async function loadInventory() {
  const inventory = await request('/api/inventory');
  renderSidebar(inventory);
  return inventory;
}

function render() {
  $('directory').textContent = state.directory || '';
  scanButton.disabled = state.scanning || pendingRequest;
  const lastScan = state.scannedAt ? `Last scan ${date.format(new Date(state.scannedAt))}` : 'Waiting for the first scan';
  scanStatus.textContent = `${state.scanning ? 'Checking plugins…' : lastScan}${state.offline ? ' · Offline scan' : ''}`;
  showMessage(scanError, state.scanError);
  showMessage(sourceError, state.sourceError);
  $('dashboard-lookups').hidden = $('updates-lookups').hidden = !state.lookupIssues?.length;
  for (const [id, filter] of [['all', filters.all], ['exact', filters.exact], ['review', needsSourceReview]]) {
    $(`count-${id}`).textContent = state.scannedAt ? number.format(state.plugins.filter(filter).length) : '—';
  }
  if (page === 'plugins') renderTable();
  if (page === 'dashboard') renderUpdates();
  if (page === 'sources') renderSources();
  if ($('details').open) {
    const plugin = state.plugins.find((item) => item.filename === selectedFile);
    if (plugin) renderDetails(plugin);
    else $('details').close();
  }
}

function updateCategory(update) {
  if (update.skipped) return 'skipped';
  return update.status === 'newer-release' ? 'available' : 'review';
}

function releasePageAction(release, notesLabel = 'Release notes') {
  return actionLink(notesLabel, release.notesUrl) || actionLink('View upstream', release.url);
}

function updateDownload(update) {
  if (update.release.premium) return actionLink('Download from Spigot ↗', update.release.url);
  return update.status === 'newer-release' && actionLink('Download JAR', update.release.download);
}

function skipUpdateButton(update, fromReview = false) {
  const button = element('button', update.skipped ? 'Restore' : 'Skip version');
  button.type = 'button';
  button.setAttribute('aria-label', `${button.textContent} for ${update.name || update.filename}`);
  button.addEventListener('click', async () => {
    button.disabled = true;
    try {
      await request(`/api/updates/${update.id}/skip`, { method: update.skipped ? 'DELETE' : 'PUT' });
      await refreshUpdates();
      if (fromReview) $('update-review').close();
      showMessage('updates-feedback', `${update.name || update.filename} ${update.release.version} ${update.skipped ? 'restored' : 'skipped'}.`);
      $('update-filter').focus();
    } catch (error) {
      showMessage(fromReview ? 'review-feedback' : 'updates-feedback', error.message);
    } finally {
      button.disabled = false;
    }
  });
  return button;
}

function pendingAttempt(update) {
  const matches = updateHistory.filter(attempt => attempt.filename === update.filename);
  return matches.find(attempt => ['publishing', 'queued'].includes(attempt.status))
    || matches.find(attempt => attempt.status === 'staged' && attempt.release?.version === update.release.version
      && attempt.release.url === update.release.url && attempt.originalVersion === update.current
      && (update.release.provider !== 'Jenkins' || attempt.release.download === update.release.download));
}

function openUpdateReview(update) {
  const pending = pendingAttempt(update);
  const { release, latest, match } = update;
  const name = update.name || update.filename;
  $('review-title').textContent = `Review ${name} update`;
  $('review-file').textContent = update.filename;
  showMessage('review-feedback', '');
  const versions = element('div', '', 'review-versions');
  for (const [label, version] of [['Installed version', update.current || 'Unknown'], ['Proposed release', release.version]]) {
    const card = element('div', '', 'review-version');
    card.append(element('span', label), element('strong', version));
    versions.append(card);
  }
  const metadata = element('dl', '', 'metadata review-metadata');
  metadataField(metadata, 'Compatibility', releaseCompatibility(release)[0]);
  const published = Date.parse(release.published);
  if (Number.isFinite(published) && !release.published.startsWith('0001-')) {
    metadataField(metadata, 'Published', date.format(published));
  }
  metadataField(metadata, 'Tracked source', release.premium ? 'SpigotMC · Premium' : release.provider);
  metadataField(metadata, 'Upstream artifact', release.artifact, true);
  const hashes = element('dl', '', 'metadata');
  metadataField(hashes, 'Published SHA-256', release.sha256, true);
  metadataField(hashes, 'Published SHA-512', release.sha512, true);
  metadataField(hashes, 'Published SHA-1', release.sha1, true);
  metadataField(hashes, 'Published MD5', release.md5, true);
  metadataField(metadata, 'Paper queue destination', update.destination, true);
  if (match) metadataField(metadata, 'Installed JAR evidence', `Exact ${match.digest || 'SHA-512'} match · ${match.version}`);
  if (update.confirmed) metadataField(metadata, 'Source selection', 'Manually confirmed');
  metadataField(metadata, 'Installed JAR requires', update.required);

  const content = [versions, metadata];
  if (hashes.childElementCount) {
    const checksums = element('details');
    checksums.append(element('summary', 'Published checksums'), hashes);
    content.push(checksums);
  }
  if (update.canStage && !update.canDownload) {
    content.push(element('p', release.downloadNote || 'The provider did not supply a supported direct JAR for this release.', 'notice'));
  }
  if (update.status === 'review') {
    const reason = ({
      'build-channel': 'This source publishes development builds. Review the build before staging.',
      'changed-jar': 'The version label is unchanged but the file differs. Verify the build before staging.',
      'comparison-unknown': 'The updater could not verify that this release is newer than the installed JAR.',
      'version-required': 'Set the server’s Minecraft version to check release compatibility.',
      'no-release': 'The provider did not report a compatible stable release for this Minecraft version.',
      'current': 'The installed JAR already matches the compatible release.',
      'same-version': 'The compatible version is already installed. Check Minecraft compatibility before staging this newer release.',
      'installed-newer': 'The compatible release is older than your installed version. Check Minecraft compatibility before staging this newer release.',
    })[update.reason] || 'The provider did not report compatibility for this release.';
    content.push(element('p', reason, 'notice'));
  }
  if (latest) {
    const alternative = element('section', '', 'review-alternative');
    alternative.append(element('h3', 'Newest published release'), releaseEntry(latest, '', false));
    const notes = releasePageAction(latest, `Notes for ${latest.version}`);
    if (notes) alternative.append(notes);
    content.push(alternative);
  }
  if (pending) {
    const jump = element('button', `${pending.status === 'staged' ? 'Staged' : 'Restart pending'} · View ${pending.replacementVersion} in history`);
    jump.addEventListener('click', () => {
      $('update-review').close();
      location.assign(`/updates/history#attempt-${pending.id}`);
    });
    content.push(jump);
    if (pending.status !== 'publishing') content.push(unstageButton(pending));
  } else if (update.canStage && !update.skipped) {
    content.push(stagingControls(`/api/updates/${update.id}/stage`, update.canDownload, 'update-review', 'review-feedback', release.artifacts));
  }
  $('review-body').replaceChildren(...content);

  const actions = [releasePageAction(release), updateDownload(update)].filter(Boolean);
  const details = element('button', 'Plugin details');
  details.type = 'button';
  details.addEventListener('click', () => {
    const plugin = state.plugins.find((entry) => entry.filename === update.filename);
    if (!plugin) return;
    $('update-review').close();
    openDetails(plugin);
  });
  $('review-actions').replaceChildren(...actions, details, ...(readOnly || pending && !update.skipped ? [] : [skipUpdateButton(update, true)]));
  reviewedUpdate = update.id;
  if (!$('update-review').open) $('update-review').showModal();
}

function queueRequest(attempt) {
  return request(`/api/update-history/${attempt.id}/queue`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ approveReview: attempt.needsReview === true }),
  });
}

function queuePrompt(attempt) {
  if (attempt.release?.provider === 'Jenkins') {
    return `Queue ${attempt.artifact} from Jenkins ${attempt.release.version} for ${attempt.plugin} ${attempt.replacementVersion}?\n\n${attempt.release.url}\nDestination: ${attempt.destination}\n\nConfirm that you trust this build and have checked its compatibility.`;
  }
  if (attempt.release?.premium) {
    return `Queue ${attempt.artifact} for ${attempt.plugin} ${attempt.replacementVersion} at ${attempt.destination}?\n\nThe plugin name and version match. No publisher checksum is available. Confirm that you downloaded this JAR from the trusted publisher and checked compatibility.`;
  }
  return `Queue ${attempt.artifact} (${attempt.plugin} ${attempt.replacementVersion}) at ${attempt.destination}?${attempt.needsReview ? ' Confirm that you accept the release or artifact uncertainty.' : ''}`;
}

async function stageForRestart(path, file) {
  const headers = { 'X-Queue-For-Restart': 'true' };
  if (file) {
    headers['Content-Type'] = 'application/java-archive';
    headers['X-Artifact-Filename'] = encodeURIComponent(file.name);
  }
  const attempt = await request(path, { method: 'POST', headers, body: file });
  if (attempt.status === 'queued') return attempt;
  if (attempt.status !== 'staged') throw new Error('Check Install history for the queue status.');
  if (attempt.needsReview && !window.confirm(queuePrompt(attempt))) return attempt;
  return queueRequest(attempt);
}

async function submitReplacement(path, file, dialogID, feedbackID = 'updates-feedback') {
  const dialog = dialogID && $(dialogID);
  showMessage(feedbackID, 'Verifying and queuing the replacement JAR…');
  try {
    const attempt = await stageForRestart(path, file);
    if (page !== 'dashboard') {
      location.assign(`/updates/history#attempt-${attempt.id}`);
      return;
    }
    dialog?.close();
    const outcome = attempt.status === 'queued' ? 'queued. Restart Paper to apply it.' : 'staged only. You can queue it later in Install history.';
    showMessage('updates-feedback', `${attempt.plugin} ${attempt.replacementVersion} ${outcome}`);
    await refreshUpdateHistory();
    if (dialog) $('install-history-link').focus();
  } catch (error) {
    if (page === 'dashboard') await refreshUpdateHistory().catch(err => showMessage('updates-feedback', err.message));
    showMessage(dialog?.open ? feedbackID : 'updates-feedback', error.message);
  }
}

function stagingControls(endpoint, canDownload, dialogID, feedbackID, artifacts) {
  const section = element('div', '', 'staging-controls');
  const input = element('input');
  input.type = 'file';
  input.accept = '.jar';
  input.setAttribute('aria-label', 'Select a replacement JAR to stage');
  const upload = element('button', 'Queue selected JAR for restart');
  const download = element('button', 'Download and queue for restart', 'primary');
  const choose = element('select');
  if (artifacts?.length) {
    choose.setAttribute('aria-label', 'Release JAR');
    const placeholder = element('option', 'Choose release JAR');
    placeholder.value = '';
    placeholder.disabled = true;
    choose.append(placeholder);
    for (const artifact of artifacts) {
      const option = element('option', artifact.name);
      option.value = artifact.id;
      choose.append(option);
    }
    choose.value = '';
    download.disabled = true;
    choose.addEventListener('change', () => { download.disabled = !choose.value; });
    section.append(choose);
  }
  upload.disabled = true;
  input.addEventListener('change', () => { upload.disabled = !input.files.length; });
  async function stage(file) {
    input.disabled = upload.disabled = download.disabled = choose.disabled = true;
    try {
      const path = !file && artifacts?.length ? `${endpoint}?artifact=${encodeURIComponent(choose.value)}` : endpoint;
      await submitReplacement(path, file, dialogID, feedbackID);
    } finally {
      choose.disabled = input.disabled = false;
      download.disabled = Boolean(artifacts?.length && !choose.value);
      upload.disabled = !input.files.length;
    }
  }
  upload.addEventListener('click', () => stage(input.files[0]));
  download.addEventListener('click', () => stage());
  if (canDownload) section.append(download);
  section.append(input, upload);
  return section;
}

async function refreshUpdateHistory(refreshReleases = false) {
  let next;
  try {
    next = await request('/api/update-history?view=pending');
    $('install-history-link').hidden = false;
    // Fetch offers after verification so a newly installed release cannot
    // become selectable between the history and release list renders.
    if (refreshReleases) await refreshUpdates();
  } catch (error) {
    historyReady = false;
    renderUpdates();
    if (refreshReleases && !next) await refreshUpdates();
    throw error;
  }
  if (historyReady && JSON.stringify(next) === JSON.stringify(updateHistory)) return;
  historyReady = true;
  updateHistory = next;
  $('delivery-summary').hidden = !next.length;
  const staged = next.filter(item => item.status === 'staged').length;
  const queued = next.filter(item => item.status === 'queued').length;
  const other = next.length - staged - queued;
  $('delivery-summary').textContent = [staged && staged + ' staged', queued && queued + ' queued',
    other && other + ' pending review', 'View pending'].filter(Boolean).join(' · ');
  renderUpdates();
  if ($('update-review').open) {
    const current = updates.find(item => item.id === reviewedUpdate);
    if (current && pendingAttempt(current)) openUpdateReview(current);
  }
}

async function refreshPending() {
  try {
    const pending = await request('/api/update-history?view=pending');
    const list = $('update-attempts');
    const expanded = new Set(Array.from(list.querySelectorAll('details[open]'), item => item.dataset.attempt));
    list.replaceChildren(...pending.map(item => renderUpdateAttempt(item, expanded.has(item.id))));
    $('update-history').hidden = !pending.length;
  } catch (error) {
    showMessage('history-feedback', error.message);
  }
}

function setupInstallHistory() {
  let first = true;
  livePage.watch('history', async () => {
    await Promise.all([refreshPending(), load(first ? 0 : offset)]);
    if (!first) return;
    first = false;
    if (location.hash.startsWith('#attempt-')) $(location.hash.slice(1))?.focus();
    if (location.hash === '#update-history') $('update-history').scrollIntoView();
  });
  const search = $('history-search');
  const filter = $('history-view-filter');
  const order = $('history-order');
  let offset = 0;
  let nextOffset = 0;
  let timer;
  let sequence = 0;
  async function load(start, moveFocus = false) {
    clearTimeout(timer);
    const current = ++sequence;
    const query = new URLSearchParams({ view: filter.value, search: search.value.trim(), order: order.value, offset: start });
    const empty = $('history-empty');
    $('history-heading').textContent = filter.value === 'dismissed' ? 'Dismissed attempts' : 'Verified installs';
    $('install-pages').hidden = true;

    empty.hidden = !!$('history-results').childElementCount;
    empty.textContent = 'Loading install history…';
    try {
      const { items, more } = await request(`/api/update-history?${query}`);
      if (current !== sequence) return;
      offset = start;
      nextOffset = start + items.length;
      const expanded = new Set([...$('history-results').querySelectorAll('details[open]')].map(item => item.dataset.attempt));
      $('history-results').replaceChildren(...items.map(item => renderUpdateAttempt(item, expanded.has(item.id))));
      empty.hidden = Boolean(items.length);
      empty.textContent = search.value.trim() ? 'No matching installs.' :
        filter.value === 'dismissed' ? 'No dismissed attempts.' :
        filter.value === 'archive' ? 'No archived installs yet.' : 'No verified installs yet.';
      $('install-pages').hidden = !items.length && !start;
      $('install-prev').disabled = !start;
      $('install-next').disabled = !more;
      $('history-range').textContent = items.length ? `Showing ${start + 1}–${nextOffset}` : 'No more installs';
      if (moveFocus) $('history-heading').focus();
    } catch (error) {
      if (current === sequence) { empty.hidden = false; empty.textContent = error.message; }
    }
  }
  search.addEventListener('input', () => {
    sequence++;
    clearTimeout(timer);
    timer = setTimeout(() => load(0), 200);
  });
  for (const select of [filter, order]) select.addEventListener('change', () => load(0));
  $('install-prev').addEventListener('click', () => load(Math.max(0, offset - 20), true));
  $('install-next').addEventListener('click', () => load(nextOffset, true));
}

function renderUpdateAttempt(attempt, expanded) {
  const article = element('article', '', 'update-attempt');
  article.id = `attempt-${attempt.id}`;
  article.tabIndex = -1;
  const rollback = Boolean(attempt.rollbackOf);
  article.append(element('h3', `${attempt.plugin} ${attempt.originalVersion} → ${attempt.replacementVersion}${rollback ? ' · Rollback' : ''}`));
  const dismissed = attempt.status === 'dismissed';
  const outcome = dismissed ? attempt.dismissedFrom : attempt.status;
  const status = {
    staged: 'Staged', publishing: 'Publishing to Paper', queued: 'Queued · Restart Paper to apply',
    'installed-unconfirmed': 'Installed · Startup unconfirmed', verified: 'Installed and enabled',
    'startup-failed': 'Installed · Paper reported a startup failure',
    'publication-interrupted': 'Queue file missing · Original JAR still installed',
    'installed-changed': 'Installed JAR missing or changed outside this attempt',
  }[outcome];
  const when = date.format(new Date(attempt.dismissedAt || attempt.verifiedAt || attempt.queuedAt || attempt.created));
  const label = attempt.observedAt ? 'Queued ' : '';
  article.append(element('p', `${dismissed ? 'Dismissed · ' : ''}${status} · ${label}${when}`, 'directory'));
  const details = element('details');
  details.dataset.attempt = attempt.id;
  details.open = expanded;
  const metadata = element('dl', '', 'metadata');
  metadataField(metadata, 'Artifact', attempt.artifact, true);
  if ((dismissed || attempt.verifiedAt) && attempt.queuedAt) metadataField(metadata, 'Queued', date.format(new Date(attempt.queuedAt)));
  if (attempt.observedAt) metadataField(metadata, 'First observed as verified', date.format(new Date(attempt.observedAt)));
  metadataField(metadata, 'Release provider', attempt.release?.provider);
  if (attempt.release?.provider === 'Jenkins') metadataField(metadata, 'Jenkins build', attempt.release.version);
  metadataField(metadata, 'Compatibility', attempt.release ? releaseCompatibility(attempt.release)[0] : rollback ? 'Previously installed' : 'Compatibility unknown');
  const publishedHashes = [['SHA-512', attempt.release?.sha512], ['SHA-256', attempt.release?.sha256], ['SHA-1', attempt.release?.sha1], ['MD5', attempt.release?.md5]]
    .filter(([, value]) => value).map(([algorithm]) => algorithm);
  metadataField(metadata, 'Artifact verification', attempt.publishedChecksum ? `Published ${publishedHashes.join(', ')} matched` : rollback ? 'Stored backup SHA-256 matched' : 'JAR identity and SHA-256 recorded');
  metadataField(metadata, 'Original SHA-256', attempt.originalHash, true);
  metadataField(metadata, 'Replacement SHA-256', attempt.replacementHash, true);
  metadataField(metadata, 'Paper queue destination', attempt.destination, true);
  details.append(element('summary', 'Artifact and destination'), metadata);
  const notes = attempt.release && releasePageAction(attempt.release);
  if (notes) details.append(notes);
  article.append(details);
  if (attempt.evidence?.length) {
    const log = element('details');
    log.append(element('summary', 'Startup log evidence'), element('pre', attempt.evidence.join('\n')));
    article.append(log);
  }
  const actions = element('div', '', 'update-actions');
  if (['staged', 'publication-interrupted'].includes(attempt.status)) {
    actions.append(deliveryButton(attempt, 'Queue for restart', false));
  }
  if (['staged', 'publication-interrupted', 'queued'].includes(attempt.status)) {
    actions.append(unstageButton(attempt));
  }
  if (['installed-unconfirmed', 'verified', 'startup-failed'].includes(outcome)) {
    actions.append(deliveryButton(attempt, 'Queue previous JAR', true));
  }
  if (['installed-unconfirmed', 'startup-failed', 'installed-changed'].includes(attempt.status)) {
    const button = element('button', 'Dismiss');
    button.type = 'button';
    const target = `${attempt.plugin} ${attempt.replacementVersion}${rollback ? ' rollback' : ''}`;
    button.setAttribute('aria-label', `Dismiss ${target}`);
    button.addEventListener('click', async () => {
      if (!window.confirm(`Dismiss ${target} from pending updates? This stops startup checks for this attempt and keeps all JARs and backups. You can find the record under Dismissed attempts.`)) return;
      button.disabled = true;
      try {
        await request(`/api/update-history/${attempt.id}/dismiss`, { method: 'POST' });
        showMessage('history-feedback', `${target} dismissed.`);
        await refreshPending();
        if ($('history-view-filter').value === 'dismissed') $('history-view-filter').dispatchEvent(new Event('change'));
      } catch (error) {
        showMessage('history-feedback', error.message);
      } finally {
        button.disabled = false;
      }
    });
    actions.append(button);
  }
  if (actions.childElementCount) article.append(actions);
  return article;
}

function unstageButton(attempt) {
  const button = element('button', 'Unstage');
  button.type = 'button';
  const target = `${attempt.plugin} ${attempt.replacementVersion}${attempt.rollbackOf ? ' rollback' : ''}`;
  button.setAttribute('aria-label', `Unstage ${target}`);
  button.addEventListener('click', async () => {
    if (stagingBatch || !window.confirm(`Unstage ${target}? This keeps the installed JAR and backups. Any scheduled restart will still run.`)) return;
    button.disabled = true;
    try {
      await request(`/api/update-history/${attempt.id}/unstage`, { method: 'POST' });
      for (const update of updates) {
        if (update.filename === attempt.filename) selection.delete(update.id);
      }
      if ($('update-review').open) $('update-review').close();
      showMessage(page === 'history' ? 'history-feedback' : 'updates-feedback', `${target} unstaged.`);
      if (page === 'history') await refreshPending();
      else await refreshUpdateHistory();
    } catch (error) {
      showMessage(page === 'history' ? 'history-feedback' : $('update-review').open ? 'review-feedback' : 'updates-feedback', error.message);
    } finally {
      button.disabled = false;
    }
  });
  return button;
}

function deliveryButton(attempt, label, rollback) {
  const button = element('button', label);
  button.type = 'button';
  button.addEventListener('click', async () => {
    const prompt = rollback
      ? `Queue ${attempt.plugin} ${attempt.originalVersion} from the backup? This restores the JAR on restart. Plugin data and configuration stay as they are.`
      : queuePrompt(attempt);
    if (!window.confirm(prompt)) return;
    button.disabled = true;
    try {
      if (rollback) await request(`/api/update-history/${attempt.id}/rollback`, { method: 'POST' });
      else await queueRequest(attempt);
      showMessage(page === 'history' ? 'history-feedback' : 'updates-feedback', `${attempt.plugin} ${rollback ? 'rollback' : 'update'} queued. Restart Paper to apply it.`);
      if (page !== 'history') await refreshUpdateHistory();
      else { await refreshPending(); $('history-feedback').scrollIntoView(); }
    } catch (error) {
      showMessage(page === 'history' ? 'history-feedback' : 'updates-feedback', error.message);
      if (page === 'history') $('history-feedback').scrollIntoView();
    } finally {
      button.disabled = false;
    }
  });
  return button;
}

$('update-review').addEventListener('close', () => {
  const button = Array.from($('update-rows').querySelectorAll('button[data-update]'))
    .find((item) => item.dataset.update === reviewedUpdate);
  reviewedUpdate = undefined;
  if (!$('details').open) {
    (button || $('update-filter')).focus({ preventScroll: true });
  }
});

const releaseLabels = { available: 'Available', review: 'Needs review', skipped: 'Skipped' };
let eligible = [];
let stagingBatch = false;
let releasesLoaded = false;
const selection = new Set();

function updateSelection() {
  const count = selection.size;
  const all = $('select-releases');
  all.checked = count > 0 && count === eligible.length;
  all.indeterminate = count > 0 && !all.checked;
  all.disabled = stagingBatch;
  $('stage-selected').disabled = stagingBatch || !count;
  if (!stagingBatch) $('stage-progress').textContent = count
    ? `${count} selected` : 'Compatible releases with a direct download or verified staged JAR';
}

$('select-releases').addEventListener('change', event => {
  selection.clear();
  if (event.target.checked) eligible.forEach(item => selection.add(item.id));
  renderUpdates();
});

$('stage-selected').addEventListener('click', async () => {
  const batch = eligible.filter(item => selection.has(item.id))
    .map(item => ({ item, staged: pendingAttempt(item) }));
  const names = batch.map(({ item, staged }) =>
    `${item.name || item.filename} → ${staged ? staged.replacementVersion + ' (staged)' : item.release.version}`);
  if (!batch.length || !window.confirm(`Queue these JARs for the next Paper restart? Missing JARs will be downloaded first.\n\n${names.join('\n')}`)) return;
  stagingBatch = true;
  renderUpdates();
  const errors = [];
  for (const [index, { item, staged }] of batch.entries()) {
    $('stage-progress').textContent = `Queuing ${index + 1} of ${batch.length} · ${item.name || item.filename}`;
    try {
      const attempt = staged ? await queueRequest(staged) : await stageForRestart(`/api/updates/${item.id}/stage`);
      if (attempt.status !== 'queued') errors.push(`${attempt.plugin}: staged only. Approval declined.`);
      selection.delete(item.id);
    } catch (error) {
      errors.push(`${item.name || item.filename}: ${error.message}`);
    }
  }
  const queued = batch.length - errors.length;
  const result = `Queued ${queued} of ${batch.length}.${queued ? ' Restart Paper to apply queued updates.' : ''}`;
  try {
    await refreshUpdateHistory();
  } catch (error) {
    errors.push(error.message);
  }
  showMessage('updates-feedback', [result, ...errors].join(' '));
  stagingBatch = false;
  renderUpdates();
});

const uploadingReleases = new Set();

// Prevent the browser from navigating away if a JAR misses its row.
if (page === 'dashboard') {
  for (const type of ['dragover', 'drop']) document.addEventListener(type, event => {
    if (event.dataTransfer?.types.includes('Files') && !event.target.closest('input[type=file]')) event.preventDefault();
  });
}

function premiumUpload(row, update) {
  const file = element('input');
  file.type = 'file';
  file.accept = '.jar';
  file.hidden = true;
  const busy = uploadingReleases.has(update.id);
  const choose = element('button', busy ? 'Verifying JAR…' : 'Drop or choose JAR', 'jar-drop');
  choose.type = 'button';
  choose.disabled = busy || stagingBatch;
  choose.setAttribute('aria-label', `Choose a purchased JAR for ${update.name || update.filename} ${update.release.version}`);
  choose.addEventListener('click', () => file.click());
  file.addEventListener('change', () => upload(file.files));
  row.addEventListener('dragover', event => {
    if (choose.disabled || !event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = 'copy';
    row.classList.add('jar-dragging');
  });
  row.addEventListener('dragleave', event => {
    if (!row.contains(event.relatedTarget)) row.classList.remove('jar-dragging');
  });
  row.addEventListener('drop', event => {
    row.classList.remove('jar-dragging');
    if (!event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    upload(event.dataTransfer.files);
  });
  async function upload(files) {
    if (choose.disabled || uploadingReleases.has(update.id)) return;
    const jar = files[0];
    if (files.length !== 1 || !jar.name.endsWith('.jar') || !jar.size || jar.size > 512 * 1024 * 1024) {
      showMessage('updates-feedback', 'Choose one non-empty .jar file up to 512 MiB.');
      file.value = '';
      return;
    }
    uploadingReleases.add(update.id);
    renderUpdates();
    try {
      await submitReplacement(`/api/updates/${update.id}/stage`, jar);
    } finally {
      uploadingReleases.delete(update.id);
      renderUpdates();
    }
  }
  return [choose, file];
}

function releaseRow(update, attempt) {
  const { filename, release, latest } = update;
  const name = update.name || filename;
  const row = element('tr');
  const identity = element('div', '', 'release-identity');
  if (eligible.includes(update)) {
    const checkbox = element('input');
    checkbox.type = 'checkbox';
    checkbox.disabled = stagingBatch;
    checkbox.checked = selection.has(update.id);
    checkbox.setAttribute('aria-label', `Select ${name} for restart`);
    checkbox.addEventListener('change', () => {
      if (checkbox.checked) selection.add(update.id);
      else selection.delete(update.id);
      updateSelection();
    });
    identity.append(checkbox);
  }
  const info = element('div');
  const source = element('small', release.provider);
  if (Date.parse(release.published) > 0) source.append(` · ${new Date(release.published).toLocaleDateString()}`);
  info.append(element('strong', name), source);
  if (release.premium) info.append(element('span', 'Premium', 'badge premium'));
  info.title = filename;
  identity.append(info);
  row.insertCell().append(identity);
  row.cells[0].sortValue = name;
  const versions = row.insertCell();
  versions.sortValue = update.current ? update.current + ' → ' + release.version : null;
  versions.append(element('code', update.current || 'Unknown'), ' → ', element('code', release.version, 'target-version'));
  if (latest) versions.append(releaseEntry(latest, 'Newest published', false));
  const change = update.change;
  row.insertCell().append(change ? element('span', change, `badge change-${change}`) : '—');
  const status = row.insertCell();
  const key = updateCategory(update);
  if (!attempt || key === 'skipped') {
    status.append(element('span', releaseLabels[key], 'badge ' + ({available: 'good', review: 'review'}[key] || '')));
  }
  const [compatibility, style] = releaseCompatibility(release);
  status.append(element('small', compatibility, `source-release ${style}`));
  if (attempt) {
    const jump = element('a', `${attempt.status === 'queued' ? 'Restart pending' : attempt.status === 'staged' ? 'Staged' : 'Publishing'} · ${attempt.replacementVersion}`);
    jump.href = `/updates/history#attempt-${attempt.id}`;
    jump.className = 'badge good';
    status.prepend(jump);
  }
  const controls = element('div', '', 'update-actions');
  const review = element('button', 'Review');
  review.dataset.update = update.id;
  review.dataset.file = filename;
  review.disabled = stagingBatch || uploadingReleases.has(update.id);
  review.setAttribute('aria-label', `Review ${name} update`);
  review.addEventListener('click', () => openUpdateReview(update));
  controls.append(review);
  if (release.premium && !attempt && !update.skipped) {
    const download = updateDownload(update);
    if (download) controls.append(download);
    if (historyReady && update.canStage && !readOnly) controls.append(...premiumUpload(row, update));
  }
  if (attempt && attempt.status !== 'publishing') controls.append(unstageButton(attempt));
  const notes = releasePageAction(release, 'Notes ↗');
  if (notes) controls.append(notes);
  if (update.skipped && !readOnly) controls.append(skipUpdateButton(update));
  row.insertCell().append(controls);
  return row;
}

// Use elapsed browser time for motion. A new packet extends the available
// timeline without moving the playhead to the packet boundary.
function plotTime(clock) {
  return Math.min(clock.end, clock.start + (performance.now() - clock.received) * clock.speed);
}

function extendPlot(clock, end, delay) {
  if (clock && clock.end === end && clock.delay === delay) return clock;
  const target = end - delay;
  const current = clock && plotTime(clock);
  const reset = !delay || !clock?.speed || end < clock.end || Math.abs(target - current) > 2000;
  const start = reset ? target : current;
  const speed = delay ? 1 + Math.max(-0.08, Math.min(0.08, (target - start) / 5000)) : 0;
  return {start, end, delay, speed, received: performance.now(), origin: reset ? undefined : clock.origin};
}

const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');

// One frame loop per page, with no animation work for offscreen charts.
const chartFrames = (() => {
  const charts = new Map(), visible = new Set(), active = new Set();
  let frame, timer;
  function schedule() {
    clearTimeout(timer);
    if (!frame && active.size && !document.hidden) frame = requestAnimationFrame(draw);
  }
  function draw() {
    frame = 0;
    let delay = Infinity;
    for (const node of active) {
      const next = visible.has(node) && charts.get(node)();
      if (!next || reducedMotion.matches) active.delete(node);
      else delay = Math.min(delay, Number(next));
    }
    if (active.size && delay > 16) timer = setTimeout(schedule, delay);
    else schedule();
  }
  const observer = new IntersectionObserver(entries => {
    for (const entry of entries) {
      if (entry.isIntersecting) {
        visible.add(entry.target);
        active.add(entry.target);
      } else visible.delete(entry.target);
    }
    schedule();
  });
  function resume() {
    for (const node of visible) active.add(node);
    schedule();
  }
  reducedMotion.addEventListener('change', resume);
  document.addEventListener('visibilitychange', resume);
  return (node, paint) => {
    charts.set(node, paint);
    if (visible.has(node)) {
      active.add(node);
      schedule();
    } else observer.observe(node);
  };
})();

// Ease changes to the vertical range without altering the recorded samples.
function plotScale(previous, target, duration = 350) {
  const initial = previous ? previous() : target;
  if (initial === target || reducedMotion.matches) return () => target;
  const start = performance.now();
  return () => {
    const u = Math.min(1, (performance.now() - start) / duration);
    return reducedMotion.matches || u === 1 ? target : initial + (target - initial) * u * (2 - u);
  };
}

let healthClock;
let healthRange;

function axisTime(time) {
  return new Date(time).toTimeString().slice(0, 8);
}

function selectedPeriod(period, left, right, minimum) {
  const span = period.end - period.start;
  if (span < minimum) return;
  const width = Math.min(span, Math.max(minimum, Math.round(span * Math.abs(right - left))));
  const center = Math.round(period.start + span * (left + right) / 2);
  const start = Math.max(period.start, Math.min(period.end - width, center - Math.floor(width/2)));
  return {start, end: start + width};
}

// A range owns the time axis of all related plots. Keep collecting data while
// inspecting a fixed interval so returning to Live never requires a reload.
function chartRange(id, unit = 1000) {
  const select = $(id);
  const controls = element('span', '', 'chart-controls');
  const reset = element('button', '↺ Live', 'chart-return');
  reset.type = 'button';
  reset.hidden = true;
  reset.title = 'Return to the live time range';
  select.before(controls);
  controls.append(select, reset);
  const custom = new Option('Zoomed', 'zoom');
  custom.disabled = true;
  let preset = select.value, fixed;
  const listeners = [];
  const notify = () => listeners.forEach(fn => fn());
  function resume() {
    fixed = undefined;
    custom.remove();
    select.value = preset;
    reset.hidden = true;
    notify();
  }
  reset.onclick = resume;
  select.onchange = () => { preset = select.value; resume(); };
  function period(end) {
    return fixed || {start:end - Number(preset)*unit, end};
  }
  function labels(start, end, delay = 0) {
    const seconds = Number(preset)*unit/1000;
    const label = t => axisTime(t) + (fixed.end - fixed.start < 2000 ? '.' + new Date(t).getMilliseconds().toString().padStart(3,'0') : '');
    const a = fixed ? label(fixed.start) : (seconds >= 60 && !delay ? seconds/60 + ' min ago' : (seconds + delay/1000) + 's ago');
    const b = fixed ? label(fixed.end) : delay ? delay/1000 + 's ago' : 'Now';
    if (start.textContent !== a) start.textContent = a;
    if (end.textContent !== b) end.textContent = b;
  }
  function bind(node, time, minimum, left = 0, right = 0) {
    node.classList.add('zoomable');
    node.addEventListener('dblclick', () => { if (fixed) resume(); });
    node.addEventListener('pointerdown', event => {
      if (!event.isPrimary || event.button !== 0) return;
      const end = time();
      if (!Number.isFinite(end)) return;
      const bounds = period(end);
      const rect = node.getBoundingClientRect();
      const width = rect.width - left - right;
      if (width <= 0) return;
      const x = e => Math.min(width, Math.max(0, e.clientX - rect.left - left));
      const from = x(event);
      const overlay = element('div', '', 'chart-selection');
      overlay.style.top = rect.top + 'px';
      overlay.style.height = rect.height + 'px';
      node.setPointerCapture(event.pointerId);
      const abort = new AbortController();
      const options = {signal:abort.signal};
      function cancel() {
        overlay.remove();
        abort.abort();
        if (node.hasPointerCapture(event.pointerId)) node.releasePointerCapture(event.pointerId);
      }
      node.addEventListener('pointermove', e => {
        if (e.pointerId !== event.pointerId) return;
        const to = x(e);
        if (Math.abs(to-from) < 4) { overlay.remove(); return; }
        overlay.style.left = rect.left + left + Math.min(from,to) + 'px';
        overlay.style.width = Math.abs(to-from) + 'px';
        if (!overlay.isConnected) document.body.append(overlay);
      }, options);
      node.addEventListener('pointerup', e => {
        if (e.pointerId !== event.pointerId) return;
        cancel();
        const to = x(e);
        if (Math.abs(to-from) < 6) return;
        const zoom = selectedPeriod(bounds, from/width, to/width, minimum);
        if (!zoom) return;
        fixed = zoom;
        select.append(custom);
        select.value = 'zoom';
        reset.hidden = false;
        notify();
      }, options);
      node.addEventListener('lostpointercapture', cancel, options);
      node.addEventListener('pointercancel', cancel, options);
      window.addEventListener('keydown', e => { if (e.key === 'Escape') cancel(); }, options);
      window.addEventListener('blur', cancel, options);
    });
  }
  return {period, labels, bind, controls, onChange: fn => listeners.push(fn), get fixed() {return fixed;}};
}

function healthTime() {
  return healthClock && plotTime(healthClock);
}

function setupHealthRange() {
  healthRange = chartRange('health-range');
  healthRange.bind($('bandwidth').querySelector('svg'), healthTime, 3000);
}

function playbackDelay(report) {
  if (reducedMotion.matches) return 0;
  if (!livePage.streaming) return 2200;
  return report.direct ? 500 : 1400;
}

// Rebuild SVG geometry only when data arrives. Move every line by the same
// elapsed time between reports, including the two host bandwidth traces.
function historyPath(path, points, key, scale, width, height, maxGap, extent) {
  let d = '';
  const {start, end} = healthRange.period(points.at(-1).time);
  const units = width / (end-start);
  points.forEach((point, index) => {
    if (point[key] == null || point.time < start - 5000 || point.time > end + maxGap) return;
    const elapsed = end - point.time;
    const previous = points[index - 1];
    const join = d && previous && previous[key] != null && point.time - previous.time < maxGap;
    const x = width - elapsed * units;
    const y = height - 3 - (height - 6) * Math.min(1, point[key] / scale);
    d += `${join ? 'L' : 'M'}${x.toFixed(3)} ${y.toFixed(2)}`;
  });
  path.setAttribute('d', d);
  chartFrames(path, () => {
    if (!healthClock) return false;
    const lag = reducedMotion.matches || healthRange.fixed ? 0 : end - plotTime(healthClock);
    const factor = extent ? scale / extent() : 1;
    path.setAttribute('transform', `translate(${Math.max(0, lag) * units} ${(height - 3) * (1 - factor)}) scale(1 ${factor})`);
    return lag > 0 || factor !== 1;
  });
}

function bitRate(value) {
  if (value == null) return '—';
  const units = ['bit/s', 'kbit/s', 'Mbit/s', 'Gbit/s', 'Tbit/s'];
  let i = 0;
  while (value >= 1000 && i < units.length - 1) { value /= 1000; i++; }
  return Number(value.toPrecision(3)) + ' ' + units[i];
}

let bandwidthScale, dashOrigin;
function renderBandwidth(points, latest = points.at(-1)) {
  const bandwidth = $('bandwidth');
  bandwidth.hidden = !points.some(p => p.network);
  if (bandwidth.hidden) { bandwidthScale = undefined; return; }
  const current = latest?.network;
  $('network-in').textContent = bitRate(current?.rxBps);
  $('network-out').textContent = bitRate(current?.txBps);
  const {start,end} = healthRange.period(points.at(-1).time);
  const rates = points.filter(p => p.time >= start-5000 && p.time <= end+5000).map(p => ({time:p.time, ...p.network}));
  if (!rates.length) {
    for (const path of bandwidth.querySelectorAll('path')) path.setAttribute('d','');
    healthRange.labels($('bandwidth-start'), $('bandwidth-end'));
    $('network-scale').textContent = 'No readings';
    return;
  }
  const peak = rates.reduce((max, p) => p.time < start || p.time > end ? max : Math.max(max, p.rxBps ?? 0, p.txBps ?? 0), 0);
  healthRange.labels($('bandwidth-start'), $('bandwidth-end'));
  $('network-scale').textContent = 'Peak ' + bitRate(peak);
  bandwidthScale = plotScale(bandwidthScale, peak || 1);
  // Keep the dashed line anchored when old segments leave the sliding window.
  const svg = bandwidth.querySelector('svg');
  const px = svg.clientWidth / (end-start), py = svg.clientHeight * 58 / 64 / (peak || 1);
  let phase = 0;
  if (dashOrigin && dashOrigin.px === px && dashOrigin.py === py) {
    phase = dashOrigin.phase;
    const older = dashOrigin.rates;
    for (let i=1; i<older.length && older[i].time <= rates[0].time; i++) {
      const a = older[i-1], b = older[i];
      if (b.time-a.time >= 5000 || a.txBps == null || b.txBps == null) phase = 0;
      else phase = (phase + Math.hypot((b.time-a.time)*px, (b.txBps-a.txBps)*py)) % 9;
    }
  }
  dashOrigin = {rates, phase, px, py};
  svg.querySelector('.tx').setAttribute('stroke-dashoffset', phase);
  for (const direction of ['rx', 'tx']) {
    historyPath(bandwidth.querySelector('path.' + direction), rates, direction + 'Bps', peak || 1, 1000, 64, 5000, bandwidthScale);
  }
}

function tickSeverity(value, watch, investigate) {
  return value >= investigate ? 'tick-slow' : value >= watch ? 'tick-warn' : 'tick-good';
}

function tpsSeverity(tps) {
  return tps < 18 ? 'tick-slow' : tps < 19.5 ? 'tick-warn' : 'tick-good';
}

// A single peak, short live TPS dip or high percentile is not a diagnosis.
// Count a percentage and its inverse only once, and avoid inflated startup rates.
function tickPressure(point, stats) {
  if (!stats) return point.tps < 19.5 || point.mspt >= 40;
  const minute = stats.windows[2], c = stats.consistency;
  const recentTPS = stats.windows[0].count >= 5 ? stats.tps5 : null;
  const avg = Math.max(point.mspt, stats.windows[0].avg, minute.avg);
  const rate = c && c.overBudget >= 3 ? 100 * c.overBudget / minute.count : 0;
  const repeated = rate >= 1 || c?.longestRun >= 2;
  const slow = point.tps < 19.5 || (recentTPS != null && recentTPS < 19.5);
  const loaded = avg >= 40 || c?.p95 >= 40;
  // A sustained loss of throughput or a serious run of overruns is evidence
  // even if the other averages dilute it.
  return point.tps < 18 || (recentTPS != null && recentTPS < 18) ||
    (point.tps < 19.5 && recentTPS != null && recentTPS < 19.5) ||
    avg >= 50 || rate >= 5 || c?.longestRun >= 5 ||
    (rate >= 1 && c.p99 >= 75) ||
    (slow && (loaded || repeated)) || (loaded && repeated);
}

function consistencyReadings(minute, stats, pressure) {
  const ms = value => value.toFixed(2) + ' ms';
  const percent = stats.overBudget * 100 / minute.count;
  const frequency = tickSeverity(percent, 1, 5);
  const frequencyHelp = 'Watch when at least 1% of ticks exceed 50 ms. Investigate at 5% or more.';
  return [
    ['Average', ms(minute.avg), tickSeverity(minute.avg, 40, 50),
      'Total time spent processing ticks divided by the number observed. Watch at 40 ms and investigate at 50 ms, the budget for 20 TPS.'],
    ['95th percentile', ms(stats.p95), tickSeverity(stats.p95, 40, 50),
      'At least 95% of ticks finished in this time or less. A high value suggests recurring load. Watch at 40 ms and investigate at 50 ms.'],
    ['99th percentile', ms(stats.p99), tickSeverity(stats.p99, 50, 100),
      'At least 99% of ticks finished in this time or less. This highlights slow ticks while ignoring the rarest spikes. Watch at 50 ms and investigate at 100 ms.'],
    ['Maximum', ms(minute.max), tickSeverity(minute.max, 75, 200),
      'The single slowest tick. An isolated spike just over 50 ms can be harmless. Watch at 75 ms and investigate at 200 ms.'],
    ['Over budget', number.format(stats.overBudget) + ' / ' + number.format(minute.count), frequency,
      'Ticks taking more than 50 ms out of all ticks recorded in the last minute. The count builds up after startup. ' + frequencyHelp],
    ['Within budget', (100 - percent).toFixed(2) + '%', frequency,
      'The percentage of observed ticks that finished in 50 ms or less. Higher means more consistent timing. ' + frequencyHelp],
    ['Longest streak', stats.longestRun + (stats.longestRun === 1 ? ' tick' : ' ticks'), tickSeverity(stats.longestRun, 2, 5),
      'The most consecutive ticks over 50 ms. Several in a row can cause noticeable stutter. Watch at 2 and investigate at 5.'],
  ].map(([label, value, severity, help]) => {
    if (!pressure && severity !== 'tick-good') {
      return [label, value, 'tick-good', 'Other readings do not confirm a slowdown. ' + help];
    }
    return [label, value, severity, help];
  });
}

// Use the same tick-end range as drawTicks, before any pixel/slot grouping.
function summarizeTickGraph(series, {start, end}) {
  const ticks = series.filter(t => t.time >= start && t.time <= end);
  if (!ticks.length) return null;
  let streak = 0, longestRun = 0, missing = 0;
  for (const [i, tick] of ticks.entries()) {
    if (i && tick.number !== ticks[i - 1].number + 1) {
      missing += Math.max(0, tick.number - ticks[i - 1].number - 1);
      streak = 0;
    }
    streak = tick.ms > 50 ? streak + 1 : 0;
    longestRun = Math.max(streak, longestRun);
  }
  const sorted = ticks.slice().sort((a,b) => a.ms - b.ms);
  const percentile = p => sorted[Math.ceil(sorted.length * p) - 1].ms;
  const worst = sorted.slice(-12).reverse().map(t => ({endUnixMs:t.time, durationMs:t.ms}));
  return {
    startUnixMs:Math.round(start), endUnixMs:Math.round(end),
    firstTickEnd:ticks[0].time, lastTickEnd:ticks.at(-1).time, observedTicks:ticks.length, missingBetween:missing,
    meanMs:ticks.reduce((sum,t) => sum + t.ms, 0) / ticks.length,
    medianMs:percentile(.5), p95Ms:percentile(.95), p99Ms:percentile(.99), maxTickMs:worst[0].durationMs,
    over50ms:ticks.filter(t => t.ms > 50).length, longestRunOver50ms:longestRun,
    atLeast100ms:ticks.filter(t => t.ms >= 100).length, atLeast200ms:ticks.filter(t => t.ms >= 200).length,
    longestIndividualTicks:worst,
  };
}

function setupHealth() {
  if ($('spike-panel')) setupSpikeProfiler();
  setupHealthRange();
  const panel = $('server-health');
  const button = $('empty-restart');
  const dialog = $('empty-restart-dialog');
  const send = $('empty-restart-send');
  const info = $('empty-restart-info');
  const values = $('health-metrics');
  const summary = $('health-summary');
  const feedback = $('health-feedback');
  let latest, action, busy = false;
  const playerList = $('player-list');
  const viewPlayers = $('view-players');
  const playerSearch = $('player-search');
  const playerSort = $('player-sort');
  let lastRoster;
  function renderPlayers() {
    if (!playerList.open) return;
    const players = latest?.players;
    const query = playerSearch.value.trim().toLowerCase();
    const order = playerSort.value;
    const key = JSON.stringify([players, query, order]);
    if (lastRoster === key) return;
    lastRoster = key;
    const point = latest?.samples.at(-1);
    const count = players?.filter(p => !p.excluded).length;
    const average = point?.ping == null ? 'No average' : Math.round(point.ping) + ' ms average';
    $('player-summary').textContent = players ? `${players.length} online · ${average} · ${count} included` : '';
    const matches = (players || []).filter(p => p.name.toLowerCase().includes(query));
    matches.sort((a, b) => {
      if (order !== 'name') {
        const missing = Number(a.excluded === 'unavailable') - Number(b.excluded === 'unavailable');
        if (missing) return missing;
      }
      const diff = order === 'high' ? b.ping - a.ping : order === 'low' ? a.ping - b.ping : 0;
      return diff || a.name.localeCompare(b.name);
    });
    $('players-empty').textContent = !players ? 'Live player list unavailable.' :
      !players.length ? 'No players online.' : !matches.length ? 'No matching players.' : '';
    $('player-table').hidden = !matches.length;
    $('player-rows').replaceChildren(...matches.map(player => {
      const row = element('tr');
      const missing = player.excluded === 'unavailable';
      const reason = missing ? 'No · No reading' : player.excluded === 'lan' ? 'No · LAN' : player.excluded ? 'No · Unknown address' : 'Yes';
      const ping = element('td', missing ? 'Unavailable' : player.ping + ' ms');
      if (player.pingSource === 'geyser') ping.append(element('small','Bedrock · Geyser'));
      if (player.pingSource === 'bedrock') ping.append(element('small','Bedrock'));
      row.append(element('td', player.name), ping, element('td', reason));
      return sortValues(row, player.name, missing ? null : player.ping);
    }));
  }
  viewPlayers.addEventListener('click', () => {
    playerList.showModal();
    renderPlayers();
  });
  $('players-close').addEventListener('click', () => playerList.close());
  playerList.addEventListener('close', () => {
    lastRoster = undefined;
    playerSearch.value = '';
    $('player-rows').replaceChildren();
  });
  playerSearch.addEventListener('input', renderPlayers);
  playerSort.addEventListener('change', renderPlayers);
  let requested, deadline;
  const graph = $('tick-graph');
  const ctx = graph.getContext('2d');
  let ticks = [], history = [], playback, accent, danger, pressure = false;
  const tickRange = chartRange('tick-range');
  tickRange.bind(graph, healthTime, 500);
  let frozenTicks, frozenHistory, tickScale;
  if ($('ai-tick-range')) {
    window.dashboardTickRange = () => playback && summarizeTickGraph(frozenTicks || ticks, tickRange.period(plotTime(playback)));
  }
  tickRange.onChange(() => {
    frozenTicks = tickRange.fixed ? frozenTicks || ticks.slice() : undefined;
    if (latest) renderTicks(latest);
  });
  healthRange.onChange(() => {
    frozenHistory = healthRange.fixed ? frozenHistory || history.slice() : undefined;
    if (latest) render(latest);
  });

  // Keep the target and its accessible description stable across live updates.
  let activeTip;
  function hideTip() {
    if (activeTip) activeTip.hidden = true;
    activeTip = null;
  }
  function explain(target, id, description) {
    let tip = $(id);
    if (tip) {
      if (tip.textContent !== description) tip.textContent = description;
      return;
    }
    tip = element('div', description, 'health-tip');
    tip.id = id;
    tip.hidden = true;
    tip.setAttribute('role', 'tooltip');
    document.body.append(tip);
    target.tabIndex = 0;
    target.setAttribute('aria-describedby', id);
    target.classList.add('health-help');
    function show() {
      hideTip();
      activeTip = tip;
      tip.hidden = false;
      const rect = target.getBoundingClientRect();
      const left = rect.left + (rect.width - tip.offsetWidth) / 2;
      const above = rect.top - tip.offsetHeight - 8;
      tip.style.left = Math.max(8, Math.min(left, document.documentElement.clientWidth - tip.offsetWidth - 8)) + 'px';
      tip.style.top = Math.max(8, above >= 8 ? above : Math.min(rect.bottom + 8, innerHeight - tip.offsetHeight - 8)) + 'px';
    }
    function leave() {
      if (activeTip === tip) hideTip();
    }
    target.addEventListener('pointerenter', show);
    target.addEventListener('pointerleave', leave);
    target.addEventListener('focus', show);
    target.addEventListener('blur', leave);
  }
  document.addEventListener('keydown', event => { if (event.key === 'Escape') hideTip(); });
  document.addEventListener('scroll', hideTip, true);
  window.addEventListener('resize', hideTip);
  explain(graph, 'tick-help', 'Each bar shows tick duration in a fixed 50 ms slot. If several ticks land in one slot during catch-up, the tallest wins. The number above shows the latest completed tick in playback. A short buffer keeps the chart moving between reports. Gaps can indicate a stall or missing readings. The dashed line marks the 50 ms budget. Bars above it turn red only when other readings also indicate trouble.');
  const contextHelp = ' Colors consider TPS, average tick time and repeated overruns together. Isolated spikes can stay green.';
  const tpsHelp = 'Watch below 19.5 TPS and investigate below 18 TPS.' + contextHelp;
  explain($('tps-windows'), 'tps-help', 'Ticks completed per second. The 5-second reading reacts quickly to stalls. Paper’s 1, 5 and 15-minute averages show whether the slowdown persists. ' + tpsHelp);
  explain($('mspt-windows').closest('table'), 'mspt-help', 'Average, shortest and longest tick in each rolling window, in milliseconds. Watch the average or minimum at 40 ms and investigate at 50 ms. Isolated peaks have more leeway. Watch at 75 ms and investigate at 200 ms.' + contextHelp);
  explain($('tick-latest'), 'latest-tick-help', 'Duration of the latest completed tick in graph playback. Watch individual spikes at 75 ms and investigate at 200 ms. The graph uses a 50 ms budget.' + contextHelp);
  explain($('cpu-load').parentElement, 'cpu-help', 'System measures recent CPU use across the host. JVM measures the share used by the Java server process across all cores. A busy main thread can slow ticks even when overall CPU use is low.');
  explain($('heap-gauge'), 'heap-help', 'The bar shows Java heap used as a share of the maximum. The numbers above show used, committed and maximum memory in MiB. Committed memory is already reserved for the JVM heap and can grow.');
  explain($('profile-rows'), 'profile-help', 'Each bar shows the share of main-thread samples where this plugin was the innermost plugin on the stack. Samples include waiting time. The method beside the bar appeared most often for that plugin.');

  // Advance on the browser clock between reports. Never scroll past known data.
  function renderConsistency(stats) {
    const section = $('tick-consistency');
    section.hidden = !stats.consistency;
    if (section.hidden) return;
    const container = $('consistency-values');
    const readings = consistencyReadings(stats.windows[2], stats.consistency, pressure);
    readings.forEach(([label, value, severity, help], index) => {
      let item = container.children[index];
      if (!item) {
        item = element('div');
        item.append(element('span', label), element('strong'));
        container.append(item);
      }
      const output = item.lastElementChild;
      if (output.textContent !== value) output.textContent = value;
      if (output.className !== severity) output.className = severity;
      const status = {'tick-good':'Healthy', 'tick-warn':'Watch', 'tick-slow':'Investigate'}[severity];
      explain(item, 'consistency-help-' + index, status + ' · ' + help + contextHelp);
    });
  }

  // A paused snapshot must also repaint when its panel expands or the theme changes.
  function repaintTicks() {
    accent = getComputedStyle(graph).color;
    danger = getComputedStyle(document.querySelector('.tick-legend .tick-slow')).color;
    if (playback) chartFrames(graph, drawTicks);
  }
  new ResizeObserver(repaintTicks).observe(graph);
  document.addEventListener('appearancechange', repaintTicks);

  function bufferTicks(batch, clock) {
    playback = clock;
    // Longer file snapshots may arrive mid-stream. Fill holes, but don't pop
    // older history into the empty left side of a newly opened chart.
    const cutoff = Math.max(clock.start - 60000, ticks[0]?.time ?? -Infinity);
    const byNumber = new Map(ticks.filter(t => t.time >= cutoff).map(t => [t.number, t]));
    for (const t of batch) {
      if (t.time >= cutoff && !byNumber.has(t.number)) byNumber.set(t.number, {...t});
    }
    ticks = [...byNumber.values()].sort((a, b) => a.number - b.number);
    // Paper timestamps tick ends. Align by estimated start so a longer tick
    // doesn't steal space from its neighbour. Keep stalls before the slow bar.
    for (const t of ticks) {
      const at = t.time - Math.min(t.ms, 50);
      playback.origin ??= at;
      t.slot = playback.origin + Math.round((at - playback.origin) / 50) * 50;
    }
  }

  function drawTicks() {
    if (!latest?.stats || feed.stopped || document.hidden || !graph.clientWidth) return;
    const ratio = window.devicePixelRatio || 1;
    const width = graph.clientWidth, height = graph.clientHeight;
    if (graph.width !== Math.round(width * ratio) || graph.height !== Math.round(height * ratio)) {
      graph.width = Math.round(width * ratio);
      graph.height = Math.round(height * ratio);
    }
    ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
    ctx.clearRect(0, 0, width, height);
    const {start, end:now} = tickRange.period(plotTime(playback));
    const span = now-start;
    const series = frozenTicks || ticks;
    let max = 60;
    let visible;
    for (const t of series) {
      if (t.time > now || t.time < start) continue;
      max = Math.max(max, t.ms);
      visible = t;
    }
    const label = visible ? visible.ms.toFixed(2) + ' ms' : '';
    const latestTick = $('tick-latest');
    if (latestTick.textContent !== label) latestTick.textContent = label;
    const color = visible && (pressure ? tickSeverity(visible.ms, 75, 200) : 'tick-good');
    if (!color || !latestTick.classList.contains(color)) {
      latestTick.classList.remove('tick-good', 'tick-warn', 'tick-slow');
      if (color) latestTick.classList.add(color);
    }
    // Show a new spike in full immediately, then ease the scale back down
    // when it leaves the window instead of jumping every remaining bar.
    if (!tickScale || tickScale.peak !== max) {
      const previous = tickScale?.value;
      tickScale = {peak:max, value:plotScale(previous && previous() > max && playback.speed ? previous : null, max)};
    }
    const extent = tickScale.value();
    const scale = (height - 4) / extent;
    const pitch = width * 50 / span;
    const bar = Math.max(1 / ratio, pitch - Math.min(0.7, pitch * 0.2));
    let previous;
    for (const t of series) {
      if (t.time > now || t.time < start) continue;
      if (previous?.slot === t.slot && previous.ms >= t.ms) continue;
      previous = t;
      const x = width * (1 - (now - t.slot) / span);
      if (x + bar <= 0) continue;
      ctx.fillStyle = pressure && t.ms > 50 ? danger : accent;
      ctx.fillRect(x, height, bar, -Math.max(1, t.ms * scale));
    }
    ctx.fillStyle = pressure ? danger : accent;
    for (let x = 0; x < width; x += 8) ctx.fillRect(x, height - 50 * scale, 4, 1);
    return extent !== max || (!tickRange.fixed && playback.speed && now < playback.end);
  }

  function renderTicks(report) {
    const stats = report?.stats;
    $('tick-fold').hidden = $('tick-stats').hidden = !stats;
    if (!stats) { ticks = []; playback = null; tickScale = undefined; return; }
    const p = report.samples.at(-1);
    const delay = healthClock.delay;
    renderConsistency(stats);
    bufferTicks(stats.ticks, healthClock);
    repaintTicks();
    $('tick-mode').textContent = tickRange.fixed ? 'Paused' : (report.direct ? 'Direct' : 'File') + (delay ? ' · Buffered' : ' · Snapshot');
    tickRange.labels($('tick-start'), $('tick-end'), delay);
    const tps = [stats.tps5, p.tps, stats.tps5m, stats.tps15m];
    $('tps-windows').replaceChildren(...['5s', '1m', '5m', '15m'].map((label, index) => {
      const group = element('div');
      const v = tps[index];
      group.append(element('small', 'TPS · ' + label), element('strong', v.toFixed(2), pressure ? tpsSeverity(v) : 'tick-good'));
      return group;
    }));
    $('mspt-windows').replaceChildren(...stats.windows.map(w => {
      const row = element('tr');
      row.title = w.count + ' ticks observed';
      row.append(element('th', w.seconds + 's'));
      for (const v of [w.avg, w.min]) row.append(element('td', v.toFixed(2), pressure ? tickSeverity(v, 40, 50) : 'tick-good'));
      row.append(element('td', w.max.toFixed(2), pressure ? tickSeverity(w.max, 75, 200) : 'tick-good'));
      return sortValues(row, w.seconds, w.avg, w.min, w.max);
    }));
    const percent = v => v == null ? '—' : v.toFixed(1) + '%';
    $('cpu-load').textContent = percent(stats.cpu) + ' system · ' + percent(stats.process) + ' JVM';
    const mib = v => Math.round(v / 1048576).toLocaleString();
    $('heap-load').textContent = mib(p.heap) + ' / ' + mib(stats.committed) + ' MiB · Max ' + mib(report.maxHeap);
    $('heap-gauge').max = report.maxHeap;
    $('heap-gauge').value = p.heap;
  }

  function metric(index, label, value, unit, points, key, scale) {
    let card = values.children[index];
    if (!card) {
      card = element('div', '', 'health-metric');
      const line = element('div');
      line.append(element('strong'), element('small'));
      const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      svg.setAttribute('viewBox', '0 0 160 32');
      svg.setAttribute('preserveAspectRatio', 'none');
      svg.setAttribute('aria-hidden', 'true');
      svg.append(document.createElementNS(svg.namespaceURI, 'path'));
      healthRange.bind(svg, healthTime, 3000);
      const scale = element('div', '', 'tick-scale');
      scale.append(element('span', '2 min ago'), element('span', 'Now'));
      card.append(element('span'), line, svg, scale);
      values.append(card);
    }
    card.querySelector('span').textContent = label;
    const reading = card.querySelector('strong');
    reading.textContent = value;
    if (key === 'instant' || key === 'tps') reading.className = pressure ? tpsSeverity(key === 'instant' ? latest.stats.instant : points.at(-1).tps) : 'tick-good';
    if (key === 'mspt') reading.className = pressure ? tickSeverity(points.at(-1).mspt, 40, 50) : 'tick-good';
    card.querySelector('small').textContent = unit;
    const descriptions = {
      online: 'Connected players, including LAN players. The top of the graph represents the configured player limit.',
      ping: 'Average round-trip latency in milliseconds ' + (latest.stats?.excludeLan ? 'for eligible non-LAN players.' : 'for players with ping readings.') + ' Bedrock uses the client’s ping to Geyser when available. Missing readings are excluded. The line tops out at 200 ms.',
      instant: 'Ticks per second over roughly the last half second. Dips below 20 show short slowdowns that longer averages can hide.',
      tps: 'Paper’s one-minute average ticks per second. The top is 20 TPS, normal game speed. The average can stay low briefly after recovery.',
      mspt: 'Paper’s average processing time per tick over the last 5 seconds, in milliseconds. Lower is better. The line tops out at 50 ms, the budget for 20 TPS. Check the tick chart for individual spikes.',
      heap: 'Java heap in use, in GiB, relative to the maximum heap. Drops often reflect garbage collection. This excludes memory used outside the Java heap.',
    };
    const guide = key === 'mspt' ? ' Watch at 40 ms and investigate at 50 ms.' + contextHelp : key === 'instant' || key === 'tps' ? ' ' + tpsHelp : '';
    explain(card, 'metric-help-' + index, descriptions[key] + guide + ' Drag across any graph to zoom. The value above stays live.');
    const axis = card.querySelector('.tick-scale');
    healthRange.labels(axis.firstElementChild, axis.lastElementChild);
    historyPath(card.querySelector('path'), frozenHistory || points, key, scale, 160, 32, 15000);
  }

  const bandwidth = $('bandwidth');
  explain(bandwidth, 'bandwidth-help', 'Incoming and outgoing traffic across network interfaces on the Paper host or container, including other applications. Loopback is excluded. Rates use bits per second, sampled about once a second. Both lines share the peak of the selected range. Drag to zoom. Gaps indicate unavailable readings.');
  explain($('plan-age'), 'plan-age-help', 'The time shown is the gap between the end of the latest recorded minute and the latest live reading. Plan records one minute at a time. PaperMCDash checks for completed minutes every 30 seconds, so the gap can exceed a minute. Live graphs update independently.');
  let planKey;
  function renderPlan(report) {
    const plan = report?.plan;
    $('plan-history').hidden = !plan;
    if (!plan) return;
    const seconds = Math.floor((report.samples.at(-1).time - plan.time) / 1000);
    const age = seconds < 60 ? `${seconds}s` : `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
    $('plan-age').textContent = `Latest recorded minute ended ${age} ago`;
    if (planKey === plan.time) return;
    planKey = plan.time;
    function row(period, data) {
      const tr = element('tr');
      tr.append(element('th', period), element('td', data.players.toFixed(data.samples ? 1 : 0)),
        element('td', Math.round(data.entities).toLocaleString()), element('td', Math.round(data.chunks).toLocaleString()),
        element('td', data.tps.toFixed(2), tpsSeverity(data.tps)));
      return sortValues(tr, period, data.players, data.entities, data.chunks, data.tps);
    }
    const rows = $('plan-rows');
    rows.replaceChildren(row('Latest recorded minute', plan));
    if (plan.average) rows.append(row(`Prior hour avg · ${plan.average.samples} samples`, plan.average));
  }

  function renderProfile(profile) {
    const panel = $('tick-profile');
    panel.hidden = !profile;
    if (!profile) return;
    const stamp = date.format(profile.start);
    const top = profile.top || [];
    const share = hits => Math.round(100 * hits / profile.samples);
    const lead = top.length ? ` · ${top[0].plugin} ${share(top[0].hits)}%` : '';
    const title = profile.running ? 'Sampling main thread…' : profile.manual ? 'Manual profile' : 'Lag profile';
    $('profile-summary').textContent = `${title} · ${stamp} · ${profile.samples} samples${lead}`;
    const rows = $('profile-rows');
    rows.replaceChildren();
    for (const entry of top) {
      const row = element('div', '', 'profile-row');
      const bar = document.createElement('progress');
      bar.max = profile.samples;
      bar.value = entry.hits;
      bar.setAttribute('aria-label', entry.plugin + ' share of main-thread samples');
      row.append(element('strong', entry.plugin), bar,
        element('span', `${share(entry.hits)}% · ${entry.hits}/${profile.samples}`),
        element('code', `${entry.method} (${entry.methodHits} hits)`));
      rows.append(row);
    }
    if (!top.length) rows.append(element('span', profile.running ? 'Collecting samples…' : 'No plugin frames identified.'));
    else {
      const remaining = profile.samples - top.reduce((n, item) => n + item.hits, 0);
      if (remaining) rows.append(element('small', `${remaining} samples outside the listed plugins, including any idle time.`));
    }
  }

  function render(report, error) {
    const p = report?.samples?.at(-1);
    if (!report?.live || report.uptime < latest?.uptime || p?.time < history.at(-1)?.time) {
      ticks = [];
      history = [];
    }
    if (report?.live) {
      const last = history.at(-1)?.time || 0;
      history = history.filter(point => p.time - point.time <= 605000);
      for (const point of report.samples) {
        if (point.time > last) history.push({ ...point, instant: point === p ? report.stats?.instant : null });
      }
    }
    latest = report?.live ? report : null;
    viewPlayers.hidden = readOnly || !latest?.players;
    renderPlayers();
    pressure = latest && tickPressure(p, latest.stats);
    renderTicks(latest);
    renderBandwidth(frozenHistory || history, history.at(-1));
    $('bandwidth-fold').hidden = $('bandwidth').hidden;
    renderPlan(latest);
    renderProfile(latest?.profile);
    panel.hidden = !report && !error;
    healthRange.controls.hidden = !latest;
    values.hidden = !latest;
    button.hidden = readOnly || !latest;
    if (!latest) {
      hideTip();
      summary.textContent = error || (report ? 'No live readings · Last sample ' + date.format(report.samples.at(-1).time) : '');
      $('health-rating').textContent = 'Unavailable';
      $('health-rating').className = 'badge';
      send.disabled = true;
      return;
    }
    const { pending, remaining, capacity, maxHeap, uptime, restartReady, stats } = report;
    const samples = history;
    const slow = pressure && (p.tps < 18 || p.mspt >= 50);
    const warning = pressure && (p.tps < 19.5 || p.mspt >= 40);
    $('health-rating').textContent = slow ? 'Lagging' : warning ? 'Under load' : 'Healthy';
    $('health-rating').className = 'badge ' + (slow ? 'issue' : warning ? 'review' : 'good');
    const age = `${Math.floor(uptime / 3600)}h ${Math.floor(uptime / 60) % 60}m`;
    const status = pending ? (p.online ? 'Waiting for players to leave' : `Restart in ~${remaining}s`) : '';
    const subtitle = `Paper ${report.minecraft} · Uptime ${age} · ${new Date(p.time).toLocaleTimeString()}`;
    summary.textContent = [subtitle, status].filter(Boolean).join(' · ');
    const gib = bytes => (bytes / 1073741824).toFixed(1);
    metric(0, 'Players online', String(p.online), `/ ${capacity}`, samples, 'online', Math.max(1, capacity));
    metric(1, stats?.excludeLan ? 'Ping · excluding LAN' : 'Average ping', p.ping == null ? '—' : String(Math.round(p.ping)),
      p.ping == null ? p.online ? 'No eligible players' : 'No players' : stats ? 'ms · ' + stats.pingPlayers + '/' + p.online : 'ms', samples, 'ping', 200);
    if (stats) metric(2, 'Live TPS', stats.instant.toFixed(1), '0.5 s', samples, 'instant', 20);
    else metric(2, 'TPS', p.tps.toFixed(1), '1 min', samples, 'tps', 20);
    metric(3, 'MSPT', p.mspt.toFixed(1), 'ms / tick · 5 s', samples, 'mspt', 50);
    metric(4, 'Heap used', gib(p.heap), `/ ${gib(maxHeap)} GiB`, samples, 'heap', maxHeap);
    if (requested && (pending === (requested === 'wait-empty') || Date.now() > deadline)) {
      feedback.textContent = pending === (requested === 'wait-empty') ? '' : 'No confirmation received. Check Console before retrying.';
      requested = null;
    }
    button.textContent = pending ? 'Cancel restart' : 'Restart when empty';
    button.disabled = busy || Boolean(requested);
    if (dialog.open && action && (pending !== (action === 'cancel-empty') || (!pending && !restartReady))) {
      send.disabled = true;
      info.textContent = 'Restart status changed. Close this dialog and check the current state.';
    }
  }

  button.addEventListener('click', async () => {
    if (!latest || busy) return;
    action = latest.pending ? 'cancel-empty' : 'wait-empty';
    const cancel = action === 'cancel-empty';
    $('empty-restart-title').textContent = button.textContent;
    send.disabled = true;
    send.textContent = cancel ? 'Cancel restart' : 'Schedule restart';
    info.textContent = 'Checking the terminal bridge…';
    dialog.showModal();
    if (!cancel && !latest.restartReady) {
      info.textContent = 'Check settings.restart-script in spigot.yml. Paper needs an existing script that starts your server again.';
      return;
    }
    const explanation = cancel ? 'Cancel the companion countdown? Queued JARs will remain in place.'
      : 'Paper will restart after 30 continuous seconds with no players online. A join resets the timer. This uses the Paper restart script and leaves any UAR schedule unchanged.';
    if (!state.hasControl) {
      info.textContent = explanation + ' Run dashrestart ' + (cancel ? 'cancel' : 'wait') + ' in the Paper console or configure the authenticated tmux bridge.';
      return;
    }
    busy = true;
    button.disabled = true;
    try {
      const status = await request('/api/console/server');
      if (!status.emptyRestart || !status.canRestart) {
        info.textContent = !status.emptyRestart ? 'Update the paper-terminal bridge in Console to enable companion controls.' : 'The Paper console is unavailable.';
        return;
      }
      if (!latest || latest.pending !== cancel || (!cancel && !latest.restartReady)) {
        info.textContent = 'Restart status changed. Check the dashboard before retrying.';
        return;
      }
      info.textContent = explanation + ' Sending this command replaces unfinished input in tmux.';
      send.disabled = false;
    } catch (error) {
      info.textContent = error.message;
    } finally {
      busy = false;
      button.disabled = false;
    }
  });
  $('empty-restart-close').addEventListener('click', () => dialog.close());
  send.addEventListener('click', async () => {
    if (send.disabled || busy || !latest) return;
    busy = button.disabled = send.disabled = true;
    dialog.close();
    try {
      const result = await request('/api/console/server', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ action }),
      });
      feedback.textContent = result.message || 'Check the Paper console for confirmation.';
      requested = action;
      deadline = Date.now() + 15000;
    } catch (error) {
      feedback.textContent = error.message;
    } finally {
      busy = false;
      button.disabled = Boolean(requested);
    }
  });

  const feed = subscribeHealth(render);
}

function subscribeHealth(render) {
  let live = false, lastReport;
  function update(report, error) {
    if (!report?.live || report.uptime < lastReport?.uptime) healthClock = undefined;
    if (report?.live) healthClock = extendPlot(healthClock, report.samples.at(-1).time, playbackDelay(report));
    lastReport = report;
    live = Boolean(report?.live);
    render(report, error);
  }
  reducedMotion.addEventListener('change', () => { if (live) update(lastReport); });
  livePage.on('health', report => {
    if (report?.error) update(null, report.error);
    else update(report);
  });
  livePage.watch('healthFallback', async () => {
    if (livePage.streaming) return;
    try {
      const report = await request('/api/health', {signal:AbortSignal.timeout(6000)});
      if (!livePage.streaming) update(report);
    } catch (error) {
      if (!livePage.streaming) update(null, error.message);
    }
  }, () => live ? 1000 : 5000);
  return livePage;
}

function renderUpdates() {
  const category = $('release-summary').querySelector('[aria-pressed="true"]').dataset.category;
  const query = $('update-filter').value.trim().toLowerCase();
  const provider = $('update-provider');
  const order = $('update-order').value;
  const providers = [...new Set(updates.map(item => item.release.provider).filter(Boolean))].sort();
  if (JSON.stringify(providers) !== provider.dataset.options) {
    const previous = provider.value;
    provider.replaceChildren(new Option('All providers', ''), ...providers.map(name => new Option(name, name)));
    provider.value = providers.includes(previous) ? previous : '';
    provider.dataset.options = JSON.stringify(providers);
  }
  const providersWithIssues = [...new Set((state.lookupIssues || []).map(issue => issue.provider))];
  $('updates-lookups').firstElementChild.textContent = `Incomplete checks · ${providersWithIssues.join(', ')}`;
  const tracked = state.plugins.filter(plugin => plugin.sources?.some(source => source.tracked)).length;
  $('tracked-count').textContent = state.scannedAt ? `${tracked} of ${state.plugins.length} plugins tracked · Manage sources` : 'Manage sources';
  for (const button of $('release-summary').children) {
    const key = button.dataset.category;
    const count = updates.filter(item => key === 'all' || updateCategory(item) === key).length;
    button.querySelector('strong').textContent = releasesLoaded && state.scannedAt ? number.format(count) : '—';
  }
  const visible = updates.filter(item => (category === 'all' || updateCategory(item) === category)
    && (!provider.value || item.release.provider === provider.value)
    && [item.name, item.filename, item.current, item.release.version, item.latest?.version, item.release.provider]
      .some(value => value?.toLowerCase().includes(query)));
  const rank = item => Object.keys(releaseLabels).indexOf(updateCategory(item));
  const published = item => Date.parse(item.release.published) || 0;
  visible.sort((a, b) => {
    const delta = order === 'status' ? rank(a) - rank(b) : order === 'date' ? published(b) - published(a) : 0;
    return delta || (a.name || a.filename).localeCompare(b.name || b.filename);
  });
  const pending = new Map(visible.map(item => [item.id, pendingAttempt(item)]));
  eligible = visible.filter(item => {
    if (!historyReady || readOnly || !item.canStage || updateCategory(item) !== 'available'
        || item.release.compatibility !== 'compatible') return false;
    const attempt = pending.get(item.id);
    if (attempt) return attempt.status === 'staged' && !attempt.needsReview && attempt.publishedChecksum;
    return item.canDownload && !item.release.artifacts?.length;
  });
  for (const id of selection) if (!eligible.some(item => item.id === id)) selection.delete(id);
  $('stage-bar').hidden = !eligible.length && !stagingBatch;
  updateSelection();
  $('release-count').textContent = releasesLoaded ? `(${visible.length})` : '';
  $('update-rows').replaceChildren(...visible.map(item => releaseRow(item, pending.get(item.id))));
  $('update-table-scroll').hidden = !visible.length;
  $('update-empty').hidden = Boolean(visible.length);
  $('update-empty').textContent = state.scanError ? 'Updates unavailable.'
    : state.offline ? 'Start the updater with online checks enabled to find releases.'
    : !releasesLoaded || (state.scanning && !state.scannedAt) ? 'Checking for plugin releases…'
    : query || provider.value ? 'No matching releases. Try a different search or provider.'
    : !tracked ? 'No tracked plugins. Choose a source for your plugins to check for updates.'
    : ({
        all: 'No candidate releases found for tracked plugins.',
        available: 'No verified updates available. Check Needs review for other releases.',
        review: 'No releases need review.',
        skipped: 'No versions have been skipped.',
      })[category];
}

async function refreshUpdates() {
  const next = await request('/api/updates');
  if (!releasesLoaded || JSON.stringify(next) !== JSON.stringify(updates)) {
    releasesLoaded = true;
    const previousReview = updates.find((item) => item.id === reviewedUpdate);
    updates = next;
    if (page === 'dashboard') renderUpdates();
    if ($('details').open) {
      const plugin = state.plugins.find(item => item.filename === selectedFile);
      if (plugin?.choice?.provider === 'Jenkins') renderDetails(plugin);
    }
    if ($('update-review').open) {
      const currentReview = updates.find((item) => item.id === reviewedUpdate);
      if (!currentReview) {
        $('update-review').close();
        showMessage('updates-feedback', 'This release is no longer in the update list.');
      } else if (JSON.stringify(currentReview) !== JSON.stringify(previousReview)) {
        openUpdateReview(currentReview);
      }
    }
  }
  $('count-newer').textContent = state.scannedAt ? number.format(updates.filter((item) => updateCategory(item) === 'available').length) : '—';
}

async function refresh() {
  if (pendingRequest) return;
  try {
    const next = await loadInventory();
    const serialized = JSON.stringify(next);
    if (serialized !== previousSnapshot || $(scanError).textContent !== (next.scanError || '')) {
      previousSnapshot = serialized;
      state = next;
      render();
    }
    if (page === 'dashboard' && !readOnly && state.canStage) {
      await refreshUpdateHistory(true).catch((error) => {
        showMessage('updates-feedback', error.message);
      });
    } else if (page === 'plugins' || page === 'dashboard' || (page === 'sources' && state.canStage)) {
      try {
        await refreshUpdates();
      } catch (error) {
        showMessage(page === 'dashboard' ? 'updates-feedback' : sourceError, error.message);
      }
    }
  } catch (error) {
    scanButton.disabled = false;
    scanStatus.textContent = 'Dashboard connection unavailable';
    showMessage(scanError, error.message);
  }
}

function metadataField(list, label, value, code = false) {
  if (!value?.length) return;
  const field = element('dd');
  const text = Array.isArray(value) ? value.join(', ') : value;
  field.append(code ? element('code', text) : document.createTextNode(text));
  list.append(element('dt', label), field);
}

function renderSourceListings(plugin) {
  const section = element('section', '', 'source-listings');
  section.append(element('h3', 'Sources and available versions'));
  if (!plugin.sources?.length) {
    section.append(element('p', plugin.choice?.provider === 'Local' ? 'Managed locally' : 'No sources found.', 'source-note'));
    return section;
  }
  const table = element('table', '', 'source-table');
  table.setAttribute('aria-label', 'Sources and available versions');
  const head = table.createTHead().insertRow();
  for (const title of ['Source', 'Available version']) {
    const field = element('th', title);
    field.scope = 'col';
    head.append(field);
  }
  const body = table.createTBody();
  for (const source of plugin.sources) {
    const row = body.insertRow();
    const project = row.insertCell();
    project.sortValue = source.provider;
    const name = element('div', '', 'source-name');
    name.append(link(source.provider, source.url));
    if (source.tracked) name.append(element('span', 'Tracked', 'badge good'));
    else if (!source.match && !source.confirmed) name.append(element('span', 'Suggested', 'badge review'));
    project.append(name, element('small', source.project));
    if (source.jenkinsJar) project.append(element('small', source.jenkinsJar));
    if (source.match) {
      project.append(element('small', `Exact ${source.match.digest || 'SHA-512'} match · ${source.match.version}`));
    } else if (source.evidence) {
      project.append(element('small', source.evidence));
    }
    const available = row.insertCell();
    const empty = state.offline ? 'Offline scan' : plugin.choice?.provider === 'Local' ? 'Managed locally' : 'Release unavailable';
    renderReleaseCheck(available, source, true, empty);
    if (source.lookupIssue) available.append(lookupMessage(source.lookupIssue));
    if (!readOnly && !source.tracked && plugin.key && !plugin.duplicate) {
      const select = element('button', 'Use this source', 'source-select');
      select.type = 'button';
      select.setAttribute('aria-label', `Use ${source.provider} ${source.project}`);
      select.addEventListener('click', () => {
        $('source-kind').value = 'project';
        $('source-url').value = source.url;
        toggleSourceURL();
        $('source-url').focus();
      });
      available.append(select);
    }
  }
  enableColumnSorting(table, 'source-listings');
  section.append(table);
  return section;
}

function renderDetails(plugin) {
  $('detail-name').textContent = plugin.name || plugin.filename;
  $('detail-file').textContent = plugin.name ? plugin.filename : '';
  const details = document.createDocumentFragment();
  if (plugin.description) details.append(element('p', plugin.description));
  for (const issue of plugin.issues || []) details.append(element('p', issue, 'notice error'));
  details.append(renderSourceListings(plugin));
  const fields = element('dl', '', 'metadata');
  const installed = installedVersion(plugin);
  for (const [label, value, code] of [
    ['Installed version', installed], ['Descriptor version', installed !== plugin.version ? plugin.version : ''],
    ['Descriptor', plugin.descriptor], ['Main class', plugin.main, true], ['API version', plugin.apiVersion],
    ['Authors', plugin.authors], ['Contributors', plugin.contributors], ['Website', plugin.website], ['BukkitDev URL', plugin.devUrl],
    ['Required plugins', plugin.required], ['Optional plugins', plugin.optional], ['Loads before', plugin.loadBefore], ['Provides', plugin.provides],
    ['Libraries', plugin.libraries], ['Commands', plugin.commands], ['Permissions', plugin.permissions], ['Maven entries', plugin.maven],
    ['File size', plugin.size ? `${number.format(plugin.size)} bytes` : ''],
    ['Modified', plugin.modified && !plugin.modified.startsWith('0001-') ? date.format(new Date(plugin.modified)) : ''],
    ['SHA-256', plugin.sha256, true], ['SHA-512', plugin.sha512, true],
  ]) metadataField(fields, label, value, code);
  for (const [field, value] of Object.entries(plugin.manifest || {})) metadataField(fields, field, value);
  if (fields.children.length) details.append(element('h3', 'Installed JAR'), fields);
  if (state.canStage && plugin.key && !plugin.duplicate && plugin.filename.endsWith('.jar')) {
    const feedback = element('p', '', 'directory');
    feedback.id = 'manual-stage-feedback';
    feedback.role = 'status';
    feedback.hidden = true;
    const tracked = plugin.sources?.find(source => source.tracked && source.provider === 'Jenkins');
    const offer = tracked?.release?.download && updates.find(item => item.filename === plugin.filename
      && item.release.download === tracked.release.download && item.canDownload && !item.skipped && !pendingAttempt(item));
    details.append(element('h3', 'Queue a replacement JAR'));
    const endpoint = offer ? `/api/updates/${offer.id}/stage` : `/api/plugins/${plugin.key}/stage`;
    const controls = stagingControls(endpoint, Boolean(offer), 'details', feedback.id);
    if (offer) {
      const download = controls.querySelector('button.primary');
      download.id = 'jenkins-download';
      download.dataset.jar = tracked.jenkinsJar || '';
      download.dataset.url = tracked.url;
      download.append(element('small', `${offer.release.version} · ${offer.release.artifact}`));
      download.title = offer.release.artifact;
    }
    details.append(controls, feedback);
  }
  $('detail-body').replaceChildren(details);
  $('source-form').hidden = readOnly || !plugin.key || Boolean(plugin.duplicate);
  syncJenkinsDownload();
}

function toggleSourceURL() {
  const direct = $('source-kind').value === 'download';
  const show = direct || $('source-kind').value === 'project';
  $('source-help').hidden = !show;
  $('source-help').textContent = (direct
    ? 'Use a moving download link to follow releases. A fixed URL checks only that file.'
    : 'Jenkins links follow the latest successful build. For links without a .jar extension, choose Direct JAR download.') +
    ' Use public HTTPS links without tokens. Saved links are visible to dashboard users.';
  $('source-url-label').hidden = !show;
  $('source-url').hidden = !show;
  $('source-url').required = show;
  resetJenkinsPicker();
}

let jenkinsLoad;

function selectedJenkinsJar() {
  if ($('jenkins-fields').hidden) return '';
  return $('jenkins-jar').value === 'custom' ? $('jenkins-path').value.trim() : $('jenkins-jar').value;
}

function syncJenkinsDownload() {
  const button = $('jenkins-download');
  if (!button) return;
  button.hidden = $('jenkins-fields').hidden || button.dataset.jar !== selectedJenkinsJar()
    || $('source-url').value !== button.dataset.url;
}

function toggleJenkinsPath() {
  const custom = !$('jenkins-fields').hidden && $('jenkins-jar').value === 'custom';
  $('jenkins-path').hidden = !custom;
  $('jenkins-path').required = custom;
}

function setJenkinsChoices(paths, selected) {
  const picker = $('jenkins-jar');
  const choices = [...new Set(paths)];
  if (selected && !choices.includes(selected)) choices.unshift(selected);
  picker.replaceChildren(new Option('Automatic matching', ''), ...choices.map(path => new Option(path, path)),
    new Option('Enter filename or path…', 'custom'));
  picker.value = selected;
  toggleJenkinsPath();
  syncJenkinsDownload();
}

function resetJenkinsPicker() {
  jenkinsLoad?.abort();
  $('jenkins-load').disabled = false;
  $('jenkins-status').textContent = '';
  $('jenkins-path').value = '';
  const url = $('source-url').value.trim();
  let path = '';
  try { path = decodeURIComponent(new URL(url).pathname); } catch { /* Wait for a complete URL. */ }
  $('jenkins-fields').hidden = $('source-kind').value !== 'project' || !/\/job\/[^/]+/.test(path);
  toggleJenkinsPath();
  syncJenkinsDownload();
  if ($('jenkins-fields').hidden) return;
  const plugin = state.plugins.find(item => item.filename === selectedFile);
  const source = plugin?.sources?.find(item => item.provider === 'Jenkins' && item.url === url);
  const saved = plugin?.choice?.url === url && plugin.choice.jenkinsJar;
  const pasted = path.match(/\/artifact\/(.+\.jar)$/i)?.[1];
  setJenkinsChoices(source?.jenkinsJars || [], saved || pasted || '');
  $('jenkins-load').hidden = Boolean(state.offline);
  $('jenkins-load').textContent = source?.jenkinsJars?.length ? 'Refresh JARs' : 'Load JARs';
}

$('source-url').addEventListener('input', resetJenkinsPicker);
$('source-form').addEventListener('input', () => {
  $('form-status').textContent = '';
  syncJenkinsDownload();
});
$('jenkins-jar').addEventListener('change', toggleJenkinsPath);
$('jenkins-load').addEventListener('click', async () => {
  const controller = new AbortController();
  jenkinsLoad = controller;
  $('jenkins-load').disabled = true;
  $('jenkins-status').textContent = 'Checking the latest successful build…';
  try {
    const build = await request('/api/source/jenkins', {
      method: 'POST', signal: controller.signal, headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ url: $('source-url').value }),
    });
    if (controller.signal.aborted) return;
    const jars = build.jars || [];
    setJenkinsChoices(jars, selectedJenkinsJar());
    $('jenkins-status').textContent = jars.length
      ? `Build #${build.number} · ${jars.length} ${jars.length === 1 ? 'JAR' : 'JARs'} available`
      : `Build #${build.number} has no plugin JARs.`;
    $('jenkins-load').textContent = 'Refresh JARs';
  } catch (error) {
    if (!controller.signal.aborted) $('jenkins-status').textContent = error.message;
  } finally {
    if (!controller.signal.aborted) $('jenkins-load').disabled = false;
  }
});

function openDetails(plugin) {
  selectedFile = plugin.filename;
  $('source-kind').value = plugin.choice?.provider === 'Local' ? 'local' : plugin.choice?.provider === 'Direct JAR' ? 'download' : plugin.choice ? 'project' : 'auto';
  $('source-url').value = plugin.choice?.url || '';
  $('form-status').textContent = '';
  toggleSourceURL();
  renderDetails(plugin);
  openPane($('details'));
  for (const row of $('rows').children) row.classList.toggle('selected', row.querySelector('button[data-file]')?.dataset.file === selectedFile);
}

$('details').addEventListener('close', () => {
  jenkinsLoad?.abort();
  const rows = $(page === 'dashboard' ? 'update-rows' : page === 'sources' ? 'source-rows' : 'rows');
  const button = Array.from(rows.querySelectorAll('button')).find((item) => item.dataset.file === selectedFile);
  (button || $(page === 'dashboard' ? 'update-filter' : page === 'sources' ? 'source-search' : 'search')).focus();
  selectedFile = undefined;
  $('rows').querySelector('.selected')?.classList.remove('selected');
});

function credentialRow(provider) {
  const form = element('form', '', 'credential-row');
  const heading = element('div', '', 'credential-heading');
  const identity = element('label', provider.name);
  const badge = element('span', '', 'badge');
  const controls = element('div', '', 'credential-controls');
  const input = element('input');
  input.type = 'password';
  input.id = `credential-${provider.id}`;
  input.autocomplete = 'new-password';
  input.spellcheck = false;
  input.required = true;
  input.maxLength = 4096;
  input.placeholder = provider.kind;
  identity.htmlFor = input.id;
  identity.append(element('span', ` ${provider.kind.toLowerCase()}`, 'sr-only'));
  const comparison = element('dl', '', 'credential-comparison');
  comparison.id = `${input.id}-comparison`;
  input.setAttribute('aria-describedby', comparison.id);
  for (const [label, description] of [['Without a credential', provider.withoutCredential], ['With a credential', provider.withCredential]]) {
    const group = element('div');
    group.append(element('dt', label), element('dd', description));
    comparison.append(group);
  }
  const save = element('button', 'Save', 'primary');
  save.type = 'submit';
  save.setAttribute('aria-label', `Save ${provider.name} credential`);
  const remove = element('button', 'Remove');
  remove.type = 'button';
  remove.setAttribute('aria-label', `Remove ${provider.name} credential`);
  const feedback = element('p', '', 'credential-feedback');
  feedback.setAttribute('role', 'status');
  feedback.hidden = true;
  heading.append(identity, badge);
  if (provider.creationUrl) {
    const label = provider.kind === 'API key' ? 'Get API key' : 'Create access token';
    const create = link(label, provider.creationUrl);
    create.classList.add('credential-create');
    create.setAttribute('aria-label', `${label} for ${provider.name}`);
    heading.append(create);
  }
  controls.append(input, save, remove);
  form.append(heading, comparison, controls, feedback);

  function showState(status) {
    const saved = status === 'saved';
    badge.textContent = saved ? 'Saved' : status === 'environment' ? 'Environment variable' : 'Not configured';
    badge.classList.toggle('good', saved);
    save.textContent = saved ? 'Replace' : 'Save';
    save.setAttribute('aria-label', `${save.textContent} ${provider.name} credential`);
    remove.hidden = !saved;
  }

  async function update(method) {
    input.disabled = save.disabled = remove.disabled = true;
    feedback.hidden = false;
    feedback.classList.remove('failed');
    feedback.textContent = method === 'PUT' ? 'Saving…' : 'Removing…';
    const options = { method };
    if (method === 'PUT') {
      options.headers = { 'Content-Type': 'application/json' };
      options.body = JSON.stringify({ secret: input.value });
    }
    try {
      const result = await request(`/api/credentials/${encodeURIComponent(provider.id)}`, options);
      const { state: status } = result.providers.find((item) => item.id === provider.id);
      input.value = '';
      showState(status);
      provider.state = status;
      renderRepositories();
      feedback.textContent = method === 'PUT' ? 'Saved.' : status === 'environment'
        ? `Using ${provider.environment}.` : 'Removed.';
    } catch (error) {
      feedback.classList.add('failed');
      feedback.textContent = error.message;
    } finally {
      input.disabled = save.disabled = remove.disabled = false;
      if (method === 'DELETE' && remove.hidden && input.isConnected) input.focus();
    }
  }

  form.addEventListener('submit', (event) => {
    event.preventDefault();
    if (!save.disabled) update('PUT');
  });
  remove.addEventListener('click', () => update('DELETE'));
  showState(provider.state);
  return form;
}

const narrowNavigation = matchMedia('(max-width: 720px)');
const sidebar = $('sidebar');
const menuButton = $('open-navigation');

function setNavigationOpen(open, restoreFocus = true) {
  document.body.classList.toggle('sidebar-open', open);
  menuButton.setAttribute('aria-expanded', open);
  $('sidebar-backdrop').hidden = !open;
  $('mobile-bar').inert = open;
  for (const main of document.querySelectorAll('main')) main.inert = open;
  if (open) {
    sidebar.setAttribute('role', 'dialog');
    sidebar.setAttribute('aria-modal', 'true');
    $(`nav-${page}`).focus();
  } else {
    sidebar.removeAttribute('role');
    sidebar.removeAttribute('aria-modal');
    if (restoreFocus) (narrowNavigation.matches ? menuButton : $(`nav-${page}`)).focus();
  }
}

menuButton.addEventListener('click', () => setNavigationOpen(true));
$('close-navigation').addEventListener('click', () => setNavigationOpen(false));
$('sidebar-backdrop').addEventListener('click', () => setNavigationOpen(false));
narrowNavigation.addEventListener('change', () => {
  if (document.body.classList.contains('sidebar-open')) setNavigationOpen(false);
});
sidebar.addEventListener('keydown', (event) => {
  if (!document.body.classList.contains('sidebar-open')) return;
  const first = $('close-navigation');
  const last = Array.from(sidebar.querySelectorAll('a, button, select, input:checked')).filter(el => el.getClientRects().length).at(-1);
  if (event.key === 'Escape') {
    event.preventDefault();
    setNavigationOpen(false);
  } else if (event.key === 'Tab' && event.shiftKey && document.activeElement === first) {
    event.preventDefault();
    last.focus();
  } else if (event.key === 'Tab' && !event.shiftKey && document.activeElement === last) {
    event.preventDefault();
    first.focus();
  }
});

function selectableRow(row, button, selected) {
  row.classList.add('selectable');
  row.classList.toggle('selected', selected);
  row.addEventListener('click', event => {
    if (!event.target.closest('a,button,input,select') && !window.getSelection().toString()) button.click();
  });
}

function openPane(dialog) {
  if (!dialog.open) {
    if (matchMedia('(max-width: 1100px)').matches) dialog.showModal();
    else dialog.show();
  }
  dialog.scrollTop = 0;
  dialog.querySelector('.close').focus({ preventScroll: true });
}

document.addEventListener('keydown', event => {
  if (event.key !== 'Escape' || document.querySelector('dialog:modal')) return;
  document.querySelector('dialog[open]')?.close();
});

let repositories = [];
let selectedRepository;
function renderRepositories() {
  const query = $('repo-search').value.trim().toLowerCase();
  const shown = repositories.filter(repo => [repo.name, ...repo.plugins].some(name => name.toLowerCase().includes(query)));
  $('repo-count').textContent = '(' + shown.length + ')';
  $('repo-empty').hidden = !!shown.length;
  $('repo-rows').replaceChildren(...shown.map(repo => {
    const row = element('tr');
    const name = element('button', repo.name, 'repo-name');
    name.dataset.provider = repo.id;
    name.addEventListener('click', () => openRepository(repo));
    selectableRow(row, name, selectedRepository === repo);
    const title = row.insertCell();
    title.sortValue = repo.name;
    title.append(name);
    if (repo.endpoint) title.append(element('small', repo.endpoint));
    const access = { environment: 'Environment', saved: 'Saved credential' }[repo.state] || (repo.kind ? 'No credential' : 'Public');
    row.insertCell().append(element('span', access, 'badge' + (repo.state === 'saved' || repo.state === 'environment' ? ' good' : '')));
    row.insertCell().textContent = repo.plugins.length;
    const status = repo.issues.length > 1 ? `${repo.issues.length} lookup issues` : repo.issues[0]?.reason;
    row.insertCell().append(element('span', status || (repo.plugins.length ? 'Tracked' : '—'), status ? 'badge review' : ''));
    return row;
  }));
}

function openRepository(repo) {
  selectedRepository = repo;
  $('credential-heading').textContent = repo.name;
  const info = $('repo-info');
  info.replaceChildren();
  if (repo.endpoint) info.append(element('h3', repo.kind ? 'API endpoint' : 'Website'), element('p', repo.endpoint, 'directory'));
  info.append(element('h3', 'Tracked plugins'));
  const list = element('ul');
  for (const name of repo.plugins) list.append(element('li', name));
  info.append(repo.plugins.length ? list : element('p', 'No plugins track this provider.', 'directory'));
  for (const issue of repo.issues) info.append(lookupMessage({...issue, credential: null}));
  $('credential-list').replaceChildren(repo.kind ? credentialRow(repo) : element('p', 'This provider does not require a saved credential.'));
  renderRepositories();
  openPane($('credential-settings'));
}

async function setupRepositories() {
  $('repo-search').addEventListener('input', renderRepositories);
  $('credential-settings').addEventListener('close', () => {
    const id = selectedRepository?.id;
    selectedRepository = undefined;
    $('credential-list').replaceChildren();
    renderRepositories();
    (Array.from($('repo-rows').querySelectorAll('button')).find(button => button.dataset.provider === id) || $('repo-search')).focus();
  });
  setInterval(refreshLookupCountdowns, 1000);
  let initial = true;
  showMessage('credential-loading', 'Loading repositories…');
  livePage.watch('inventory credentials', async () => {
    try {
      const [inventory, { providers }] = await Promise.all([loadInventory(), request('/api/credentials')]);
      const byID = new Map(providers.map(provider => [provider.id, {...provider, plugins: []}]));
      const key = name => name.toLowerCase().replace(/^gitlab\.com$/, 'gitlab');
      for (const plugin of inventory.plugins || []) {
        for (const source of plugin.sources || []) {
          if (!source.provider || source.provider === 'Local') continue;
          const id = key(source.provider);
          if (!byID.has(id)) byID.set(id, { id, name: source.provider, plugins: [] });
          const repo = byID.get(id);
          if (!repo.endpoint && source.url?.startsWith('https://')) {
            try { repo.endpoint = new URL(source.url).origin; } catch { /* No usable provider URL. */ }
          }
          if (source.tracked) repo.plugins.push(plugin.name || plugin.filename);
        }
      }
      repositories = [...byID.values()].sort((a,b) => a.name.localeCompare(b.name));
      for (const repo of repositories) repo.issues = (inventory.lookupIssues || []).filter(issue => key(issue.provider) === repo.id);
      showMessage('credential-loading', '');
      renderRepositories();
      const selected = byID.get(new URLSearchParams(location.search).get('provider'));
      if (initial && selected) openRepository(selected);
      initial = false;
    } catch (error) {
      showMessage('credential-loading', error.message);
    }
  });
}

$('search').addEventListener('input', renderTable);
$('filter').addEventListener('change', renderTable);
for (const button of $('release-summary').children) {
  button.addEventListener('click', () => {
    $('release-fold').open = true;
    for (const item of $('release-summary').children) item.setAttribute('aria-pressed', String(item === button));
    renderUpdates();
  });
}
$('update-filter').addEventListener('input', renderUpdates);
$('update-provider').addEventListener('change', renderUpdates);
$('update-order').addEventListener('change', renderUpdates);
$('source-filter').addEventListener('change', renderSources);
$('source-search').addEventListener('input', renderSources);
$('source-kind').addEventListener('change', toggleSourceURL);
scanButton.addEventListener('click', async () => {
  pendingRequest = true;
  scanButton.disabled = true;
  scanStatus.textContent = 'Checking plugins…';
  try {
    await request('/api/scan', { method: 'POST' });
    previousSnapshot = '';
  } catch (error) {
    showMessage(scanError, error.message);
    scanButton.disabled = false;
    setTimeout(refresh, 15000);
    return;
  } finally {
    pendingRequest = false;
  }
  await refresh();
});

$('source-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const plugin = state.plugins.find((item) => item.filename === selectedFile);
  if (!plugin?.key) return;
  $('save-source').disabled = true;
  $('form-status').textContent = 'Saving…';
  const input = { key: plugin.key, kind: $('source-kind').value, url: $('source-url').value, jenkinsJar: selectedJenkinsJar() };
  try {
    const { source } = await request('/api/source', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(input),
    });
    if (selectedFile === plugin.filename && $('source-url').value === input.url &&
        $('source-kind').value === input.kind && selectedJenkinsJar() === input.jenkinsJar) {
      if (source?.provider === 'Jenkins') $('source-url').value = source.url;
      $('form-status').textContent = 'Source saved.';
      syncJenkinsDownload();
    }
    await refresh();
  } catch (error) {
    if (selectedFile === plugin.filename) $('form-status').textContent = error.message;
  } finally {
    $('save-source').disabled = false;
  }
});

let lastConsoleOutput;
let liveConsoleText;
function displayConsole(text) {
  const output = $('console-output');
  const scrollTop = output.scrollTop;
  output.hidden = false;
  $('console-status').textContent = 'Following the Paper log';
  if (lastConsoleOutput === text) return;
  output.replaceChildren(renderConsoleOutput(text));
  lastConsoleOutput = text;
  output.scrollTop = $('console-follow').checked ? output.scrollHeight : scrollTop;
}
let consoleLoading = false;

function setupServerControls() {
  const banner = $('server-banner');
  const dialog = $('server-confirm');
  const interval = $('restart-interval');
  const reason = $('restart-reason');
  const labels = { running: 'Paper running', stopped: 'Paper stopped', starting: 'Starting Paper…', stopping: 'Stopping Paper…', unknown: 'Paper status unknown' };
  let current;
  let timer;
  let revision = 0;
  let message = '';
  let action;
  let installing = false;
  const bridgeDialog = $('bridge-dialog');
  const bridgeButton = $('bridge-install');
  const bridgeConfirm = $('bridge-confirm');
  banner.hidden = false;

  function render(status, busy = false) {
    current = status;
    bridgeButton.hidden = !status.updateBridge && !status.bridgeUnavailable;
    bridgeButton.textContent = status.updateBridge ? 'Update bridge' : 'Install bridge';
    bridgeButton.disabled = busy || installing;
    $('server-state').textContent = labels[status.state] || labels.unknown;
    $('server-state').dataset.state = status.state;
    $('server-start').disabled = busy || !status.canStart;
    $('server-stop').disabled = busy || status.state !== 'running';
    $('server-restart').disabled = busy || !status.canRestart;
    const hint = status.state === 'stopped' && !status.canStart ? 'Set PAPER_START_SCRIPT on the host bridge to enable Start.' : '';
    $('server-feedback').textContent = status.message || message || hint;
    if (dialog.open) $('server-accept').disabled = $('server-' + action).disabled;
  }

  async function update(payload) {
    if (installing) return;
    const version = ++revision;
    clearTimeout(timer);
    if (payload) {
      message = '';
      render(current, true);
    }
    try {
      const status = await request('/api/console/server', payload && {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload),
      });
      if (version !== revision) return;
      if (payload) message = status.message || '';
      if (current && current.state !== status.state && !payload) message = '';
      render(status);
    } catch (error) {
      if (version !== revision) return;
      if (payload) message = error.message;
      render({ state: 'unknown', message: error.message, bridgeUnavailable: !payload });
    } finally {
      if (version === revision) timer = setTimeout(update, 3000);
    }
  }

  async function inspectInstaller() {
    bridgeConfirm.disabled = true;
    $('bridge-setup').hidden = true;
    $('bridge-description').textContent = 'Checking the host installer…';
    try {
      const { ready, version } = await request('/api/console/bridge-setup');
      $('bridge-setup').hidden = ready;
      $('bridge-description').textContent = ready
        ? `Install ${version} from GitHub Releases and restart the bridge? The terminal will briefly disconnect. Paper will keep running.`
        : 'The host needs one-time setup to manage the bridge from Docker.';
      bridgeConfirm.textContent = ready ? $('bridge-title').textContent : 'Check again';
      bridgeConfirm.disabled = false;
    } catch (error) {
      $('bridge-description').textContent = error.message;
    }
  }

  bridgeButton.addEventListener('click', () => {
    $('bridge-title').textContent = bridgeButton.textContent;
    bridgeDialog.showModal();
    inspectInstaller();
  });
  $('bridge-close').addEventListener('click', () => bridgeDialog.close());
  bridgeConfirm.addEventListener('click', async () => {
    if (!$('bridge-setup').hidden) return inspectInstaller();
    installing = true;
    ++revision;
    clearTimeout(timer);
    render(current, true);
    bridgeConfirm.disabled = true;
    $('bridge-description').textContent = 'Installing and verifying the bridge…';
    try {
      const { version } = await request('/api/console/bridge-install', {
        method: 'POST', headers: { 'X-PaperMCDash-Action': 'install-bridge' },
      });
      bridgeDialog.close();
      current = null;
      message = `Bridge ${version} installed.`;
    } catch (error) {
      $('bridge-description').textContent = error.message;
      bridgeConfirm.disabled = false;
    } finally {
      installing = false;
      update();
    }
  });

  function preview() {
    $('restart-preview').textContent = ('uar now ' + interval.value + ' ' + reason.value.trim()).trim();
  }

  function confirmAction(next) {
    action = next;
    const restart = action === 'restart';
    $('server-confirm-title').textContent = restart ? 'Restart with UltimateAutoRestart' : 'Stop Paper?';
    $('server-action-info').textContent = restart
      ? 'This replaces any unfinished command in the shared tmux prompt. UltimateAutoRestart handles the countdown.'
      : 'Paper will shut down and disconnect all players.';
    $('restart-fields').hidden = !restart;
    interval.disabled = !restart;
    interval.value = current.interval;
    reason.value = current.reason;
    preview();
    $('server-accept').textContent = restart ? 'Request restart' : 'Stop server';
    $('server-accept').disabled = false;
    dialog.showModal();
    if (restart) interval.select();
  }

  $('server-start').addEventListener('click', () => update({ action: 'start' }));
  $('server-stop').addEventListener('click', () => confirmAction('stop'));
  $('server-restart').addEventListener('click', () => confirmAction('restart'));
  $('server-cancel').addEventListener('click', () => dialog.close());
  $('restart-fields').addEventListener('input', preview);
  $('server-action-form').addEventListener('submit', event => {
    event.preventDefault();
    if ($('server-accept').disabled) return;
    dialog.close();
    update(action === 'restart' ? { action, interval: interval.value, reason: reason.value.trim() } : { action });
  });
  update();
}

async function refreshConsole() {
  if (consoleLoading) return;
  consoleLoading = true;
  try {
    const result = await request('/api/console');
    if (result.terminalEnabled && $('native-terminal').hidden) {
      setupServerControls();
      $('native-terminal').hidden = false;
      $('show-console-tools').hidden = !result.logConfigured && !result.commandsEnabled;
      $('show-console-tools').textContent = [result.logConfigured && 'Server log', result.commandsEnabled && 'RCON'].filter(Boolean).join(' & ');
      import('/terminal.js').then(module => module.startTerminal()).catch(() => {
        $('terminal-status').textContent = 'Could not load the terminal. Refresh the page to retry.';
        $('terminal-toggle').hidden = true;
      });
    }
    if (result.terminalEnabled && $('show-console-tools').getAttribute('aria-expanded') === 'false') {
      $('console-log').hidden = true;
      $('console-controls').hidden = true;
      return;
    }
    $('console-log').hidden = result.terminalEnabled && !result.logConfigured;
    const output = $('console-output');
    const status = result.logConfigured
      ? result.notice || 'Following the Paper log'
      : 'Set -console-log or PPU_CONSOLE_LOG to display the Paper log.';
    if ($('console-status').textContent !== status) $('console-status').textContent = status;
    $('follow-console').hidden = !result.logConfigured;
    $('console-controls').hidden = !result.commandsEnabled;
    if (result.terminalEnabled) {
      $('command-heading').textContent = 'RCON commands';
      if (!result.logConfigured) return;
    }
    output.hidden = !result.logConfigured || !!result.notice;
    if (result.logConfigured && (!result.notice || liveConsoleText !== undefined)) {
      displayConsole(liveConsoleText ?? result.output);
    }
  } catch (error) {
    $('console-status').textContent = error.message;
    $('console-output').hidden = true;
    $('follow-console').hidden = true;
    $('console-controls').hidden = true;
  } finally {
    consoleLoading = false;
  }
}

$('show-console-tools').addEventListener('click', event => {
  const button = event.currentTarget;
  const expand = button.getAttribute('aria-expanded') === 'false';
  button.setAttribute('aria-expanded', String(expand));
  if (expand) refreshConsole();
  else {
    $('console-log').hidden = true;
    $('console-controls').hidden = true;
  }
});

$('console-follow').addEventListener('change', () => {
  const output = $('console-output');
  if ($('console-follow').checked) output.scrollTop = output.scrollHeight;
});

$('console-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const input = $('console-command');
  const button = $('send-command');
  const command = input.value.trim();
  if (!command || button.disabled) return;
  button.disabled = true;
  input.readOnly = true;
  $('command-status').textContent = 'Sending command…';
  try {
    const { output } = await request('/api/console/command', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ command }),
    });
    const replies = $('command-replies');
    replies.hidden = false;
    const reply = element('pre', `> ${command}\n`);
    reply.append(renderConsoleOutput(output || '(No response text)'));
    replies.append(reply);
    if (replies.childElementCount > 20) replies.firstElementChild.remove();
    replies.scrollTop = replies.scrollHeight;
    input.value = '';
    $('command-status').textContent = '';
  } catch (error) {
    $('command-status').textContent = error.message;
  } finally {
    input.readOnly = false;
    button.disabled = false;
  }
});

function setupEmail(form, settings, endpoint) {
  const recipient = form.elements.to;
  const feedback = form.querySelector('[role=status]');
  const badge = form.querySelector('.badge');
  const test = form.querySelector('button');
  const boxes = [...form.querySelectorAll('[name=events]')];
  recipient.value = settings.config.to || '';
  if (form.elements.playerFilter) form.elements.playerFilter.value = settings.config.playerFilter || '';
  for (const box of boxes) box.checked = settings.config.events?.includes(box.value) || false;
  function status(saved, active) {
    badge.textContent = !saved ? 'Not configured' : active ? 'Active' : 'Paused';
    badge.classList.toggle('good', saved && active);
  }
  status(settings.saved, settings.config.events?.length > 0);
  if (settings.result) feedback.textContent = settings.result;
  let pending = Promise.resolve();
  function update(testing, clearing = false) {
    const to = recipient.value.trim();
    if (!to && !clearing && !testing) {
      feedback.textContent = 'Enter a recipient address to save these choices.';
      return;
    }
    if ((to || testing) && !recipient.reportValidity()) return;
    const events = boxes.filter(box => box.checked).map(box => box.value);
    const config = { channel: 'smtp', to, events, playerFilter: form.elements.playerFilter?.value || '' };
    if (testing) test.disabled = true;
    // Serialize saves so a slow response cannot undo a later toggle.
    pending = pending.then(async () => {
      feedback.textContent = testing ? 'Sending test…' : 'Saving…';
      try {
        await request(endpoint + (testing ? '/test' : ''), {
          method: testing ? 'POST' : to ? 'PUT' : 'DELETE',
          headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(config),
        });
        if (!testing) {
          status(Boolean(to), events.length > 0);
        }
        feedback.textContent = testing ? 'Test sent.' : to ? 'Changes saved.' : 'Recipient removed.';
      } catch (error) {
        feedback.textContent = (testing ? '' : 'Changes not saved. ') + error.message;
      } finally {
        if (testing) test.disabled = false;
      }
    });
  }
  form.addEventListener('change', event => update(false, event.target === recipient));
  form.addEventListener('submit', event => {
    event.preventDefault();
    update(true);
  });
}

function setupDiscordLink(form, connected, resetDM) {
  const panel = $('discord-link');
  const endpoint = '/api/discord/link';
  const recipient = form.elements.to;
  const content = element('div');
  const feedback = element('small');
  feedback.setAttribute('role', 'status');
  panel.append(element('small', connected ? 'Gateway connected' : 'Gateway disconnected'), content, feedback);
  panel.hidden = false;
  let code = '', timer, generation = 0, changing = false;

  async function refresh(action, id) {
    if (!action && changing) return;
    changing = !!action;
    const current = ++generation;
    clearTimeout(timer);
    if (action) {
      feedback.textContent = 'Updating…';
      for (const b of content.querySelectorAll('button')) b.disabled = true;
    }
    try {
      const state = await request(endpoint, action ? {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ action, id }),
      } : undefined);
      if (current !== generation) return;
      if (action === 'unlink') resetDM();
      if (state.code) code = state.code;
      if (!state.expires || state.candidate) code = '';
      feedback.textContent = '';
      const key = JSON.stringify([state.linked, state.candidate, state.expires, state.access]);
      if (content.dataset.state !== key || action) {
        content.dataset.state = key;
        renderLink(state);
      }
      if (state.expires) timer = setTimeout(() => refresh(), Math.max(1000, Date.parse(state.expires)-Date.now()+500));
    } catch (err) {
      if (current !== generation) return;
      feedback.textContent = err.message;
      for (const b of content.querySelectorAll('button')) b.disabled = false;
      if (!action) timer = setTimeout(() => refresh(), 10000);
    } finally { if (current === generation) changing = false; }
  }

  function renderLink({ linked, candidate, expires, access }) {
    const actions = element('div', '', 'form-actions');
    function control(label, click, primary = false) {
      const b = element('button', label, primary ? 'primary' : '');
      b.type = 'button';
      b.addEventListener('click', click);
      actions.append(b);
    }
    content.replaceChildren();
    recipient.readOnly = !!linked;
    recipient.dataset.linked = linked?.id || '';
    recipient.closest('.notify-fields').hidden = !!linked;
    if (linked) {
      recipient.value = linked.id;
      content.append(element('strong', '@' + linked.name + ' · ' + access),
        element('small', 'Linked · ' + linked.id + ' · Try /status in Discord. Save event choices separately.'));
      control('Unlink Discord', () => {
        if (confirm('Revoke Discord command access and remove this DM subscription and its pending messages?')) refresh('unlink', linked.id);
      });
    } else if (candidate) {
      content.append(element('strong', 'Confirm @' + candidate.name + ' · ' + candidate.id),
        element('small', 'Only confirm your own account. This grants Discord commands up to your dashboard role.'));
      control('Confirm link', () => refresh('confirm', candidate.id), true);
      control('Cancel', () => refresh('cancel'));
    } else if (expires) {
      content.append(element('small', 'Run /link in your Discord server and paste this private code. Return here to confirm.'));
      if (code) {
        content.append(element('code', code));
        control('Copy code', async () => {
          try { await navigator.clipboard.writeText(code); feedback.textContent = 'Copied.'; }
          catch { feedback.textContent = 'Select the code and copy it manually.'; }
        }, true);
      } else control('Generate new code', () => refresh('start'));
      control('Cancel', () => refresh('cancel'));
    } else {
      content.append(element('small', 'Eligible Discord recipients can acknowledge DMs without linking. Link your account for commands and other alert actions.'));
      control('Link Discord account', () => refresh('start'), true);
    }
    if (expires) content.append(element('small', 'Expires at ' + new Date(expires).toLocaleTimeString()));
    content.append(actions);
  }
  livePage.watch('link', () => refresh(), 3000);
}

function databaseAdvice(rows) {
  const panel = $('db-advice');
  panel.replaceChildren();
  function add(title, text) {
    const item = element('div');
    item.append(element('strong', title), text);
    panel.append(item);
  }
  const latest = rows.at(-1);
  if (!latest || Date.now() - latest.time > 45000) {
    add('Waiting for current samples', 'No recent check is available. Check the dashboard logs if this continues.');
  }
  const good = rows.filter(r => r.Limit);
  const windows = good.filter(r => r.Window);
  const sum = key => windows.reduce((a, r) => a + r[key], 0);
  if (latest && !latest.Limit) add(latest.State, latest.Issues?.join(' ') || 'Check database connectivity.');
  const failed = sum('Failed');
  if (failed) add(failed + ' failed connections', 'Check client credentials, permitted hosts and reconnect loops in the database log.');
  const busy = good.filter(r => r.Connections >= r.Limit * 0.9);
  if (busy.length >= 3) add('Connection pressure in ' + busy.length + ' checks', 'Compare the combined plugin pool sizes with max_connections. Check idle connections and available memory before raising the limit.');
  const slow = sum('Slow');
  if (slow) add(slow + ' slow queries', 'Review the slow query log for repeated statements. Inspect their execution plans and indexes before changing server settings.');
  const deadlocks = sum('Deadlocks'), waits = sum('Waits');
  if (deadlocks || waits >= 10) add(deadlocks + ' deadlocks · ' + waits + ' row lock waits', 'Inspect the InnoDB transaction report. Check for long transactions and inconsistent table access order.');
  const high = good.filter(r => r.Latency >= 200);
  if (high.length >= 3) add('Slow response in ' + high.length + ' checks', 'Compare latency peaks with running threads and slow queries. Check network latency and storage load if query activity stays low.');
  const reads = sum('Reads'), requests = sum('Requests');
  if (requests >= 10000 && reads / requests >= 0.01 && windows.filter(r => r.HasReads && r.Reads > 0).length >= 3) {
    add((100 * reads / requests).toFixed(2) + '% physical reads per logical read', 'Check disk latency after the cache has warmed up. If reads stay high and the host has spare memory, review innodb_buffer_pool_size.');
  }
  if (!panel.childElementCount) {
    if (windows.length < 3) add('Collecting a baseline', 'Recommendations begin as activity is recorded. Rate metrics need two successful checks.');
    else add('No tuning issue detected in this range', 'High buffer pool occupancy alone is normal. These checks use instance metrics and cannot assess individual tables.');
  }
}

let databaseRange, analysisRange;
function databaseChart(title, description, value, unit = '', minimum = 0, mode = 'instance') {
  const analysis = mode === 'analysis', schema = mode === 'schema';
  const section = element('section', '', 'inventory');
  const canvas = element('canvas');
  canvas.tabIndex = 0;
  canvas.setAttribute('aria-label', title + '. Use left and right arrows to inspect samples. Drag to zoom.');
  canvas.title = 'Drag to zoom · Double-click to return to live';
  const output = element('output');
  const range = $(analysis ? 'analysis-range' : 'db-range');
  const view = analysis ? analysisRange : databaseRange;
  const heading = element('h2');
  section.append(heading, element('p', description), canvas, output);
  $(analysis ? 'analysis-charts' : schema ? 'schema-charts' : 'db-charts').append(section);
  let points = [], start, end, selected = -1, offset = 0, received, extent, reveal;
  let peak, target, caption, lastLabel;
  const gap = analysis ? 1200000 : schema ? 90000 : 25000;
  view.bind(canvas, () => end + offset, analysis ? 3600000 : schema ? 180000 : 60000, 46, 6);
  const clock = new Intl.DateTimeFormat(undefined, analysis ? {month:'short',day:'numeric'} : {hour:'2-digit', minute:'2-digit', hourCycle:'h23'});
  const format = n => n == null ? 'Unavailable' : n.toLocaleString(undefined, {maximumFractionDigits:schema ? 4 : 2}) + unit;
  function draw() {
    const width = canvas.clientWidth, height = canvas.clientHeight;
    if (!width || start == null) return;
    const scale = window.devicePixelRatio || 1;
    if (canvas.width !== Math.round(width * scale)) canvas.width = Math.round(width * scale);
    if (canvas.height !== Math.round(height * scale)) canvas.height = Math.round(height * scale);
    const ctx = canvas.getContext('2d');
    ctx.setTransform(scale, 0, 0, scale, 0, 0);
    ctx.clearRect(0, 0, width, height);
    ctx.textAlign = 'left';
    ctx.fillStyle = getComputedStyle(section.querySelector('p')).color;
    ctx.font = '11px system-ui';
    const max = extent();
    const elapsed = performance.now() - received;
    // Advance the time axis between checks, leaving the unsampled portion blank.
    const limit = schema || analysis ? 75000 : 20000;
    offset = reducedMotion.matches || view.fixed ? 0 : Math.min(elapsed, limit);
    const x = t => 46 + (width - 52) * (t - start - offset) / (end - start);
    const y = v => 12 + (height - 40) * (1 - v / max);
    ctx.strokeStyle = getComputedStyle(section).borderTopColor;
    ctx.lineWidth = 1;
    for (const v of [0,max / 2,max]) {
      ctx.beginPath(); ctx.moveTo(46,y(v)); ctx.lineTo(width-6,y(v)); ctx.stroke();
      ctx.fillText(String(+v.toPrecision(4)),0,y(v)+4,42);
    }
    for (const [fraction, align] of [[0,'left'],[0.5,'center'],[1,'right']]) {
      ctx.textAlign = align;
      const t = start + offset + fraction * (end - start);
      ctx.fillText(clock.format(t), x(t), height-6);
    }
    ctx.save();
    ctx.beginPath();
    ctx.rect(45, 10, width - 50, height - 36);
    ctx.clip();
    ctx.beginPath();
    ctx.strokeStyle = getComputedStyle(canvas).color;
    ctx.lineWidth = 2;
    const progress = reveal && !reducedMotion.matches && selected < 0 ? Math.min(1, elapsed / 480) : 1;
    let prev;
    for (const p of points) {
      if (p.v == null) { prev = undefined; continue; }
      if (prev && p.t - prev.t < gap) {
        const u = p === points.at(-1) ? progress : 1;
        ctx.lineTo(x(prev.t + (p.t-prev.t)*u), y(prev.v + (p.v-prev.v)*u));
      }
      else { ctx.moveTo(x(p.t),y(p.v)); ctx.lineTo(x(p.t)+1,y(p.v)); }
      prev = p;
    }
    ctx.stroke();
    const point = points[selected];
    if (point) {
      ctx.fillStyle = ctx.strokeStyle;
      ctx.fillRect(x(point.t),10,1,height-36);
      if (point.v != null) {ctx.beginPath();ctx.arc(x(point.t),y(point.v),4,0,2*Math.PI);ctx.fill();}
    }
    ctx.restore();
    const label = point ? new Date(point.t).toLocaleString() + ' · ' + format(point.v) : caption;
    if (label !== lastLabel) output.textContent = lastLabel = label;
    if (progress < 1 || max !== target) return true;
    // At the day/week ranges even one pixel can take several minutes.
    if (!view.fixed && points.length && elapsed < limit) return Math.min(1000, (end-start) / (32 * Math.max(1,width-52)));
  }
  canvas.onpointermove = e => {
    if (!points.length) return;
    const time = start + offset + (e.offsetX - 46) / (canvas.clientWidth - 52) * (end - start);
    const i = points.findIndex(p => p.t >= time);
    const nearest = i < 0 ? points.length-1 : i && time-points[i-1].t < points[i].t-time ? i-1 : i;
    const next = Math.abs(points[nearest].t-time) < Math.max(15000,(end-start)*0.015) ? nearest : -1;
    if (selected !== next) { selected = next; draw(); }
  };
  canvas.onkeydown = e => {
    if (!points.length || !['ArrowLeft','ArrowRight'].includes(e.key)) return;
    e.preventDefault();
    selected = selected < 0 ? points.length-1 : Math.max(0,Math.min(points.length-1,selected+(e.key==='ArrowLeft'?-1:1)));
    draw();
  };
  canvas.onpointerleave = canvas.onblur = () => {selected=-1; draw();};
  new ResizeObserver(() => chartFrames(canvas, draw)).observe(canvas);
  document.addEventListener('appearancechange', draw);
  return (rows, from, to) => {
    const label = view.fixed ? new Date(from).toLocaleString() + ' – ' + new Date(to).toLocaleString() : range.selectedOptions[0].textContent;
    heading.textContent = title + ' · ' + label;
    const sameRange = end-start === to-from && to >= end;
    const inspected = points[selected]?.t;
    const last = points.at(-1)?.t;
    start=from; end=to;
    received = performance.now();
    points=rows.map(r => ({t:r.time,v:analysis || schema || r.Limit ? value(r) : null}));
    selected = sameRange ? points.findIndex(p => p.t === inspected) : -1;
    reveal = sameRange && last != null && points.at(-2)?.t === last;
    const data = points.filter(p => p.v != null);
    peak = data.reduce((n,p) => Math.max(n,p.v),0);
    target = (schema || analysis) && !minimum && peak > 0 && peak < 1 ? peak : Math.max(1,minimum,Math.ceil(peak));
    extent = plotScale(sameRange ? extent : null, target);
    caption = data.length ? 'Latest ' + format(points.at(-1).v) + ' · Peak ' + format(peak) : 'No readings in this range';
    chartFrames(canvas, draw);
  };
}

const mariaLabels = {
  VERSION: 'MariaDB version',
  INNODB_ADAPTIVE_HASH_INDEX: 'Adaptive hash index',
  INNODB_BUFFER_POOL_SIZE: 'Buffer pool (MiB)',
  INNODB_FLUSH_LOG_AT_TRX_COMMIT: 'Flush at commit',
  MAX_CONNECTIONS: 'Connection limit',
  TABLE_OPEN_CACHE: 'Open table cache',
  LONG_QUERY_TIME: 'Slow threshold (s)',
  PERFORMANCE_SCHEMA: 'Performance Schema',
};
function analysisValue(key, v) {
  if (v == null) return 'Unavailable';
  return key === 'INNODB_BUFFER_POOL_SIZE' ? String(Number(v)/1048576) : v;
}
function analysisMetrics(row) {
  const t = row.Totals, hash = t.INNODB_ADAPTIVE_HASH_HASH_SEARCHES;
  const lookups = hash + t.INNODB_ADAPTIVE_HASH_NON_HASH_SEARCHES;
  const requests = t.INNODB_BUFFER_POOL_READ_REQUESTS;
  return {...row, time: row.Time,
    qps: row.Seconds ? t.QUESTIONS/row.Seconds : null,
    sql: t.Statements ? t.Timer/t.Statements/1e9 : null,
    players: row.PlayerSamples ? row.Players/row.PlayerSamples : null,
    hash: lookups ? 100*hash/lookups : null,
    hashCount: hash ?? null,
    otherCount: t.INNODB_ADAPTIVE_HASH_NON_HASH_SEARCHES ?? null,
    hit: requests && t.INNODB_BUFFER_POOL_READS <= requests ? 100*(1-t.INNODB_BUFFER_POOL_READS/requests) : null,
    slow: t.QUESTIONS ? 1000*t.SLOW_QUERIES/t.QUESTIONS : null,
  };
}

function analysisPairs(rows, changes, index) {
  const change = changes[index], windowMs = 48*3600000;
  const start = Math.max(change.time-windowMs, changes[index-1]?.time || 0);
  const end = Math.min(change.time+windowMs, changes[index+1]?.time || Infinity);
  const usable = rows.filter(r => r.Time >= start && r.Time < end && r.Seconds >= 600 &&
    r.sql != null && r.Totals.TimedSeconds >= 600 && r.PlayerSamples >= 10 && r.qps > 0);
  const before = usable.filter(r => r.Time < change.time);
  const pairs = [];
  for (const after of usable.filter(r => r.Time >= change.time)) {
    let best = -1, distance = Infinity;
    before.forEach((b,i) => {
      const load = Math.abs(after.qps/b.qps-1), players = Math.abs(b.players-after.players);
      if (load <= 0.2 && players <= 1 && load + players < distance) {
        distance = load + players;
        best = i;
      }
    });
    if (best >= 0) pairs.push([before.splice(best,1)[0],after]);
  }
  return pairs;
}

function analysisTable(parent, headers, rows, formats) {
  const box = element('div','','schema-scroll'), table = element('table');
  const head = table.createTHead().insertRow(), body = table.createTBody();
  for (const label of headers) head.append(element('th', label));
  for (const values of rows) {
    const row = body.insertRow();
    values.forEach((value, i) => {
      const cell = row.insertCell();
      cell.sortValue = value;
      cell.textContent = formats[i] ? formats[i](value) : value;
    });
  }
  enableColumnSorting(table, parent.id);
  box.append(table);
  parent.append(box);
}

function setupAnalysis() {
  const updateReport = setupDatabaseReport();
  const view = $('analysis-view'), selector = $('analysis-change');
  const status = $('analysis-status'), comparison = $('analysis-comparison');
  const graph = (title,desc,key,unit='',max=0) => databaseChart(title,desc,r=>r[key],unit,max,'analysis');
  const charts = [
    graph('SQL execution time','Mean recorded SQL statement duration across the instance, including monitoring queries.','sql',' ms'),
    graph('Adaptive hash searches','Share of reported index searches served by the adaptive hash index.','hash','%',100),
    graph('Hash searches','Reported adaptive hash searches per interval.','hashCount'),
    graph('Non-hash searches','Reported index searches without the adaptive hash path per interval.','otherCount'),
    graph('Buffer pool hit ratio','Estimated share of logical reads served without a physical read.','hit','%',100),
    graph('Slow statements','Slow queries per 1,000 client statements.','slow'),
    graph('Client workload','Average client statements per second.','qps','/s'),
    graph('Online players','Mean player count from live companion readings.','players'),
    databaseChart('Monitor response','Average status query round trip from the dashboard.',r=>r.Probe/r.Samples,' ms',0,'analysis'),
  ];
  let history = [], changes = [], loading = false;
  const fmt = n => n == null ? '—' : n.toLocaleString(undefined,{maximumFractionDigits:4});
  function compare() {
    comparison.replaceChildren();
    const index = changes.findIndex(c=>String(c.time)===selector.value);
    if (index < 0) {
      comparison.textContent = 'No setting changes recorded in this range. Keep a baseline for 48 hours before testing one setting at a time.';
      return;
    }
    const change = changes[index];
    const pairs = analysisPairs(history,changes,index);
    comparison.append(element('strong',change.description));
    comparison.append(element('p',pairs.length + ' matched intervals · up to 48 hours on each side, bounded by adjacent changes. Matches require SQL timing, player counts within one player and throughput within 20%.'));
    if (!pairs.length) {
      comparison.append(element('p','Inconclusive · No comparable intervals yet. Check statement timing and companion coverage.'));
      return;
    }
    const mean = (key,side) => {
      const valid = pairs.filter(pair => pair.every(r=>r[key]!=null));
      return valid.length ? valid.reduce((sum,p)=>sum+p[side][key],0)/valid.length : null;
    };
    const delta = 100*(mean('sql',1)/mean('sql',0)-1);
    const agreement = pairs.filter(([a,b])=>Math.sign(b.sql-a.sql)===Math.sign(delta)).length/pairs.length;
    const uncertain = change.multiple || pairs.length<8 || agreement<0.7 || Math.abs(delta)<5 || !Number.isFinite(delta);
    const confidence = uncertain ? 'Low' : pairs.length>=96 && agreement>=0.85 ? 'Higher' : 'Moderate';
    const result = uncertain ? 'Inconclusive' : 'SQL time '+(delta<0?'decreased ':'increased ')+Math.abs(delta).toFixed(1)+'%';
    comparison.append(element('p',result+' · '+confidence+' confidence. '+(change.multiple?'Several settings changed together. ':'')+Math.round(100*agreement)+'% of pairs agree with the average direction. Query mix and host load may also change.'));
    analysisTable(comparison,['Interval average','Before','After'],[
      ['SQL time (ms)','sql'],['Queries/s','qps'],['Players','players'],['Hash searches (%)','hash'],['Buffer hits (%)','hit'],['Slow per 1,000','slow'],
    ].map(([label,key])=>[label,mean(key,0),mean(key,1)]), [null,fmt,fmt]);
    const advice = uncertain ? 'Collect more matched intervals before adjusting settings.' : delta>0 ?
      'Review slow statements and host load. If the increase persists, test the previous setting during a maintenance window.' :
      'Confirm the improvement during peak activity before making this setting permanent.';
    comparison.append(element('p',advice));
  }
  function render() {
    const {start,end} = analysisRange.period(Date.now());
    const rows = history.filter(r=>r.Last>=start && r.Time<=end);
    const last = rows.at(-1);
    status.textContent = last ? rows.length+' intervals · up to 15 min each · updated '+new Date(last.Last).toLocaleString() : 'Waiting for the first successful database sample.';
    if (last && end-last.Last>150000) status.append(element('p','Sampling delayed. Showing historical readings.'));
    if (last && last.sql==null) status.append(element('p',last.Config.PERFORMANCE_SCHEMA==='OFF' ?
      'SQL timing unavailable. Performance Schema is disabled.' : 'SQL timing needs consecutive timed samples and SELECT on performance_schema.events_statements_summary_global_by_event_name.'));
    const settings = $('analysis-settings');
    settings.replaceChildren();
    if (last) for (const [key,label] of Object.entries(mariaLabels)) {
      const cell = element('div',label);
      cell.append(element('strong',analysisValue(key,last.Config[key])));
      settings.append(cell);
    }
    const previous = selector.value;
    changes = [];
    selector.replaceChildren();
    for (let i=1;i<history.length;i++) {
      const {Time,Config} = history[i], old = history[i-1].Config;
      const keys = Object.keys(mariaLabels).filter(k=>old[k]!=null && Config[k]!=null && old[k]!==Config[k]);
      if (!keys.length) continue;
      const description = keys.map(k=>mariaLabels[k]+' '+analysisValue(k,old[k])+' → '+analysisValue(k,Config[k])).join(' · ');
      changes.push({time:Time,description,multiple:keys.length>1});
      if (Time>=start) selector.prepend(new Option(new Date(Time).toLocaleString()+' · '+mariaLabels[keys[0]],String(Time)));
    }
    selector.hidden = !selector.options.length;
    selector.value = Array.from(selector.options).some(o=>o.value===previous) ? previous : selector.options[0]?.value || '';
    compare();
    const work = $('analysis-work'), totals = new Map();
    work.replaceChildren();
    for (const row of rows) for (const [name,io] of Object.entries(row.Work)) {
      const sum = totals.get(name) || [0,0];
      sum[0]+=io.Reads; sum[1]+=io.Writes;
      totals.set(name,sum);
    }
    const entries = Array.from(totals).sort((a,b)=>b[1][0]+b[1][1]-a[1][0]-a[1][1]);
    const baseline = rows.filter(r=>r.Time >= (changes.at(-1)?.time || 0));
    const hours = baseline.reduce((sum,r)=>sum+r.Seconds,0)/3600;
    if (last && last.Config.INNODB_ADAPTIVE_HASH_INDEX === 'OFF') {
      let reads = 0, writes = 0;
      for (const row of baseline) for (const io of Object.values(row.Work)) {
        reads += io.Reads;
        writes += io.Writes;
      }
      const coverage = baseline.filter(r=>Object.keys(r.Work).length).length;
      let guidance = 'Low confidence · Collect 48 hours of activity and SQL timing before testing adaptive hashing.';
      if (end-last.Last<=150000 && hours >= 48 && coverage >= 180 && baseline.filter(r=>r.Totals.TimedSeconds>=600).length >= 180 && reads+writes >= 10000) {
        guidance = reads >= 4*writes ?
          'Moderate confidence · Visible activity is read-heavy. Consider a controlled adaptive hash trial if repeated indexed lookups dominate. Keep other settings unchanged.' :
          'Moderate confidence · Visible activity includes substantial writes. Keep adaptive hashing off unless a controlled test shows a benefit.';
      }
      status.append(element('p',guidance));
    }
    if (!entries.length) work.textContent='Waiting for table I/O counters from visible databases.';
    else analysisTable(work,['Database','Read operations','Write operations','Read share','Workload'],entries.map(([name,[reads,writes]])=>{
      const share=reads/(reads+writes);
      return [name,reads,writes,reads+writes ? share : null,
        !reads&&!writes ? 'Idle' : share>=0.8 ? 'Read-heavy' : share<=0.2 ? 'Write-heavy' : 'Mixed'];
    }), [null,n=>number.format(Math.round(n)),n=>number.format(Math.round(n)),n=>n == null ? '—' : (n*100).toFixed(1)+'%']);
    for (const chart of charts) chart(rows,start,end);
  }
  async function poll() {
    if (loading) return;
    loading=true;
    try {
      const cursor=history.at(-1)?.Time || 0;
      const rows=await request('/api/mariadb/analysis?since='+cursor,{signal:AbortSignal.timeout(12000)});
      history=history.filter(r=>r.Time<cursor && r.Time>Date.now()-30*86400000).concat(rows.map(analysisMetrics));
      updateReport(history);
      render();
    } catch {updateReport([]);status.textContent='Analysis unavailable. Retrying in one minute.';}
    finally {loading=false;}
  }
  livePage.watch('schemas', () => { if (!view.hidden) return poll(); }, 60000);
  selector.onchange=compare;
  analysisRange.onChange(render);
  function show(active) {
    view.hidden=!active;
    $('db-overview-body').hidden=databaseRange.controls.hidden=$('db-caption').hidden=active;
    $('db-overview').setAttribute('aria-pressed',String(!active));
    $('db-analysis').setAttribute('aria-pressed',String(active));
    if (active) poll();
  }
  $('db-overview').onclick=()=>show(false);
  $('db-analysis').onclick=()=>show(true);
}

function setupSchemas() {
  const api = '/api/mariadb/schemas';
  const list = $('schema-list'), filter = $('schema-search'), detail = $('schema-detail');
  const info = $('schema-info'), summary = $('schema-summary');
  const mib = 1024 * 1024;
  const size = n => n >= mib ? (n / mib).toFixed(2) + ' MiB' : (n / 1024).toFixed(1) + ' KiB';
  const rate = n => n == null ? '—' : n.toLocaleString(undefined, {maximumFractionDigits:3});
  const graph = (title, description, value, unit) => databaseChart(title, description, value, unit, 0, 'schema');
  const charts = [
    graph('Data size', 'Reported table data allocation, including clustered indexes for InnoDB.', r => r.Data / mib, ' MiB'),
    graph('Index size', 'Reported index allocation, excluding clustered indexes for InnoDB.', r => r.Index / mib, ' MiB'),
    graph('Reads', 'Table read operations per second. These are logical operations, not disk reads.', r => r.Reads, '/s'),
    graph('Writes', 'Table insert, update and delete operations per second.', r => r.Writes, '/s'),
    graph('Estimated rows', 'MariaDB table statistics can vary without changes to the data.', r => r.Rows),
    graph('Tables', 'Visible base tables, excluding views.', r => r.Tables),
  ];
  let inventory = [], selected = '', history = [], generation = 0;
  function renderDetail() {
    const {start,end} = databaseRange.period(Date.now());
    const rows = history.filter(r => r.time >= start && r.time <= end);
    const total = r => r.Data + r.Index;
    const last = rows.at(-1);
    const parts = [rows.length + ' samples'];
    if (last) parts.push(size(total(last)) + ' allocated');
    if (rows.length > 1) {
      const change = total(last) - total(rows[0]);
      parts.push((change < 0 ? '−' : '+') + size(Math.abs(change)) + ' across recorded samples');
    }
    if (last && last.Reads == null) parts.push('Activity requires two consecutive instrumented samples');
    summary.textContent = parts.join(' · ');
    for (const chart of charts) chart(rows, start, end);
  }
  async function select(name) {
    const id = ++generation;
    if (selected !== name) history = [];
    selected = name;
    detail.hidden = !name;
    $('schema-name').textContent = name;
    for (const row of list.rows) row.setAttribute('aria-selected', String(row.dataset.name === name));
    if (!name) return;
    renderDetail();
    try {
      const data = await request(api + '?name=' + encodeURIComponent(name), {signal:AbortSignal.timeout(8000)});
      if (id !== generation) return;
      history = data.map(r => ({...r,time:r.Time}));
      renderDetail();
    } catch {
      if (id === generation) summary.textContent = 'History unavailable. Retrying on the next check.';
    }
  }
  function renderList() {
    const query = filter.value.trim().toLowerCase();
    list.replaceChildren();
    for (const [name, s] of inventory) {
      if (!name.toLowerCase().includes(query)) continue;
      const row = list.insertRow();
      row.dataset.name = name;
      row.setAttribute('aria-selected',String(name === selected));
      const button = element('button', name);
      button.type = 'button';
      row.insertCell().append(button);
      for (const value of [number.format(s.Tables), number.format(s.Rows), size(s.Data), size(s.Index), size(s.Data+s.Index), rate(s.Reads), rate(s.Writes)]) {
        row.insertCell().textContent = value;
      }
      sortValues(row, name, s.Tables, s.Rows, s.Data, s.Index, s.Data+s.Index, s.Reads ?? null, s.Writes ?? null);
      row.onclick = () => {
        select(name);
        detail.scrollIntoView({block:'start'});
      };
    }
    if (!list.rows.length && query) {
      const cell = list.insertRow().insertCell();
      cell.colSpan = 8;
      cell.textContent = 'No matching databases';
    }
  }
  filter.oninput = renderList;
  $('schema-close').onclick = () => {select(''); filter.focus();};
  databaseRange.onChange(() => {if (selected) renderDetail();});
  async function poll() {

    try {
      const data = await request(api, {signal:AbortSignal.timeout(8000)});
      if (!data) {
        info.textContent = 'Waiting for a successful MariaDB check.';

        return;
      }
      inventory = Object.entries(data.Databases || {}).sort(([,a],[,b]) => b.Data+b.Index-a.Data-a.Index);
      const checked = new Date(data.Checked);
      const stale = Date.now()-checked.getTime() > 100000;
      info.textContent = [inventory.length + ' visible', '1 min interval', (stale ? 'Stale · ' : 'Checked ') + checked.toLocaleTimeString(), data.Notice || 'Select a database for details.'].join(' · ');
      renderList();
      if (selected) select(inventory.some(([name]) => name === selected) ? selected : '');
    } catch {
      info.textContent = 'Could not refresh database inventory.';
    }
  }
  livePage.watch('schemas', poll, 60000);
}

function setupDatabase() {
  databaseRange = chartRange('db-range', 60000);
  if ($('schema-panel')) {
    analysisRange = chartRange('analysis-range', 86400000);
    setupSchemas();
    setupAnalysis();
  }
  const caption = $('db-caption');
  const charts = [
    databaseChart('Response time','Status query round trip, including connection setup.',r=>r.Latency,' ms'),
    databaseChart('Connections','Open connections as a share of max_connections.',r=>100*r.Connections/r.Limit,'%',100),
    databaseChart('Query throughput','Client statements per second across all databases.',r=>r.Window ? r.QPS : null,'/s'),
    databaseChart('Running threads','Threads executing commands, including this monitor.',r=>r.Running),
    databaseChart('Slow queries','New queries over the server’s slow threshold per interval.',r=>r.Window ? r.Slow : null),
    databaseChart('Failed connections','Unsuccessful connection attempts per interval.',r=>r.Window ? r.Failed : null),
    databaseChart('Buffer pool usage','Percentage of InnoDB pages in use.',r=>r.HasBuffer ? r.BufferUsed : null,'%',100),
    databaseChart('Physical reads','InnoDB physical reads per second.',r=>r.HasReads ? r.Reads/r.Window : null,'/s'),
    databaseChart('Row lock waits','New InnoDB row lock waits per interval.',r=>r.HasLocks ? r.Waits : null),
    databaseChart('Deadlocks','InnoDB deadlocks detected per interval.',r=>r.HasLocks ? r.Deadlocks : null),
  ];
  let history = [];
  function render() {
    const {start,end} = databaseRange.period(Date.now());
    const rows = history.filter(r => r.time >= start && r.time <= end);
    const failed = rows.filter(r => !r.Limit).length;
    caption.textContent = rows.length + ' checks · ' + failed + ' failed · 15s interval · 24h retention';
    databaseAdvice(rows);
    for (const chart of charts) chart(rows,start,end);
  }
  databaseRange.onChange(render);
  function merge(rows) {
    const points = new Map(history.filter(r => r.time > Date.now()-86400000).map(r => [r.time,r]));
    for (const r of rows) {
      const time = Date.parse(r.Checked);
      points.set(time, {...r,time});
    }
    history = [...points.values()].sort((a,b) => a.time-b.time);
    render();
  }
  livePage.on('database', ({sample}) => {
    if (sample) { merge([sample]); refreshMaria(sample); }
  });
  async function poll() {
    try {
      const rows = await request('/api/mariadb/history?since=' + (history.at(-1)?.time || 0), {signal:AbortSignal.timeout(10000)});
      merge(rows);
    } catch (error) {
      caption.textContent = 'History unavailable · retrying in 15s';
      $('db-advice').replaceChildren(element('div','Recommendations paused until history is available.'));
      throw error;
    }
  }
  livePage.watch('databaseHistory', poll);
}

let lastDatabaseCheck = 0, databaseExpiry;
async function refreshMaria(sample) {
  const badge = $('maria-state'), info = $('maria-info'), grid = $('maria-metrics');
  try {
    const r = sample || await request('/api/mariadb', {signal: AbortSignal.timeout(6000)});
    if (!r) return;
    const checked = new Date(r.Checked);
    if (checked.getTime() < lastDatabaseCheck) return;
    lastDatabaseCheck = checked.getTime();
    clearTimeout(databaseExpiry);
    const age = Date.now() - lastDatabaseCheck;
    const stale = age >= 45000;
    if (!stale) databaseExpiry = setTimeout(() => refreshMaria(r), 45000-age);
    badge.textContent = stale ? 'Stale' : r.State;
    badge.className = 'badge ' + (stale || !r.Limit ? 'issue' : r.Issues?.length ? 'review' : 'good');
    const windowLabel = r.Window ? 'Last ' + Math.round(r.Window) + 's' : 'Collecting rates';
    info.textContent = [...(r.Issues || []), ...(r.Limit ? [windowLabel] : []), 'Checked ' + checked.toLocaleTimeString()].join(' · ');
    grid.hidden = stale || !r.Limit;
    if (grid.hidden) return;
    const metrics = [
      ['Response', r.Latency.toFixed(1) + ' ms', 'Round trip from the dashboard for the status query, including connection setup when needed.'],
      ['Connections', r.Connections + ' / ' + r.Limit, 'Open connections across all databases, including this monitor, versus the server limit.'],
      ['Running', r.Running, 'Threads currently executing commands, including the monitor.'],
      ['Queries/s', r.Window ? r.QPS.toFixed(1) : '—', 'Average client statements per second across the instance, including monitoring.'],
      ['Slow queries', r.Window ? r.Slow : '—', 'New slow queries during the sample interval, using MariaDB’s slow query threshold.'],
      ['Failed connects', r.Window ? r.Failed : '—', 'Unsuccessful connection attempts during the sample interval.'],
      ['Buffer pool', r.HasBuffer ? r.BufferUsed.toFixed(1) + '%' : '—', 'InnoDB buffer pages in use. High usage is normal for a warm cache.'],
      ['Locks', r.HasLocks ? r.Waits + ' / ' + r.Deadlocks : '—', 'InnoDB row lock waits / deadlocks during the sample interval.'],
      ['Uptime', Math.floor(r.Uptime / 86400) + 'd ' + Math.floor(r.Uptime / 3600) % 24 + 'h ' + Math.floor(r.Uptime / 60) % 60 + 'm', 'Time since MariaDB started.'],
    ];
    grid.replaceChildren(...metrics.map(([label, value, tip]) => {
      const card = element('div', label, 'health-metric');
      card.title = tip;
      card.append(element('strong', String(value)));
      return card;
    }));
  } catch {
    grid.hidden = true;
    badge.textContent = 'Status unavailable';
    badge.className = 'badge issue';
    info.textContent = 'Could not reach the dashboard.';
  }
}

async function setupNotifications() {
  const groups = [
    ['Plugin checks', [
      ['available', 'Updates available', 'Once per release, excluding skipped updates.'],
      ['review', 'Releases needing review', 'Includes changed builds with the same version.'],
      ['scan', 'Scan problems and recovery', 'Includes repository lookup failures.'],
    ]],
    ['Server activity', [
      ['paper', 'Paper updates available', 'Once per newer stable build for your Minecraft version.'],
      ['crash', 'Server crashes and recovery', 'Fatal server errors, watchdog timeouts and successful restarts after a crash. Requires latest.log.'],
      ['heartbeat', 'Companion disconnected or restored'],
      ['tps', 'Low TPS and recovery', 'One-minute TPS below 18 for three checks.'],
      ['mspt', 'High MSPT and recovery', 'Average tick time at or above 50 ms for three checks.'],
      ...($('nav-assistant') ? [['investigation', 'AI investigations', 'Notify me when a report is ready or a check fails. Report text stays in Ask AI.']] : []),
      ['empty', 'Last player left'],
      ['restart', 'Restart scheduled'],
      ['countdown', 'Empty restart countdown and completion'],
      ['lifecycle', 'Paper startup and shutdown', 'Requires latest.log.'],
    ]],
    ['Health and reports', [
      ['memory', 'High heap usage and recovery', 'At least 90% for three checks.'],
      ['latency', 'High average ping and recovery', 'At least 200 ms for three checks.'],
      ['disk', 'Low disk space and recovery', 'Less than 10% free on the plugins volume.'],
      ['exceptions', 'Repeated plugin errors', 'Three matching errors in a minute in latest.log.'],
      ['daily', 'Daily health summary', 'After midnight UTC.'],
      ['weekly', 'Weekly health summary', 'Monday after midnight UTC.'],
    ]],
  ];
  if (!readOnly) groups.splice(1, 0, ['Installation', [
    ['queue', 'Updates queued or unstaged', 'Includes rollbacks.'],
    ['verified', 'Installed and enabled'],
    ['failed', 'Install or startup problems'],
  ]]);
  const endpoint = '/api/notifications';
  if (!readOnly) groups.push(['Players', [
    ['players', 'Player joins and departures'],
    ['first', 'First-time joins', 'Requires latest.log and the updated companion.'],
    ['whitelist', 'Whitelist denials', 'Show the username when a join is denied. Requires latest.log. One alert per player per minute. Leave the player filter blank for all names.'],
  ]]);
  let settings;
  try {
    settings = await request(endpoint);
  } catch (error) {
    $('notify-loading').textContent = error.message;
    return;
  }
  if (settings.mariaEnabled) groups.push(['MariaDB', [
    ['database', 'Database health and recovery', 'Outages, restarts, high latency, connection pressure, slow queries and lock contention.'],
  ]]);
  const destinations = new Map();
  livePage.watch('settings gateway', async () => {
    const next = await request(endpoint);
    $('notify-crash-warning').hidden = !!next.crashLogAvailable;
    for (const [channel, update] of destinations) {
      if (next[channel]) update(next[channel]);
    }
    const gateway = $('discord-link')?.querySelector('small');
    if (gateway && next.gatewayConnected !== undefined) gateway.textContent = next.gatewayConnected ? 'Gateway connected' : 'Gateway disconnected';
  });
  for (const channel of ['discord', 'discord_dm', 'smtp', 'telegram', 'ntfy', 'sms']) {
    const form = $('notify-' + channel);
    if (!form || !settings[channel]) continue;
    const fields = form.elements;
    for (const [heading, events] of groups) {
      const group = element('fieldset');
      group.append(element('legend', heading));
      for (const [value, title, detail] of events) {
        const label = element('label');
        const box = document.createElement('input');
        Object.assign(box, { type: 'checkbox', name: 'events', value });
        const text = element('span', title);
        if (detail) text.append(element('small', detail));
        label.append(box, text);
        group.append(label);
      }
      if (heading === 'Players') {
        const filter = element('input');
        Object.assign(filter, { name: 'playerFilter', placeholder: 'All players or comma-separated names', maxLength: 512 });
        filter.setAttribute('aria-label', 'Player filter');
        group.append(filter);
      }
      form.append(group);
    }
    if (channel === 'smtp') {
      setupEmail(form, settings[channel], endpoint);
      destinations.set(channel, next => {
        const badge = form.querySelector('.badge');
        const active = next.saved && next.config.events?.length > 0;
        badge.textContent = !next.saved ? 'Not configured' : active ? 'Active' : 'Paused';
        badge.classList.toggle('good', !!active);
        if (next.result && next.result !== settings[channel].result) form.querySelector('[role=status]').textContent = next.result;
        settings[channel] = next;
      });
      continue;
    }
    const footer = element('div', '', 'notify-footer');
    const actions = element('div', '', 'form-actions');
    const result = element('small');
    const feedback = element('p');
    feedback.setAttribute('role', 'status');
    const save = element('button', 'Save changes', 'primary');
    const test = element('button', 'Send test');
    const remove = element('button', 'Remove');
    remove.formNoValidate = true;
    actions.append(save, test, remove);
    footer.append(actions, result, feedback);
    form.append(footer);
    const secret = fields.webhook || fields.secret;
    const placeholder = secret?.placeholder;
    function render({ saved, config, result: last }) {
      form.reset();
      if (fields.to) fields.to.value = fields.to.dataset.linked || config.to || '';
      if (fields.playerFilter) fields.playerFilter.value = config.playerFilter || '';
      if (secret) {
        secret.value = '';
        secret.placeholder = saved ? 'Saved · leave blank to keep' : placeholder;
        secret.required = !saved;
      }
      const events = saved || channel === 'sms' ? config.events || [] : ['available', 'failed', 'heartbeat'];
      for (const box of form.querySelectorAll('[name=events]')) box.checked = events.includes(box.value);
      const badge = form.querySelector('.badge');
      badge.textContent = !saved ? 'Not configured' : !events.length ? 'Paused' : 'Active';
      badge.classList.toggle('good', saved && events.length > 0);
      remove.hidden = !saved;
      result.textContent = last;
    }
    render(settings[channel]);
    let dirty = false;
    form.addEventListener('input', () => { dirty = true; });
    destinations.set(channel, next => {
      result.textContent = next.result;
      if (dirty || save.disabled) return;
      if (next.saved !== settings[channel].saved || JSON.stringify(next.config) !== JSON.stringify(settings[channel].config)) render(next);
      settings[channel] = next;
    });
    if (channel === 'discord_dm' && settings.gatewayConnected !== undefined) {
      setupDiscordLink(form, settings.gatewayConnected, () => {
        fields.to.dataset.linked = '';
        render({ saved: false, config: {}, result: '' });
      });
    }
    form.addEventListener('submit', async e => {
      e.preventDefault();
      const deleting = e.submitter === remove;
      const testing = e.submitter === test;
      if (deleting && !confirm('Remove this destination and its saved credentials?')) return;
      const data = new FormData(form);
      const config = deleting ? { channel } : { ...Object.fromEntries(data), channel, events: data.getAll('events') };
      feedback.textContent = testing ? 'Sending test…' : 'Saving…';
      for (const control of fields) control.disabled = true;
      try {
        await request(endpoint + (testing ? '/test' : ''), {
          method: deleting ? 'DELETE' : testing ? 'POST' : 'PUT',
          headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(config),
        });
        if (!testing) {
          settings[channel] = (await request(endpoint))[channel];
          render(settings[channel]);
          dirty = false;
        }
        const sent = channel === 'sms' ? 'Test accepted by SMS gateway.' : 'Test sent.';
        feedback.textContent = testing ? sent + ' Changes have not been saved.' : deleting ? 'Destination removed.' : 'Settings saved.';
      } catch (error) {
        feedback.textContent = error.message;
      } finally {
        for (const control of fields) control.disabled = false;
      }
    });
  }
  $('notify-loading').hidden = true;
  $('notify-crash-warning').hidden = !!settings.crashLogAvailable;
  $('notify-grid').hidden = false;
}

if (page === 'database') setupDatabase();
function setupPaperUpdates() {
  const button = $('paper-status'), panel = $('paper-review'), feedback = $('paper-feedback');
  const actions = $('paper-actions'), changes = $('paper-changes');
  let status, busy = false, generation = 0;
  const newer = s => s.current > 0 && s.latest?.build > s.current;
  const name = a => 'paper-' + a.minecraft + '-' + a.build + '.jar';

  async function refreshPaper(force = false) {
    const requestId = ++generation;
    try {
      const next = await request('/api/paper');
      if (requestId !== generation) return;
      if (!force && status && next.checked === status.checked && next.staged?.sha256 === status.staged?.sha256 &&
          next.canManage === status.canManage && next.problem === status.problem) return;
      status = next;
      button.hidden = !next.minecraft && !next.staged;
      button.classList.toggle('available', Boolean(newer(next) || next.staged));
      button.textContent = next.staged ? 'Paper #' + next.staged.build + ' staged' :
        next.problem ? 'Paper check' : newer(next) ? 'Paper #' + next.latest.build + ' available' :
        next.current ? 'Paper #' + next.current : 'Paper builds';
      if (panel.open && !busy) render();
    } catch (error) {
      if (requestId !== generation) return;
      status = {problem:error.message};
      button.hidden = false;
      button.textContent = 'Paper check failed';
      if (panel.open) render();
    }
  }

  async function manage(method, artifact, current) {
    if (busy) return;
    busy = true;
    for (const b of actions.querySelectorAll('button')) b.disabled = true;
    feedback.textContent = method === 'POST' ? 'Downloading and verifying the server JAR…' : 'Removing staged copy…';
    const params = new URLSearchParams({sha256:artifact.sha256});
    if (current) params.set('current',current);
    try {
      await request('/api/paper/stage?' + params, {method});
      feedback.textContent = method === 'POST' ? 'Staged and verified. The running server is unchanged.' : 'Staged copy removed.';
    } catch (error) {
      feedback.textContent = error.message;
    } finally {
      busy = false;
      await refreshPaper(true);
    }
  }

  function render() {
    const s = status;
    const version = (title,value) => {
      const box = element('div','','review-version');
      box.append(element('span',title),element('strong',value ? 'Build #' + value : 'Unknown'));
      return box;
    };
    $('paper-version').textContent = s.minecraft ? 'Minecraft ' + s.minecraft + ' · Checked ' + date.format(new Date(s.checked)) : 'Waiting for server information';
    $('paper-summary').replaceChildren(version(s.source || 'Current',s.current),version('Latest stable',s.latest?.build));
    actions.replaceChildren();
    changes.replaceChildren();
    const hint = $('paper-hint');
    if (s.problem) hint.textContent = s.problem;
    else if (!s.current) hint.textContent = 'Install the updated companion, or configure PPU_MINECRAFT and PPU_PAPER_JAR to identify your current Paper build.';
    else if (!newer(s)) hint.textContent = s.current === s.latest?.build ? 'You have the latest stable build.' : 'Your build is newer than the latest stable build.';
    else if (s.staged) hint.textContent = 'Staged copy · ' + name(s.staged);
    else if (s.notifyOnly) hint.textContent = 'Notify-only mode. Use your existing updater to install this build.';
    else if (s.canManage) hint.textContent = 'Stage a verified copy for manual installation. Staging leaves the running JAR and startup script unchanged.';
    else hint.textContent = 'A stable update is available. Staging requires administrator access.';
    if (s.staged) {
      const a = s.staged;
      const location = element('details');
      location.append(element('summary','Staged file details'),element('small',s.stagePath),element('small','SHA-256 · ' + a.sha256));
      changes.append(location);
      if (s.minecraft === a.minecraft && s.current && s.current < a.build && a.sha256 === s.latest?.sha256) {
        hint.append(element('small','Back up your server and stop Paper. Replace the JAR your startup script launches with this copy, keeping its original filename. Start Paper and verify the build here. A restart alone won’t install it.'));
      } else if (s.minecraft === a.minecraft && s.current === a.build) {
        hint.append(element('small','This build is installed. You can remove the staged copy.'));
      } else {
        hint.append(element('small','The staged copy does not match a current upgrade. Review your server build before using it.'));
      }
      const download = element('a','Download staged JAR','page-link');
      download.href = '/api/paper/stage?sha256=' + a.sha256;
      download.download = name(a);
      const remove = element('button','Remove staged copy');
      remove.onclick = () => manage('DELETE',a);
      actions.append(download,remove);
    } else if (newer(s) && s.canManage) {
      const stage = element('button','Stage Paper #' + s.latest.build,'primary');
      stage.onclick = () => manage('POST',s.latest,s.current);
      actions.append(stage);
    }
    if (s.latest && s.staged?.sha256 !== s.latest.sha256) {
      const file = element('details');
      file.append(element('summary',name(s.latest) + ' · ' + (s.latest.size/1048576).toFixed(1) + ' MiB'),
        element('small','SHA-256 · ' + s.latest.sha256));
      changes.append(file);
    }
    const source = link('PaperMC downloads ↗','https://papermc.io/downloads/paper');
    source.className = 'page-link';
    changes.append(source);
    if (!s.changes?.length) return;
    changes.append(element('h3',newer(s) ? 'Changes since build #' + s.current : 'Latest stable changes'));
    for (const [i,b] of s.changes.entries()) {
      const details = element('details');
      details.open = i === 0;
      details.append(element('summary','#' + b.id + ' · ' + date.format(new Date(b.time)) + (b.channel === 'STABLE' ? '' : ' · ' + b.channel)));
      const list = element('ul');
      for (const c of b.commits || []) {
        const item = element('li',c.message.trim());
        if (/^[a-f0-9]{40}$/.test(c.sha)) {
          const commit = link(c.sha.slice(0,7) + ' ↗','https://github.com/PaperMC/Paper/commit/' + c.sha);
          commit.className = 'page-link';
          item.append(' ',commit);
        }
        list.append(item);
      }
      details.append(list.childElementCount ? list : element('small','No change notes published for this build.'));
      changes.append(details);
    }
  }
  button.onclick = () => {
    if (!busy) feedback.textContent = '';
    render();
    if (busy) for (const b of actions.querySelectorAll('button')) b.disabled = true;
    panel.showModal();
    panel.scrollTop = 0;
  };
  livePage.watch('paper',refreshPaper,30000);
}

function setupDashboardPanels() {
  const health = $('health-panels');
  const heading = $('server-health').querySelector('.fold-heading');
  const updates = $('release-fold');
  const reset = $('fit-panels');
  const sections = [...health.querySelectorAll('.dash-fold')];
  const panels = [health, ...sections, updates];
  const manual = new Map();
  const key = panel => 'papermcdash.fold.' + panel.id;
  let frame;

  function showHealth(open) {
    health.hidden = !open;
    heading.setAttribute('aria-expanded', String(open));
  }

  function remember(panel, open) {
    manual.set(panel, open);
    try { localStorage.setItem(key(panel), String(open)); } catch {}
    reset.hidden = false;
    scheduleFit();
  }

  // Native toggle events are asynchronous. Only persist changes the user made.
  const expected = new Map();
  function expand(panel, open) {
    expected.set(panel, open);
    if (panel.open !== open) panel.open = open;
  }
  for (const panel of panels) {
    try {
      const saved = localStorage.getItem(key(panel));
      if (saved !== null) manual.set(panel, saved === 'true');
    } catch {}
    if (panel === health) continue;
    expand(panel, manual.get(panel) ?? true);
    panel.addEventListener('toggle', () => {
      if (expected.get(panel) === panel.open) return;
      expected.set(panel, panel.open);
      remember(panel, panel.open);
    });
  }
  heading.onclick = () => {
    showHealth(health.hidden);
    remember(health, !health.hidden);
  };
  reset.hidden = !manual.size;
  reset.onclick = () => {
    for (const panel of manual.keys()) {
      try { localStorage.removeItem(key(panel)); } catch {}
    }
    manual.clear();
    reset.hidden = true;
    scheduleFit();
  };

  function automatic(panel) {
    if (manual.has(panel) || (panel !== health && expected.get(panel) !== panel.open)) return false;
    if (!panel.contains(document.activeElement)) return true;
    // Wait until the user leaves the control before hiding it.
    panel.addEventListener('focusout', scheduleFit, {once: true});
    return false;
  }

  function fit() {
    frame = 0;
    const bottom = node => node.getBoundingClientRect().bottom + window.scrollY;
    const height = document.documentElement.clientHeight;
    // Measure the actual wrapped layout, including optional data and saved panels.
    showHealth(manual.get(health) ?? true);
    const overviewFits = health.hidden || $('health-metrics').hidden || bottom($('health-metrics')) <= height;
    if (!overviewFits && automatic(health) && !sections.some(panel => manual.get(panel)) &&
        !$('tick-profile').open && !$('spike-panel')?.open) showHealth(false);
    const flexible = health.hidden ? [] : sections.filter(panel => !panel.hidden && automatic(panel));
    for (const panel of flexible) expand(panel, true);
    const fitUpdates = automatic(updates);
    if (fitUpdates) expand(updates, true);
    // Reserve room for the update filters before expanding health details in page order.
    let end = bottom(updates.open ? updates.querySelector('.inventory-toolbar') : $('update-table-heading'));
    const costs = flexible.map(panel => bottom(panel.lastElementChild) - bottom(panel.firstElementChild));
    for (let i = flexible.length - 1; i >= 0 && end > height; i--) {
      end -= costs[i];
      expand(flexible[i], false);
    }
    if (fitUpdates) expand(updates, overviewFits && end <= height);
  }

  function scheduleFit() {
    if (!frame) frame = requestAnimationFrame(fit);
  }
  const observer = new ResizeObserver(scheduleFit);
  for (const node of document.querySelectorAll('#updates-view > :not(#release-fold), #update-table-heading')) {
    observer.observe(node);
  }
  window.addEventListener('resize', scheduleFit);
  fit();
}

if (page === 'dashboard') {
  if (location.hash === '#update-history' || location.hash.startsWith('#attempt-')) location.replace('/updates/history' + location.hash);
  setupDashboardPanels();
  setupPaperUpdates();
  setupHealth();
}
if ($('maria-state')) livePage.watch('databaseInitial', refreshMaria);
if (page !== 'dashboard') document.title = `${$(`nav-${page}`).textContent.trim()} · ${document.title}`;
if (page === 'console') {
  setupConsoleCompletions($('console-command'), $('console-suggestions'), () => request('/api/console/completions'));
  livePage.watch('console', () => {
    liveConsoleText = undefined;
    return refreshConsole();
  }, 2000);
  livePage.on('log', change => {
    if (change.missing) {
      liveConsoleText = undefined;
      refreshConsole();
    } else if (change.text !== undefined) {
      liveConsoleText = livePage.append(liveConsoleText, change, 65536);
      if (!$('console-log').hidden) displayConsole(liveConsoleText);
    }
  });
} else if (page === 'logs') {
  setupLogHistory();
} else if (page === 'notifications') {
  setupNotifications();
} else if (page === 'repositories') {
  setupRepositories();
} else if (page === 'history') {
  setupInstallHistory();
}
if (['dashboard','plugins','sources'].includes(page)) {
  setInterval(refreshLookupCountdowns, 1000);
  livePage.watch('inventory', refresh, () => state.scanning ? 1000 :
    updateHistory.some(item => ['publishing','queued'].includes(item.status)) ? 3000 : 15000);
  livePage.on('updates', () => {
    if (page !== 'sources' || state.canStage) return refreshUpdates().catch(error => showMessage(sourceError, error.message));
  });
  if (page === 'dashboard') livePage.on('history', () => refreshUpdateHistory(true).catch(error => showMessage('updates-feedback', error.message)));
} else if (page !== 'repositories') {
  const refreshSidebar = livePage.watch('sidebar', async () => {
    renderSidebar(await request('/api/inventory?view=sidebar'));
  });
  if (page === 'files') setupFileManager(refreshSidebar);
}

function setupSpikeProfiler() {
  const panel = $('spike-panel'), range = $('spike-range'), plugin = $('spike-filter'), select = $('spike-tick');
  const status = $('spike-status'), metrics = $('spike-metrics'), paths = $('spike-paths');
  const graph = $('spike-flame'), hint = $('spike-hover');
  let data, loading = false, shown;
  const millis = n => n == null ? 'unavailable' : n.toFixed(1) + ' ms';
  function flame(traces) {
    const tree = {children:new Map(), hits:0};
    for (const trace of traces) {
      let node = tree;
      node.hits += trace.hits;
      for (const name of trace.path.frames) {
        if (!node.children.has(name)) node.children.set(name, {name, children:new Map(), hits:0});
        node = node.children.get(name);
        node.hits += trace.hits;
      }
    }
    graph.replaceChildren();
    hint.textContent = tree.hits ? 'Main thread · Width shows sample count. Select a frame to zoom.' : 'No main-thread stack samples for this tick.';
    if (!tree.hits) return;
    const svg = (tag, attributes) => {
      const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
      for (const [key,value] of Object.entries(attributes)) el.setAttribute(key, value);
      return el;
    };
    function draw(root) {
      const chart = svg('svg',{width:'100%',role:'group','aria-label':'Main thread flame graph'});
      let levels = 0;
      function row(node, x, width, depth) {
        levels = Math.max(levels, depth + 1);
        const y = depth * 22;
        const label = node.name + ' · ' + node.hits + '/' + tree.hits + ' samples';
        const group = svg('g',{tabindex:0,role:'button','aria-label':label});
        const rect = svg('rect',{x,y,width:Math.max(0.2,width-1),height:21,rx:3,fill:['#9bd8b4','#81c9dc','#ebc083','#e9987f'][depth%4]});
        const text = svg('text',{x:x+4,y:y+15,fill:'#10232a','font-size':13});
        const short = node.name.split('.').slice(-2).join('.'), max = Math.floor((width-8)/8);
        text.textContent = max < 3 ? '' : short.length > max ? short.slice(0,max-1)+'…' : short;
        group.append(rect,text);
        group.onfocus = group.onpointerenter = () => { hint.textContent = label; };
        group.onclick = () => draw(root === node ? tree : node);
        group.onkeydown = event => {
          if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); group.onclick(); }
        };
        chart.append(group);
        children(node,x,width,depth+1);
      }
      function children(node,x,width,depth) {
        for (const child of node.children.values()) {
          const w = width * child.hits / node.hits;
          row(child,x,w,depth);
          x += w;
        }
      }
      if (root === tree) children(tree,0,960,0);
      else row(root,0,960,0);
      chart.setAttribute('viewBox','0 0 960 '+levels*22);
      graph.replaceChildren(chart);
      if (root !== tree) {
        const reset = element('button','Reset flame graph');
        reset.type = 'button';
        reset.onclick = () => draw(tree);
        graph.prepend(reset);
        hint.textContent = root.name + ' · '+root.hits+' samples';
      }
    }
    draw(tree);
  }
  function render() {
    const tick = data?.spikes.find(t => t.time === Number(select.value));
    if ($('spike-ask')) $('spike-ask').disabled = !tick;
    const key = select.value + '/' + (tick?.spark?.background?.end || 0);
    if (shown === key) return;
    shown = key;
    paths.replaceChildren();
    graph.replaceChildren();
    hint.textContent = '';
    metrics.textContent = '';
    if (!tick) return;
    metrics.textContent = 'Tick '+tick.number+' · '+millis(tick.ms)+' elapsed · '+millis(tick.cpuMs)+' main CPU · '+
      (tick.jfr ? millis(tick.gcMs)+' recorded GC pause overlap' : 'JFR unavailable');
    for (const key of ['before','after']) {
      const n = tick[key];
      if (n) metrics.append(element('div', n.count+' ticks '+key+' · '+millis(n.avgMs)+' average · '+millis(n.maxMs)+' peak · '+n.overBudget+' over budget','directory'));
    }
    if (tick.spark) {
      const sp = tick.spark, window = sp.background;
      const row = element('div', 'Spark · 10s at '+new Date(sp.observed).toLocaleTimeString()+
        ' · '+(sp.tps10s?.toFixed(2) ?? '—')+' TPS · '+millis(sp.meanMs10s)+' average · '+millis(sp.maxMs10s)+' peak','directory');
      metrics.append(row);
      if (window?.methods?.length) {
        const box = element('details');
        box.append(element('summary', 'Spark background profile · '+window.engine+' · '+
          new Date(window.start).toLocaleTimeString()+' – '+new Date(window.end).toLocaleTimeString()),
          element('p', 'Estimated server-thread self sample share across the whole window. These percentages cannot identify the cause of an individual tick.'+
            (window.partial ? ' Only part of the call tree was read.' : ''), 'directory'));
        for (const item of window.methods) box.append(element('div',item.percent.toFixed(2)+'% · '+item.method));
        paths.append(box);
      }
    }
    const traces = tick.traces || [];
    flame(traces.filter(t => t.path.event === 'wall'));
    for (const t of traces) {
      const p = t.path, box = element('details');
      const title = [p.thread,p.plugin,p.event === 'wall' ? p.state : p.event === 'LockOwnerSample' ? 'Lock owner · '+p.state : p.event,p.frames.at(-1),
        t.overlapMs ? millis(t.overlapMs)+' overlap' : t.hits+' samples'].filter(Boolean).join(' · ');
      box.append(element('summary', title), element('p', millis(t.offsetMs)+' to '+millis(t.lastMs)+' from tick start'+
        (p.lockInfoUnavailable ? ' · lock information unavailable' : p.owner ? ' · lock owner thread '+p.owner : '')+(t.sampledCpuMs ? ' · estimated CPU '+millis(t.sampledCpuMs) : ''),'directory'),
        element('pre',p.frames.join('\n  → ')));
      paths.append(box);
    }
    paths.append(element('p','Paths are sampled and capped. Worker activity can coincide with a slow tick without causing it. Waits and pauses may overlap.','directory'));
  }
  function filter() {
    const old = select.value;
    const ticks = data.spikes.filter(t => data.updated-t.time <= +range.value*1000 &&
      (!plugin.value || t.traces?.some(v => v.path.plugin === plugin.value))).sort((a,b) => b.ms-a.ms);
    select.replaceChildren(...ticks.map(t => new Option('#'+t.number+' · '+millis(t.ms)+' · '+new Date(t.time).toLocaleTimeString(),t.time)));
    if (ticks.some(t => String(t.time) === old)) select.value = old;
    status.textContent = ticks.length ? ticks.length+' retained ticks · longest first · '+(data.jfr ? 'JFR active' : 'Wall samples only') : 'No matching slow ticks in this range.';
    render();
  }
  async function refresh() {
    if (loading || !panel.open || document.hidden) return;
    loading = true;
    try {
      const next = await request('/api/health/spikes');
      if (next && next.updated === data?.updated) return;
      data = next;
      $('spike-controls').hidden = !data?.spikes?.length;
      $('spike-count').textContent = data ? ' · '+data.spikes.length+' retained' : '';
      if (!data) {
        status.textContent = 'Enable spike-profiler in plugins/PaperMCDash/config.yml and run dashreload with an updated companion.';
        return;
      }
      if (!data.spikes.length) {
        status.textContent = 'Recording · Waiting for a tick over 50 ms.';
        return;
      }
      const old = plugin.value, names = new Set();
      for (const t of data.spikes) for (const trace of t.traces || []) if (trace.path.plugin) names.add(trace.path.plugin);
      plugin.replaceChildren(new Option('All plugins',''), ...[...names].sort().map(name => new Option(name,name)));
      if (names.has(old)) plugin.value = old;
      filter();
    } catch (error) {
      status.textContent = error.message;
      $('spike-controls').hidden = true;
      data = undefined;
    } finally { loading = false; }
  }
  panel.ontoggle = refresh;
  select.onchange = render;
  plugin.onchange = range.onchange = filter;
  setInterval(refresh,5000);
}
