const $ = (id) => document.getElementById(id);
const number = new Intl.NumberFormat();
const date = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });
let state = { plugins: [], scanning: true };
let previousSnapshot = '';
let pollTimer;
let pendingRequest = false;
let selectedFile;

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  if (className) node.className = className;
  return node;
}

function link(text, url) {
  const anchor = element('a', text);
  anchor.href = url;
  anchor.target = '_blank';
  anchor.rel = 'noopener noreferrer';
  return anchor;
}

async function request(url, options) {
  const response = await fetch(url, options);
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
  if (plugin.choice) return ['Confirmed source', verified, 'good', suggested];
  if (plugin.match) return ['Exact file match', verified, 'good', suggested];
  if (suggested) return ['Suggested match', suggested, 'review'];
  if (!plugin.key) return ['Unavailable', '', 'issue'];
  return ['Unknown', '', 'review'];
}

function releaseStatus(item) {
  switch (item.releaseState) {
    case 'current': return ['Matches installed JAR', ''];
    case 'newer-release': return ['Newer release', 'good'];
    case 'installed-newer': return ['Installed build is newer by date', ''];
    case 'comparison-unknown': return ['Installed build unverified', 'review'];
    case 'version-required': return ['Set a Minecraft version', ''];
    case 'no-release': return item.release ? [] : ['No matching stable release', ''];
    case 'prerelease-only': return ['Prerelease only', 'review'];
    case 'no-published-release': return ['No stable JAR release found', ''];
    case 'build-channel': return ['Build channel', 'review'];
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

const filters = {
  all: () => true,
  review: needsReview,
  exact: (plugin) => Boolean(plugin.match),
  confirmed: (plugin) => Boolean(plugin.choice && plugin.choice.provider !== 'Local'),
  local: (plugin) => plugin.choice?.provider === 'Local',
  newer: (plugin) => plugin.releaseState === 'newer-release',
  issues: (plugin) => Boolean(plugin.issues?.length),
};

function renderTable() {
  const query = $('search').value.trim().toLowerCase();
  const filter = filters[$('filter').value] || filters.all;
  const results = state.plugins.filter((plugin) => filter(plugin) && [
    plugin.name, plugin.filename, plugin.version, ...(plugin.sources || []).flatMap((source) => [
      source.provider, source.project, source.release?.version, source.latestRelease?.version,
    ]),
  ].some((value) => value?.toLowerCase().includes(query)));
  const rows = document.createDocumentFragment();
  for (const plugin of results) {
    const name = plugin.name || plugin.filename;
    const row = element('tr');
    const title = element('td');
    title.append(element('strong', name));
    if (plugin.name) title.append(element('small', plugin.filename));
    if (plugin.issues?.length) title.append(element('span', plugin.duplicate ? 'Duplicate plugin name' : 'JAR issue', 'badge issue'));
    const installed = element('td');
    installed.append(element('span', plugin.version || '—', 'version'));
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

function render() {
  $('directory').textContent = state.directory || '';
  $('server-version').textContent = state.minecraft ? `Paper · Minecraft ${state.minecraft}` : 'Paper server';
  $('scan').disabled = state.scanning || pendingRequest;
  const lastScan = state.scannedAt ? `Last scan ${date.format(new Date(state.scannedAt))}` : 'Waiting for the first scan';
  $('scan-status').textContent = `${state.scanning ? 'Scanning plugins…' : lastScan}${state.offline ? ' · Offline scan' : ''}`;
  showMessage('scan-error', state.scanError);
  showMessage('source-error', state.sourceError);
  for (const [id, filter] of [['all', filters.all], ['exact', filters.exact], ['review', filters.review], ['newer', filters.newer]]) {
    $(`count-${id}`).textContent = state.scannedAt ? number.format(state.plugins.filter(filter).length) : '—';
  }
  renderTable();
  if ($('details').open) {
    const plugin = state.plugins.find((item) => item.filename === selectedFile);
    if (plugin) renderDetails(plugin);
    else $('details').close();
  }
}

async function refresh() {
  clearTimeout(pollTimer);
  if (pendingRequest) return;
  try {
    const next = await request('/api/inventory');
    const serialized = JSON.stringify(next);
    if (serialized !== previousSnapshot || $('scan-error').textContent !== (next.scanError || '')) {
      previousSnapshot = serialized;
      state = next;
      render();
    }
  } catch (error) {
    $('scan').disabled = false;
    $('scan-status').textContent = 'Dashboard connection unavailable';
    showMessage('scan-error', error.message);
  } finally {
    pollTimer = setTimeout(refresh, state.scanning ? 1000 : 15000);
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
    const name = element('div', '', 'source-name');
    name.append(link(source.provider, source.url));
    if (source.tracked) name.append(element('span', 'Tracked', 'badge good'));
    else if (!source.match && !source.confirmed) name.append(element('span', 'Suggested', 'badge review'));
    project.append(name, element('small', source.project));
    if (source.match) {
      project.append(element('small', `Exact ${source.match.digest || 'SHA-512'} match · ${source.match.version}`));
    } else if (source.evidence) {
      project.append(element('small', source.evidence));
    }
    const available = row.insertCell();
    const empty = state.offline ? 'Offline scan' : plugin.choice?.provider === 'Local' ? 'Managed locally' : 'Release unavailable';
    renderReleaseCheck(available, source, true, empty);
    if (!source.tracked && plugin.key && !plugin.duplicate) {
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
  for (const [label, value, code] of [
    ['Installed version', plugin.version], ['Descriptor', plugin.descriptor], ['Main class', plugin.main, true], ['API version', plugin.apiVersion],
    ['Authors', plugin.authors], ['Contributors', plugin.contributors], ['Website', plugin.website], ['BukkitDev URL', plugin.devUrl],
    ['Required plugins', plugin.required], ['Optional plugins', plugin.optional], ['Loads before', plugin.loadBefore], ['Provides', plugin.provides],
    ['Libraries', plugin.libraries], ['Commands', plugin.commands], ['Permissions', plugin.permissions], ['Maven entries', plugin.maven],
    ['File size', plugin.size ? `${number.format(plugin.size)} bytes` : ''],
    ['Modified', plugin.modified && !plugin.modified.startsWith('0001-') ? date.format(new Date(plugin.modified)) : ''],
    ['SHA-256', plugin.sha256, true], ['SHA-512', plugin.sha512, true],
  ]) metadataField(fields, label, value, code);
  for (const [field, value] of Object.entries(plugin.manifest || {})) metadataField(fields, field, value);
  if (fields.children.length) details.append(element('h3', 'Installed JAR'), fields);
  $('detail-body').replaceChildren(details);
  $('source-form').hidden = !plugin.key || Boolean(plugin.duplicate);
}

function toggleSourceURL() {
  const show = $('source-kind').value === 'project';
  $('source-url-label').hidden = !show;
  $('source-url').hidden = !show;
  $('source-url').required = show;
}

function openDetails(plugin) {
  selectedFile = plugin.filename;
  $('source-kind').value = plugin.choice?.provider === 'Local' ? 'local' : plugin.choice ? 'project' : 'auto';
  $('source-url').value = plugin.choice?.url || '';
  $('form-status').textContent = '';
  toggleSourceURL();
  renderDetails(plugin);
  $('details').showModal();
}

$('details').addEventListener('close', () => {
  const button = Array.from($('rows').querySelectorAll('button')).find((item) => item.dataset.file === selectedFile);
  button?.focus();
  selectedFile = undefined;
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

let settingsLoad;
$('settings').addEventListener('click', async () => {
  const load = new AbortController();
  settingsLoad = load;
  showMessage('credential-loading', 'Loading provider settings…');
  $('credential-settings').showModal();
  try {
    const { providers } = await request('/api/credentials', { signal: load.signal });
    if (load.signal.aborted) return;
    $('credential-list').replaceChildren(...providers.map(credentialRow));
    showMessage('credential-loading', '');
  } catch (error) {
    if (!load.signal.aborted) showMessage('credential-loading', error.message);
  }
});

$('credential-settings').addEventListener('close', () => {
  settingsLoad?.abort();
  $('credential-list').replaceChildren();
  $('settings').focus();
});

$('search').addEventListener('input', renderTable);
$('filter').addEventListener('change', renderTable);
$('source-kind').addEventListener('change', toggleSourceURL);
$('scan').addEventListener('click', async () => {
  clearTimeout(pollTimer);
  pendingRequest = true;
  $('scan').disabled = true;
  $('scan-status').textContent = 'Scanning plugins…';
  try {
    await request('/api/scan', { method: 'POST' });
    previousSnapshot = '';
  } catch (error) {
    showMessage('scan-error', error.message);
    $('scan').disabled = false;
    pollTimer = setTimeout(refresh, 15000);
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
  try {
    await request('/api/source', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: plugin.key, kind: $('source-kind').value, url: $('source-url').value }),
    });
    if (selectedFile === plugin.filename) $('form-status').textContent = 'Source saved.';
    await refresh();
  } catch (error) {
    if (selectedFile === plugin.filename) $('form-status').textContent = error.message;
  } finally {
    $('save-source').disabled = false;
  }
});

refresh();
