'use strict';

function setupErrors() {
  const file = $('error-file'), severity = $('error-level'), search = $('error-search');
  const status = $('error-status'), table = $('error-table'), reports = $('crash-select');
  const crashStatus = $('crash-status'), text = $('crash-text');
  let scan, preview, result;

  function render() {
    if (!result) return;
    const query = search.value.trim().toLowerCase();
    const matches = result.groups.filter(group => {
      const warning = group.level.startsWith('WARN');
      return (severity.value === 'all' || warning === (severity.value === 'warnings')) &&
        (!query || [group.source, group.message, group.example].some(value => value.toLowerCase().includes(query)));
    });
    const occurrences = matches.reduce((total, group) => total + group.count, 0);
    const count = n => number.format(n);
    status.textContent = matches.length
      ? count(occurrences) + (occurrences === 1 ? ' occurrence' : ' occurrences') + ' in ' +
        count(matches.length) + (matches.length === 1 ? ' group' : ' groups')
      : 'No matching entries in this log.';
    if (result.partial) status.textContent += ' Partial scan · limited to 16 MiB, 500 groups and 64 KiB per line.';
    table.hidden = !matches.length;
    $('error-rows').replaceChildren(...matches.map(group => {
      const row = element('tr');
      row.insertCell().textContent = group.source;
      row.insertCell().append(element('span', group.level, group.level.startsWith('WARN') ? 'badge review' : 'badge issue'));
      const details = element('details');
      details.append(element('summary', group.message || 'View entry'), element('pre', group.example));
      row.insertCell().append(details);
      row.insertCell().textContent = count(group.count);
      row.insertCell().textContent = group.first;
      row.insertCell().textContent = group.last;
      return sortValues(row, group.source, group.level, group.message, group.count, group.first, group.last);
    }));
  }

  async function loadLog() {
    scan?.abort();
    const controller = scan = new AbortController();
    table.hidden = true;
    result = null;
    const name = file.value;
    $('error-log-link').href = '/logs?file=' + encodeURIComponent(name);
    if (!name) { status.textContent = 'No Paper logs found.'; return; }
    status.textContent = 'Scanning ' + name + '…';
    try {
      const data = await request('/api/console/logs/' + encodeURIComponent(name) + '?errors=1', {signal:controller.signal});
      if (controller.signal.aborted) return;
      result = data;
      render();
    } catch (error) {
      if (!controller.signal.aborted) status.textContent = error.message;
    }
  }

  async function showReport() {
    preview?.abort();
    const controller = preview = new AbortController();
    text.hidden = true;
    text.textContent = '';
    crashStatus.textContent = reports.value ? 'Opening report…' : 'Choose a report to read it here.';
    if (!reports.value) return;
    try {
      const data = await request('/api/console/crashes/' + encodeURIComponent(reports.value), {signal:controller.signal});
      if (controller.signal.aborted) return;
      crashStatus.textContent = data.partial ? 'Showing the first 2 MiB.' : 'Reports can contain private server information.';
      text.textContent = data.text;
      text.hidden = false;
      text.scrollTop = 0;
    } catch (error) {
      if (!controller.signal.aborted) crashStatus.textContent = error.message;
    }
  }

  async function refreshLogs() {
    scan?.abort();
    result = null;
    table.hidden = true;
    file.disabled = true;
    status.textContent = 'Reading logs…';
    try {
      const names = await request('/api/console/logs');
      const last = file.value;
      file.replaceChildren(...names.map(name => new Option(name, name)));
      if (names.includes(last)) file.value = last;
      file.disabled = !names.length;
      await loadLog();
    } catch (error) { status.textContent = error.message; }
  }

  async function refreshCrashes() {
    preview?.abort();
    reports.hidden = text.hidden = true;
    $('crash-count').textContent = '';
    try {
      const names = await request('/api/console/crashes');
      $('crash-count').textContent = '(' + names.length + ')';
      if (!names.length) { crashStatus.textContent = 'No server crash reports found.'; return; }
      const last = reports.value;
      reports.replaceChildren(new Option('Select a report…', ''), ...names.map(name => new Option(name, name)));
      reports.hidden = false;
      if (names.includes(last)) reports.value = last;
      await showReport();
    } catch (error) { crashStatus.textContent = error.message; }
  }

  async function refresh() {
    $('refresh-errors').disabled = true;
    try { await Promise.all([refreshLogs(), refreshCrashes()]); }
    finally { $('refresh-errors').disabled = false; }
  }
  file.onchange = loadLog;
  severity.onchange = search.oninput = render;
  reports.onchange = showReport;
  $('refresh-errors').onclick = refresh;
  refresh();
}
setupErrors();
