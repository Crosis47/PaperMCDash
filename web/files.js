function setupFileManager() {
  const panel = $('files-panel');
  const status = $('files-status');
  const rootSelect = $('file-root');
  const preview = $('file-preview');
  const editor = $('file-yaml');
  const previewStatus = $('file-preview-status');
  const save = $('file-save');
  const upload = $('file-upload');
  const replace = $('file-replace');
  const size = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });
  let roots = [];
  let canWrite = false;
  let location = { root: '', path: '' };
  let listLoad;
  let previewLoad;
  let activeFile;
  let uploading = false;

  function api(action, target) {
    return `/api/files/${action}?${new URLSearchParams(target)}`;
  }

  function label(target) {
    return target.path ? `${target.root}/${target.path}` : target.root;
  }

  // A textarea normalizes line endings. Reuse the original separators around edits.
  function yamlText(file, value) {
    const lines = value.split('\n');
    const oldLines = file.initial.split('\n');
    let first = 0;
    while (first < Math.min(lines.length, oldLines.length) && lines[first] === oldLines[first]) first++;
    let last = lines.length - 1;
    let oldLast = oldLines.length - 1;
    while (last >= first && oldLast >= first && lines[last] === oldLines[oldLast]) {
      last--;
      oldLast--;
    }
    return lines.map((line, index) => {
      if (index === lines.length - 1) return line;
      const oldIndex = index > last ? index + oldLast - last : index;
      const separator = index > last || oldIndex <= oldLast ? file.endings[oldIndex] : undefined;
      return line + (separator || file.endings[0] || '\n');
    }).join('');
  }

  function readableSize(bytes) {
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    let unit = 0;
    while (bytes >= 1024 && unit < units.length - 1) {
      bytes /= 1024;
      unit++;
    }
    return `${size.format(bytes)} ${units[unit]}`;
  }

  function button(text, action, className = '') {
    const control = element('button', text, className);
    control.type = 'button';
    control.addEventListener('click', action);
    return control;
  }

  function downloadLink(target) {
    const download = element('a', 'Download', 'table-action');
    download.href = api('download', target);
    download.setAttribute('aria-label', `Download ${target.path.split('/').at(-1)}`);
    return download;
  }

  function renderPath(target) {
    const pathname = $('file-path');
    pathname.replaceChildren();
    const segments = target.path ? target.path.split('/') : [];
    [target.root, ...segments].forEach((name, index) => {
      if (index) pathname.append(element('span', '/', 'file-path-separator'));
      if (index === segments.length) {
        const current = element('span', name);
        current.setAttribute('aria-current', 'location');
        pathname.append(current);
      } else {
        pathname.append(button(name, () => browse({ root: target.root, path: segments.slice(0, index).join('/') }, true), 'file-name'));
      }
    });
  }

  function renderEntries(entries, target) {
    const rows = entries.map((entry) => {
      const item = { root: target.root, path: [target.path, entry.name].filter(Boolean).join('/') };
      const open = entry.directory ? () => browse(item, true) : () => openPreview(item);
      const name = button(entry.name, open, 'file-name');
      if (entry.directory) name.setAttribute('aria-label', `Open folder ${entry.name}`);
      const heading = element('td');
      heading.append(name);
      const actions = element('td');
      if (!entry.directory) actions.append(downloadLink(item));
      const row = element('tr');
      row.append(heading, element('td', entry.directory ? '—' : readableSize(entry.size)),
        element('td', date.format(new Date(entry.modified))), actions);
      return row;
    });
    $('file-rows').replaceChildren(...rows);
    $('files-table').hidden = !rows.length;
    $('files-empty').textContent = 'This folder is empty.';
    $('files-empty').hidden = !!rows.length;
  }

  async function browse(target, navigate = false, message = '') {
    listLoad?.abort();
    const load = new AbortController();
    listLoad = load;
    location = target;
    rootSelect.value = target.root;
    if (navigate) history.pushState(null, '', `/files?${new URLSearchParams(target)}`);
    renderPath(target);
    $('files-table').hidden = true;
    $('files-empty').hidden = true;
    $('file-upload-label').hidden = true;
    status.textContent = 'Loading folder…';
    try {
      const entries = await request(api('list', target), { signal: load.signal });
      if (load.signal.aborted) return;
      renderEntries(entries, target);
      $('file-upload-label').hidden = !canWrite;
      status.textContent = message;
    } catch (error) {
      if (!load.signal.aborted) status.textContent = error.message;
    }
  }

  function browseFromURL() {
    const query = new URLSearchParams(window.location.search);
    const selected = query.get('root');
    const root = roots.includes(selected) ? selected : roots[0];
    if (root) browse({ root, path: root === selected ? query.get('path') || '' : '' });
  }

  async function loadAccess() {
    try {
      const access = await request('/api/files');
      roots = access.roots;
      canWrite = access.canWrite;
      $('files-login').hidden = !access.loginEnabled || canWrite;
      $('files-logout').hidden = !access.loginEnabled || !canWrite;
      panel.hidden = !roots.length;
      rootSelect.replaceChildren(...roots.map((root) => {
        const option = element('option', root);
        option.value = root;
        return option;
      }));
      if (roots.length) browseFromURL();
      else if (!access.configured) status.textContent = 'Set PPU_FILE_ROOTS to choose which folders appear here.';
      else status.textContent = 'File access requires a local connection, dashboard password, or admin sign-in.';
      if (new URLSearchParams(window.location.search).has('auth')) {
        const message = element('p', 'Admin sign-in failed or this account has no file access.', 'notice');
        message.setAttribute('role', 'alert');
        status.before(message);
        history.replaceState(null, '', '/files');
      }
    } catch (error) {
      status.textContent = error.message;
    }
  }

  async function openPreview(target) {
    previewLoad?.abort();
    const load = new AbortController();
    previewLoad = load;
    activeFile = null;
    $('file-preview-title').textContent = target.path.split('/').at(-1);
    $('file-preview-path').textContent = label(target);
    $('file-download').href = api('download', target);
    $('file-text').hidden = true;
    editor.hidden = true;
    editor.readOnly = false;
    save.hidden = true;
    $('file-reload').hidden = true;
    previewStatus.textContent = 'Loading preview…';
    if (!preview.open) preview.showModal();
    try {
      const data = await request(api('preview', target), { signal: load.signal });
      if (load.signal.aborted) return;
      if (data.editable && canWrite) {
        editor.value = data.text;
        editor.hidden = false;
        activeFile = { target, version: data.version, initial: editor.value, endings: data.text.match(/\r\n|\r|\n/g) || [] };
        save.disabled = true;
        save.hidden = false;
      } else {
        $('file-text').textContent = data.text;
        $('file-text').hidden = false;
      }
      previewStatus.textContent = data.truncated ? 'Showing the first 1 MiB. Download the file for the full contents.' : '';
    } catch (error) {
      if (!load.signal.aborted) previewStatus.textContent = error.message;
    }
  }

  editor.addEventListener('input', () => {
    save.disabled = !activeFile || editor.value === activeFile.initial;
  });
  preview.addEventListener('close', () => previewLoad?.abort());
  $('file-reload').addEventListener('click', () => openPreview(activeFile.target));
  save.addEventListener('click', async () => {
    const file = activeFile;
    if (!file || save.disabled) return;
    save.disabled = true;
    editor.readOnly = true;
    const signal = previewLoad.signal;
    const text = yamlText(file, editor.value);
    previewStatus.textContent = 'Saving YAML…';
    try {
      const response = await dashboardFetch(api('yaml', file.target), {
        method: 'PUT', signal,
        headers: { 'Content-Type': 'text/plain; charset=utf-8', 'If-Match': `"${file.version}"` },
        body: text,
      });
      const result = await response.json();
      if (signal.aborted) return;
      if (!response.ok) {
        $('file-reload').hidden = response.status !== 409;
        throw new Error(result.error);
      }
      file.version = result.version;
      file.initial = editor.value;
      file.endings = text.match(/\r\n|\r|\n/g) || [];
      $('file-reload').hidden = true;
      previewStatus.textContent = 'YAML saved.';
      browse(location);
    } catch (error) {
      if (!signal.aborted) previewStatus.textContent = error.message;
    } finally {
      if (!signal.aborted) {
        editor.readOnly = false;
        save.disabled = editor.value === file.initial;
      }
    }
  });

  function confirmReplacement(target, conflict, changed) {
    $('file-replace-path').textContent = label(target);
    $('file-replace-change').hidden = !changed;
    $('file-replace-details').textContent = `Existing file · ${readableSize(conflict.size)} · Modified ${date.format(new Date(conflict.modified))}`;
    replace.returnValue = 'cancel';
    replace.showModal();
    return new Promise((resolve) => {
      replace.addEventListener('close', () => resolve(replace.returnValue === 'replace'), { once: true });
    });
  }

  upload.addEventListener('change', async () => {
    const [file] = upload.files;
    upload.value = '';
    if (!file || uploading) return;
    if (file.size > 64 * 1024 * 1024) {
      status.textContent = 'Uploads are limited to 64 MiB.';
      return;
    }
    const folder = location;
    const target = { root: folder.root, path: [folder.path, file.name].filter(Boolean).join('/') };
    uploading = true;
    upload.disabled = true;
    try {
      const headers = { 'Content-Type': 'application/octet-stream' };
      for (;;) {
        status.textContent = `Uploading ${label(target)}…`;
        const response = await dashboardFetch(api('upload', target), { method: 'PUT', headers, body: file });
        const result = await response.json();
        if (response.ok) {
          const message = `Uploaded ${label(target)}.`;
          if (folder === location) await browse(folder, false, message);
          else status.textContent = message;
          break;
        }
        if (response.status !== 409 || !result.conflict) throw new Error(result.error);
        if (!await confirmReplacement(target, result.conflict, Boolean(headers['If-Match']))) {
          status.textContent = 'Upload canceled.';
          break;
        }
        headers['If-Match'] = `"${result.version}"`;
      }
    } catch (error) {
      status.textContent = error.message;
    } finally {
      uploading = false;
      upload.disabled = false;
    }
  });

  rootSelect.addEventListener('change', () => browse({ root: rootSelect.value, path: '' }, true));
  $('files-refresh').addEventListener('click', () => browse(location));
  $('files-logout').addEventListener('click', async () => {
    try {
      await request('/api/files/logout', { method: 'POST' });
      await loadAccess();
    } catch (error) {
      status.textContent = error.message;
    }
  });
  window.addEventListener('popstate', browseFromURL);
  loadAccess();
}
