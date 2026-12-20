function setupFileManager(refreshSidebar) {
  const panel = $('files-panel');
  const status = $('files-status');
  const folderList = $('file-root');
  const search = $('files-search');
  const folderDialog = $('folder-dialog');
  const folderName = $('folder-name');
  const rows = $('file-rows');
  const open = $('files-open');
  const download = $('files-download');
  const saveLocal = $('files-save-as');
  saveLocal.hidden = !window.showSaveFilePicker;
  const menu = $('file-menu');
  const deletion = $('file-delete');
  const details = $('file-details');
  let clipboard;
  let renaming;
  let deleting;
  const preview = $('file-preview');
  const editorHost = $('file-yaml');
  const syntaxStatus = $('file-yaml-syntax');
  const previewStatus = $('file-preview-status');
  const save = $('file-save');
  const upload = $('file-upload');
  const replace = $('file-replace');
  const size = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });
  const names = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
  const folders = new Map();
  const expanded = new Set();
  const pendingFolders = new Map();
  const navigationID = crypto.randomUUID?.() || String(Date.now());
  let navigationIndex = 0;
  let navigationEnd = 0;
  let roots = [];
  let canWrite = false;
  let location = { root: '', path: '' };
  let entries = [];
  let selected;
  let sortBy = 'name';
  let sortDirection = 1;
  let listLoad;
  let previewLoad;
  let activeFile;
  let editor;
  let syntaxTimer;
  let syntaxRequest;
  let uploading = false;
  const dropFolders = new WeakMap();
  let highlighted;
  let dragged;

  function api(action, target) {
    return `/api/files/${action}?${new URLSearchParams(target)}`;
  }

  function label(target) {
    return target.path ? `${target.root}/${target.path}` : target.root;
  }

  // CodeMirror normalizes line endings. Reuse the original separators around edits.
  function editorText(file, value) {
    if (file.restoreText !== undefined) return file.restoreText;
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

  function address(target) {
    return `/files?${new URLSearchParams(target)}`;
  }

  function parentPath(path) {
    return path.slice(0, Math.max(0, path.lastIndexOf('/')));
  }

  function childPath(path, name) {
    return path ? `${path}/${name}` : name;
  }

  function fileIcon(directory) {
    const icon = element('span', '', `explorer-icon ${directory ? 'folder-icon' : 'document-icon'}`);
    icon.setAttribute('aria-hidden', 'true');
    return icon;
  }

  function renderNavigation(target) {
    $('files-back').disabled = navigationIndex === 0;
    $('files-forward').disabled = navigationIndex === navigationEnd;
    $('files-up').disabled = !target.path;
  }

  function rememberFolders(target, items) {
    const key = label(target);
    pendingFolders.get(key)?.abort();
    pendingFolders.delete(key);
    folders.set(key, items.filter((entry) => entry.directory).map((entry) => entry.name));
  }

  async function toggleBranch(target) {
    const key = label(target);
    if (expanded.has(key)) {
      expanded.delete(key);
      pendingFolders.get(key)?.abort();
      pendingFolders.delete(key);
      renderFolders(location);
      return;
    }
    expanded.add(key);
    const load = new AbortController();
    pendingFolders.set(key, load);
    renderFolders(location);
    try {
      const items = await request(api('list', target), { signal: load.signal });
      if (load.signal.aborted) return;
      rememberFolders(target, items);
    } catch (error) {
      if (load.signal.aborted) return;
      pendingFolders.delete(key);
      expanded.delete(key);
      status.textContent = `${key} · ${error.message}`;
    }
    renderFolders(location);
  }

  function renderFolders(target) {
    const trail = target.path ? target.path.split('/') : [];
    function branch(root, path, name, depth) {
      const item = element('li');
      const key = label({ root, path });
      const current = root === target.root && path === target.path;
      const line = element('div', '', 'folder-line');
      dropFolders.set(line, { root, path });
      const toggle = button(pendingFolders.has(key) ? '…' : '›', () => toggleBranch({ root, path }), 'folder-toggle');
      toggle.dataset.branch = key;
      toggle.setAttribute('aria-expanded', String(expanded.has(key)));
      toggle.setAttribute('aria-label', `${expanded.has(key) ? 'Collapse' : 'Expand'} ${name}`);
      const folder = element('a', '', 'file-folder');
      folder.href = address({ root, path });
      folder.append(fileIcon(true), element('span', name));
      if (current) folder.setAttribute('aria-current', 'location');
      folder.addEventListener('click', (event) => {
        if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        $('files-folders-toggle').setAttribute('aria-expanded', 'false');
        if (!current) browse({ root, path }, true);
        if ($('files-folders-toggle').getClientRects().length) $('files-folders-toggle').focus();
        else folderList.querySelector('[aria-current="location"]')?.focus();
      });
      line.append(toggle, folder);
      item.append(line);
      if (!expanded.has(key)) return item;
      const children = new Set(folders.get(key) || []);
      const ancestor = root === target.root && (!path || target.path.startsWith(path + '/'));
      if (ancestor && trail[depth]) children.add(trail[depth]);
      if (!children.size && folders.has(key) && !pendingFolders.has(key)) {
        toggle.setAttribute('aria-label', `No subfolders in ${name}`);
        toggle.textContent = '·';
      }
      if (children.size) {
        const list = element('ul');
        for (const child of [...children].sort(names.compare)) {
          list.append(branch(root, childPath(path, child), child, depth + 1));
        }
        item.append(list);
      }
      return item;
    }
    const focused = folderList.contains(document.activeElement) && document.activeElement;
    folderList.replaceChildren(...roots.map((root) => branch(root, '', root, 0)));
    if (focused) {
      const controls = folderList.querySelectorAll('a, button');
      [...controls].find((control) => focused.href ? control.href === focused.href :
        control.dataset.branch === focused.dataset.branch)?.focus({ preventScroll: true });
    }
  }

  function renderPath(target) {
    const pathname = $('file-path');
    pathname.replaceChildren();
    const segments = target.path ? target.path.split('/') : [];
    dropFolders.set($('files-up'), { root: target.root, path: parentPath(target.path) });
    [target.root, ...segments].forEach((name, index) => {
      if (index) {
        const separator = element('span', '›', 'file-path-separator');
        separator.setAttribute('aria-hidden', 'true');
        pathname.append(separator);
      }
      if (index === segments.length) {
        const current = element('span', name);
        current.setAttribute('aria-current', 'location');
        current.tabIndex = -1;
        pathname.append(current);
      } else {
        const ancestor = { root: target.root, path: segments.slice(0, index).join('/') };
        const crumb = button(name, () => {
          browse(ancestor, true);
          pathname.querySelector('[aria-current]').focus();
        }, 'file-crumb');
        dropFolders.set(crumb, ancestor);
        pathname.append(crumb);
      }
    });
    pathname.scrollLeft = pathname.scrollWidth;
  }

  function fileType(entry) {
    if (entry.directory) return 'File folder';
    const dot = entry.name.lastIndexOf('.');
    return dot > 0 && dot < entry.name.length - 1 ? `${entry.name.slice(dot + 1).toUpperCase()} file` : 'File';
  }

  function select(entry) {
    selected = entry;
    for (const row of rows.rows) {
      const control = row.querySelector('button');
      const current = control.dataset.name === selected?.name;
      control.setAttribute('aria-pressed', String(current));
      control.tabIndex = current || (!selected && row.rowIndex === 1) ? 0 : -1;
    }
    open.disabled = !selected;
    $('files-delete').hidden = !canWrite || search.disabled;
    $('files-delete').disabled = !selected;
    $('files-paste').hidden = !canWrite || !clipboard || search.disabled;
    open.textContent = selected?.directory ? 'Open folder' : 'Preview';
    const downloadable = selected && !selected.directory;
    saveLocal.disabled = !downloadable;
    if (downloadable) download.href = api('download', { root: location.root, path: childPath(location.path, selected.name) });
    else download.removeAttribute('href');
    download.setAttribute('aria-disabled', String(!downloadable));
    $('files-selection').textContent = selected ? `1 selected${downloadable ? ` · ${readableSize(selected.size)}` : ''}` : '';
  }

  function openSelected() {
    if (!selected) return;
    const target = { root: location.root, path: childPath(location.path, selected.name) };
    if (selected.directory) {
      browse(target, true);
      $('file-path').querySelector('[aria-current]').focus();
    } else openPreview(target);
  }

  function renderEntries() {
    menu.hidePopover();
    const comparisons = {
      name: (a, b) => names.compare(a.name, b.name),
      type: (a, b) => names.compare(fileType(a), fileType(b)),
      modified: (a, b) => new Date(a.modified) - new Date(b.modified),
      size: (a, b) => a.size - b.size,
    };
    const query = search.value.trim().toLowerCase();
    const ordered = entries.filter((entry) => entry.name.toLowerCase().includes(query)).sort((a, b) => {
      if (a.directory !== b.directory) return a.directory ? -1 : 1;
      return sortDirection * comparisons[sortBy](a, b) || comparisons.name(a, b);
    });
    const fragment = document.createDocumentFragment();
    for (const entry of ordered) {
      const name = button('', (event) => {
        select(entry);
        if (event.detail === 0) openSelected();
      }, 'file-name');
      name.dataset.name = entry.name;
      name.append(fileIcon(entry.directory), element('span', entry.name));
      const heading = element('td');
      heading.append(name);
      const row = element('tr');
      const target = { root: location.root, path: childPath(location.path, entry.name) };
      if (entry.directory) dropFolders.set(row, target);
      if (canWrite || !entry.directory) {
        row.draggable = true;
        name.draggable = true;
        name.title = canWrite ? 'Drag onto a folder to move' : 'Drag to Download or to your desktop in supported browsers';
        row.addEventListener('dragstart', event => startDrag(event, entry));
        row.addEventListener('dragend', endDrag);
      }
      row.addEventListener('click', (event) => {
        if (!name.contains(event.target)) {
          select(entry);
          name.focus();
        }
      });
      row.addEventListener('dblclick', () => { select(entry); openSelected(); });
      row.append(heading, element('td', date.format(new Date(entry.modified))),
        element('td', fileType(entry)), element('td', entry.directory ? '' : readableSize(entry.size)));
      fragment.append(row);
    }
    rows.replaceChildren(fragment);
    select(ordered.includes(selected) ? selected : undefined);
    if (search.disabled) return;
    const count = number.format(ordered.length);
    $('files-count').textContent = query ? `${count} of ${number.format(entries.length)}` :
      `${count} ${entries.length === 1 ? 'item' : 'items'}`;
    $('files-empty').textContent = query ? 'No matching files or folders.' :
      canWrite ? 'This folder is empty. Drop files here to upload.' : 'This folder is empty.';
    $('files-empty').hidden = !!ordered.length;
  }

  async function browse(target, navigate = false, message = '') {
    const sameFolder = target.root === location.root && target.path === location.path;
    if (navigate && sameFolder) return;
    listLoad?.abort();
    const load = new AbortController();
    listLoad = load;
    deferredEntries = undefined;
    location = target;
    livePage.start({root:target.root, path:target.path});
    search.disabled = true;
    if (!sameFolder) {
      search.value = '';
      $('files-table').scrollTop = 0;
    }
    const previous = sameFolder ? selected?.name : undefined;
    if (navigate) {
      navigationIndex++;
      navigationEnd = navigationIndex;
      history.pushState({ navigationID, navigationIndex }, '', address(target));
    }
    renderNavigation(target);
    renderPath(target);
    renderFolders(target);
    entries = [];
    selected = undefined;
    renderEntries();
    $('files-count').textContent = '';
    $('files-empty').textContent = 'Loading folder…';
    $('files-empty').hidden = false;
    $('file-upload-label').hidden = true;
    $('files-new').hidden = true;
    status.textContent = '';
    try {
      const result = await request(api('list', target), { signal: load.signal });
      if (load.signal.aborted) return;
      entries = result;
      selected = entries.find((entry) => entry.name === previous);
      if (!sameFolder) {
        expanded.add(target.root);
        let path = target.path;
        while (path) {
          expanded.add(label({ root: target.root, path }));
          path = parentPath(path);
        }
      }
      rememberFolders(target, entries);
      renderFolders(target);
      search.disabled = false;
      renderEntries();
      $('file-upload-label').hidden = !canWrite;
      $('files-new').hidden = !canWrite;
      status.textContent = message;
    } catch (error) {
      if (!load.signal.aborted) $('files-empty').textContent = error.message;
    }
  }

  let deferredEntries;
  function reconcile(result) {
    if (search.disabled || panel.hidden) return;
    if (dragged || uploading || pasting || menu.matches(':popover-open')) {
      deferredEntries = {location, result};
      return;
    }
    if (JSON.stringify(result) === JSON.stringify(entries)) return;
    if (activeFile && !activeFile.saving && preview.open) {
      const current = activeFile.target;
      const matches = entry => current.root === location.root && current.path === childPath(location.path, entry.name);
      const previous = entries.find(matches);
      if (previous && result.find(matches)?.revision !== previous.revision) {
        previewStatus.textContent = 'File changed outside this editor. Your edits are preserved. Reload to read the current file.';
        $('file-reload').hidden = false;
      }
    }
    const focused = rows.contains(document.activeElement) && document.activeElement.dataset.name;
    entries = result;
    selected = entries.find(entry => entry.name === selected?.name);
    rememberFolders(location, entries);
    renderFolders(location);
    renderEntries();
    if (focused) [...rows.querySelectorAll('button')].find(b => b.dataset.name === focused)?.focus({preventScroll:true});
  }
  function applyDeferred() {
    const change = deferredEntries;
    deferredEntries = undefined;
    if (change?.location === location) reconcile(change.result);
  }
  menu.addEventListener('toggle', applyDeferred);
  document.addEventListener('dragend', applyDeferred);
  let snapshot;
  livePage.on('folder', change => {
    if (change.unavailable) { status.textContent = 'Folder unavailable. Waiting for it to return…'; return; }
    if (status.textContent.startsWith('Folder unavailable.')) status.textContent = '';
    if (change.reset) snapshot = new Map();
    for (const name of change.removed || []) snapshot.delete(name);
    for (const entry of change.entries) snapshot.set(entry.name, entry);
    reconcile([...snapshot.values()]);
  });
  livePage.watch('fileFallback', async () => {
    if (livePage.streaming || !location.root || search.disabled || panel.hidden) return;
    const target = location;
    const result = await request(api('list', target));
    if (target === location && !livePage.streaming) reconcile(result);
  }, 5000);

  function browseFromURL() {
    const query = new URLSearchParams(window.location.search);
    const selected = query.get('root');
    const root = roots.includes(selected) ? selected : roots[0];
    if (root) browse({ root, path: root === selected ? query.get('path') || '' : '' });
  }

  function stopSyntaxCheck() {
    clearTimeout(syntaxTimer);
    syntaxRequest?.abort();
  }

  function showSyntax(message, state) {
    syntaxStatus.textContent = message;
    syntaxStatus.dataset.state = state;
  }

  const format = $('file-format');
  const versions = $('file-versions');
  const compare = $('file-compare');
  const nonce = $('yaml-editor-script').nonce;
  let diff;

  function dirty() {
    return activeFile && (editor.text() !== activeFile.initial || activeFile.restoreText !== undefined);
  }

  function updateSaveButton() {
    const changed = dirty();
    save.disabled = !changed || activeFile.saving || activeFile.invalid;
    compare.disabled = !changed || activeFile.saving;
    format.disabled = !activeFile || activeFile.saving || !!diff;
    versions.disabled = !activeFile || activeFile.saving || !!diff || versions.options.length < 2;
    $('file-preview-close').disabled = !!activeFile?.saving;
    $('file-preview-title').textContent = (changed ? '• ' : '') + activeFile.target.path.split('/').at(-1);
  }

  function checkSyntax(file, value) {
    stopSyntaxCheck();
    file.invalid = false;
    previewStatus.textContent = '';
    const checked = !['text', 'markdown'].includes(format.value);
    syntaxStatus.hidden = !checked;
    updateSaveButton();
    if (!checked) return;
    const language = format.selectedOptions[0].textContent;
    showSyntax('Checking syntax…', 'checking');
    syntaxTimer = setTimeout(async () => {
      const controller = new AbortController();
      syntaxRequest = controller;
      try {
        const result = await request(api('validate', { ...file.target, format: format.value }), {
          method: 'POST', signal: controller.signal,
          headers: { 'Content-Type': 'text/plain; charset=utf-8' },
          body: editorText(file, value),
        });
        if (controller.signal.aborted) return;
        file.invalid = !result.valid;
        const line = Number(/\bline (\d+)\b/.exec(result.error)?.[1]);
        editor.setError(result.error || '', line);
        if (result.valid) showSyntax(`${language} syntax is valid.`, 'valid');
        else showSyntax(result.error, 'invalid');
      } catch (error) {
        if (!controller.signal.aborted) showSyntax(error.message, 'unavailable');
      } finally {
        if (!controller.signal.aborted) updateSaveButton();
      }
    }, 380);
  }

  function endReview() {
    diff?.destroy();
    diff = undefined;
    $('file-review').hidden = true;
    editorHost.hidden = false;
    $('file-find').disabled = false;
    compare.textContent = 'Review changes';
  }

  function showReview() {
    editorHost.hidden = true;
    $('file-review').hidden = false;
    $('file-find').disabled = true;
    compare.textContent = 'Back to editor';
    diff = dashboardYAML.compare({
      parent: $('file-diff'), original: activeFile.initial, draft: editor.text(), nonce, format: format.value,
    });
    updateSaveButton();
  }

  compare.addEventListener('click', () => {
    if (!diff) return showReview();
    endReview();
    updateSaveButton();
  });

  function closeEditor() {
    window.fileAssistant?.close();
    stopSyntaxCheck();
    endReview();
    editor?.destroy();
    editor = undefined;
    activeFile = null;
  }

  function discardAllowed() {
    return !activeFile?.saving && (!dirty() || window.confirm('Discard unsaved changes?'));
  }

  function expandPreview(expand) {
    preview.classList.toggle('expanded', expand);
    $('file-fullscreen').textContent = expand ? 'Exit full screen' : 'Full screen';
    $('file-fullscreen').setAttribute('aria-pressed', String(expand));
  }

  $('file-fullscreen').addEventListener('click', () => expandPreview(!preview.classList.contains('expanded')));
  $('file-find').addEventListener('click', () => editor.find());
  $('file-preview-close').addEventListener('click', () => {
    if (discardAllowed()) preview.close();
  });
  preview.addEventListener('cancel', (event) => {
    if (!discardAllowed()) event.preventDefault();
  });
  window.addEventListener('beforeunload', (event) => {
    if (!dirty()) return;
    event.preventDefault();
    event.returnValue = true;
  });
  preview.addEventListener('keydown', (event) => {
    if (!event.ctrlKey && !event.metaKey) return;
    if (event.key.toLowerCase() === 's' && activeFile) {
      event.preventDefault();
      save.click();
    }
    if (event.key.toLowerCase() === 'f' && editor && !diff) {
      event.preventDefault();
      editor.find();
    }
  }, true);

  format.addEventListener('change', () => {
    editor.setFormat(format.value);
    editor.setError('');
    checkSyntax(activeFile, editor.text());
  });

  async function loadVersions(file) {
    versions.replaceChildren(new Option('No backups yet', ''));
    versions.disabled = true;
    try {
      const history = await request(api('versions', file.target), { signal: previewLoad.signal });
      if (activeFile !== file || !history.length) return;
      versions.options[0].text = 'Restore backup…';
      for (const backup of history) {
        const when = new Date(backup.saved).toLocaleString();
        versions.add(new Option(`#${backup.id} · ${when} · ${readableSize(backup.size)}`, backup.id));
      }
      updateSaveButton();
    } catch (error) {
      if (activeFile === file) versions.options[0].text = 'Backups unavailable';
    }
  }

  versions.addEventListener('change', async () => {
    const file = activeFile;
    const id = versions.value;
    versions.value = '';
    if (!id) return;
    versions.disabled = true;
    try {
      const backup = await request(api('versions', { ...file.target, id }), { signal: previewLoad.signal });
      if (file !== activeFile || file.saving || diff || !discardAllowed()) return;
      if (backup.text === file.original) {
        previewStatus.textContent = 'This backup matches the open file.';
        return;
      }
      editor.replace(backup.text);
      file.restoreText = backup.text;
      checkSyntax(file, editor.text());
      showReview();
      previewStatus.textContent = `Reviewing backup #${id}. Save to restore it.`;
    } catch (error) {
      if (file === activeFile) previewStatus.textContent = error.message;
    } finally {
      if (file === activeFile) updateSaveButton();
    }
  });

  async function loadAccess() {
    clipboard = undefined;
    try {
      const access = await request('/api/files');
      roots = access.roots;
      canWrite = access.canWrite;
      $('files-login').hidden = !access.loginEnabled || canWrite;
      $('files-logout').hidden = !access.loginEnabled || !canWrite;
      panel.hidden = !roots.length;
      if (roots.length) browseFromURL();
      else {
        // Without a folder there is no live connection to start the sidebar watch.
        refreshSidebar();
        status.textContent = access.configured
          ? 'File access requires a local connection, dashboard password, or admin sign-in.'
          : 'Set PPU_FILE_ROOTS to choose which folders appear here.';
      }
      if (new URLSearchParams(window.location.search).has('auth')) {
        const message = element('p', 'Admin sign-in failed or this account has no file access.', 'notice');
        message.setAttribute('role', 'alert');
        status.before(message);
        history.replaceState(history.state, '', '/files');
      }
    } catch (error) {
      refreshSidebar();
      status.textContent = error.message;
    }
  }

  async function openPreview(target) {
    previewLoad?.abort();
    const load = new AbortController();
    previewLoad = load;
    closeEditor();
    $('file-preview-title').textContent = target.path.split('/').at(-1);
    $('file-preview-path').textContent = label(target);
    $('file-download').href = api('download', target);
    $('file-text').hidden = true;
    editorHost.hidden = true;
    $('editor-tools').hidden = true;
    syntaxStatus.hidden = true;
    save.hidden = true;
    $('file-reload').hidden = true;
    previewStatus.textContent = 'Loading preview…';
    if (!preview.open) preview.showModal();
    try {
      const data = await request(api('preview', target), { signal: load.signal });
      if (load.signal.aborted) return;
      if (data.format && window.dashboardYAML) {
        const editable = data.editable && canWrite;
        editorHost.hidden = false;
        $('editor-tools').hidden = false;
        format.value = data.format;
        format.disabled = !editable;
        versions.hidden = compare.hidden = save.hidden = !editable;
        $('file-find').textContent = editable ? 'Find and replace' : 'Find';
        editor = dashboardYAML.createEditor({
          parent: editorHost, text: data.text, nonce, editable, format: data.format,
          onChange(value) {
            activeFile.restoreText = undefined;
            checkSyntax(activeFile, value);
          },
        });
        if (editable) {
          activeFile = { target, version: data.version, original: data.text, initial: editor.text(),
            endings: data.text.match(/\r\n|\r|\n/g) || [] };
          window.fileAssistant?.bind(editor, (draft, replacement) => {
            if (!activeFile || activeFile.saving || editor.text() !== draft) return false;
            endReview();
            editor.replace(replacement);
            showReview();
            return true;
          });
          loadVersions(activeFile);
          checkSyntax(activeFile, activeFile.initial);
        }
      } else {
        $('file-text').textContent = data.text;
        $('file-text').hidden = false;
      }
      previewStatus.textContent = data.truncated ? 'Showing the first 1 MiB. Download the file for the full contents.' : '';
    } catch (error) {
      if (!load.signal.aborted) previewStatus.textContent = error.message;
    }
  }

  preview.addEventListener('close', () => {
    previewLoad?.abort();
    closeEditor();
    expandPreview(false);
    if (document.activeElement === document.body && selected) {
      rows.querySelector('[aria-pressed="true"]')?.focus();
    }
  });
  $('file-reload').addEventListener('click', () => {
    if (discardAllowed()) openPreview(activeFile.target);
  });
  save.addEventListener('click', async () => {
    const file = activeFile;
    if (!file || save.disabled) return;
    file.saving = true;
    updateSaveButton();
    editor.setReadOnly(true);
    const signal = previewLoad.signal;
    const text = editorText(file, editor.text());
    previewStatus.textContent = 'Saving…';
    try {
      const response = await dashboardFetch(api('edit', { ...file.target, format: format.value }), {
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
      file.initial = editor.text();
      file.original = text;
      file.restoreText = undefined;
      file.endings = text.match(/\r\n|\r|\n/g) || [];
      endReview();
      loadVersions(file);
      $('file-reload').hidden = true;
      previewStatus.textContent = 'File saved.';
      browse(location);
    } catch (error) {
      if (!signal.aborted) previewStatus.textContent = error.message;
    } finally {
      if (!signal.aborted) {
        file.saving = false;
        editor.setReadOnly(false);
        updateSaveButton();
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

  function highlight(control) {
    if (highlighted === control) return;
    highlighted?.classList.remove('file-drop-target');
    highlighted = control;
    highlighted?.classList.add('file-drop-target');
  }

  // Keep native link data out of the transfer so Explorer gets a file, not a shortcut.
  function startDrag(event, entry) {
    if (!entry || (entry.directory && !canWrite)) return;
    select(entry);
    dragged = item(entry);
    event.dataTransfer.clearData();
    if (entry.directory) {
      event.dataTransfer.effectAllowed = 'move';
      event.dataTransfer.setData('application/x-papermcdash-folder', 'folder');
    } else {
      dragged.url = download.href;
      event.dataTransfer.effectAllowed = canWrite ? 'copyMove' : 'copy';
      event.dataTransfer.setData('DownloadURL', `application/octet-stream:${entry.name}:${dragged.url}`);
    }
  }

  function endDrag(event) {
    if (dragged && event.dataTransfer.dropEffect === 'none') {
      status.textContent = canWrite ? 'Drop onto another folder in the same root to move.' :
        'If the drop failed, use Download.';
    }
    finishDrag();
  }
  download.addEventListener('dragstart', event => startDrag(event, selected));
  download.addEventListener('dragend', endDrag);
  saveLocal.addEventListener('click', saveAs);

  function finishDrag() {
    highlight(null);
    dragged = null;
  }

  function uploadDestination(event) {
    if (!canWrite || uploading || search.disabled || panel.hidden) return;
    const control = event.target.closest('.folder-line, #file-rows tr');
    if (dropFolders.has(control)) return control;
    return event.target.closest('#file-details, #file-upload-label');
  }

  function dragDestination(event) {
    if (dragged.url) {
      const control = event.target.closest('#files-download, #files-save-as');
      if (control) return control;
    }
    if (!canWrite || uploading || pasting || search.disabled || panel.hidden) return;
    const control = event.target.closest('.folder-line, #file-rows tr, .file-crumb, #files-up');
    const dest = dropFolders.get(control);
    if (!dest || dest.root !== dragged.root || dest.path === dragged.folder.path) return;
    if (dragged.entry.directory && (dest.path === dragged.path || dest.path.startsWith(dragged.path + '/'))) return;
    return control;
  }

  document.addEventListener('dragover', (event) => {
    if (!dragged && !event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    const control = dragged ? dragDestination(event) : uploadDestination(event);
    highlight(control);
    event.dataTransfer.dropEffect = !control ? 'none' : dragged && dropFolders.has(control) ? 'move' : 'copy';
  });

  document.addEventListener('dragleave', (event) => {
    if (!panel.contains(event.relatedTarget)) highlight(null);
  });

  document.addEventListener('drop', (event) => {
    if (!dragged && !event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    const source = dragged;
    const control = source ? dragDestination(event) : uploadDestination(event);
    finishDrag();
    if (!control) return;
    if (source) {
      if (dropFolders.has(control)) {
        moveEntry(source, dropFolders.get(control));
      } else if (control === saveLocal) {
        saveAs();
      } else if (control === download) {
        download.href = source.url;
        download.click();
        select(selected);
      }
      return;
    }
    const transfer = event.dataTransfer;
    if ([...transfer.items].some(item => item.webkitGetAsEntry?.()?.isDirectory)) {
      status.textContent = 'Drop individual files instead of folders. Nothing was uploaded.';
      return;
    }
    uploadFiles([...transfer.files], dropFolders.get(control) || location);
  });

  upload.addEventListener('change', () => {
    const files = [...upload.files];
    upload.value = '';
    uploadFiles(files, location);
  });

  async function uploadFile(file, folder) {
    if (file.size > 64 * 1024 * 1024) throw new Error('Uploads are limited to 64 MiB per file.');
    const target = { root: folder.root, path: childPath(folder.path, file.name) };
    const headers = { 'Content-Type': 'application/octet-stream' };
    for (;;) {
      const response = await dashboardFetch(api('upload', target), { method: 'PUT', headers, body: file });
      const result = await response.json();
      if (response.ok) return true;
      if (response.status !== 409 || !result.conflict) throw new Error(result.error);
      if (!await confirmReplacement(target, result.conflict, Boolean(headers['If-Match']))) return false;
      headers['If-Match'] = `"${result.version}"`;
    }
  }

  async function uploadFiles(files, folder) {
    if (!files.length || uploading || !canWrite || search.disabled) return;
    uploading = true;
    upload.disabled = true;
    let uploaded = 0;
    const skipped = [];
    try {
      for (const [index, file] of files.entries()) {
        status.textContent = `Uploading ${index + 1} of ${files.length} · ${file.name} → ${label(folder)}`;
        try {
          if (await uploadFile(file, folder)) uploaded++;
          else skipped.push(`${file.name} (canceled)`);
        } catch (error) {
          skipped.push(`${file.name} (${error.message})`);
        }
      }
      let message = files.length === 1 && uploaded ? `Uploaded ${label(folder)}/${files[0].name}.` :
        `Uploaded ${uploaded} of ${files.length} to ${label(folder)}.`;
      if (skipped.length) message += ` Skipped ${skipped.join(', ')}.`;
      if (uploaded && location.root === folder.root && location.path === folder.path) {
        await browse(location, false, message);
      } else status.textContent = message;
    } finally {
      uploading = false;
      applyDeferred();
      upload.disabled = false;
    }
  }

  search.addEventListener('input', () => {
    $('files-table').scrollTop = 0;
    renderEntries();
  });
  search.addEventListener('keydown', (event) => {
    if (event.key === 'ArrowDown' || event.key === 'Enter') {
      event.preventDefault();
      rows.querySelector('button[tabindex="0"]')?.focus();
    }
  });

  function item(entry) {
    return { entry, folder: location, root: location.root, path: childPath(location.path, entry.name) };
  }

  function change(action, source, options = {}) {
    return request(api(action, { root: source.root, path: source.path, ...options }), {
      method: 'POST', headers: { 'If-Match': `"${source.entry.revision}"` },
    });
  }

  async function refreshAfter(folder, message, name) {
    if (location !== folder) return;
    if (name) search.value = '';
    await browse(folder, false, message);
    if (location !== folder) return;
    if (name) select(entries.find(entry => entry.name === name));
    (rows.querySelector('button[tabindex="0"]') || details).focus();
  }

  function copySelected() {
    clipboard = item(selected);
    $('files-paste').hidden = false;
    status.textContent = `Copied ${selected.name}. Open a folder and choose Paste.`;
  }

  let pasting = false;
  async function moveEntry(source, destination) {
    pasting = true;
    $('files-paste').disabled = true;
    status.textContent = `Moving ${source.entry.name}…`;
    try {
      await change('move', source, { toRoot: destination.root, toPath: destination.path });
      const moved = key => key === label(source) || key.startsWith(label(source) + '/');
      if (clipboard && moved(label(clipboard))) clipboard = undefined;
      if (source.entry.directory) {
        for (const key of expanded) {
          if (!moved(key)) continue;
          pendingFolders.get(key)?.abort();
          pendingFolders.delete(key);
          expanded.delete(key);
          folders.delete(key);
        }
        const key = label(destination);
        if (expanded.delete(key)) await toggleBranch(destination);
      }
      await refreshAfter(source.folder, `Moved ${source.entry.name} to ${label(destination)}.`);
    } catch (error) {
      status.textContent = error.message;
    } finally {
      pasting = false;
      applyDeferred();
      $('files-paste').disabled = false;
    }
  }

  async function paste(destination = location) {
    if (!clipboard || pasting || !canWrite || search.disabled) return;
    const source = clipboard;
    const folder = location;
    let name = source.entry.name;
    if (destination === folder && entries.some(entry => entry.name === name)) {
      const dot = source.entry.directory ? -1 : name.lastIndexOf('.');
      const base = dot > 0 ? name.slice(0, dot) : name;
      const extension = dot > 0 ? name.slice(dot) : '';
      let i = 1;
      do {
        name = `${base} - Copy${i === 1 ? '' : ' (' + i + ')'}${extension}`;
        i++;
      } while (entries.some(entry => entry.name === name));
    }
    pasting = true;
    $('files-paste').disabled = true;
    status.textContent = `Copying ${name}…`;
    try {
      await change('copy', source, { toRoot: destination.root, toPath: destination.path, name });
      if (destination !== folder) folders.delete(label(destination));
      await refreshAfter(folder, `Copied ${name} to ${label(destination)}.`, destination === folder ? name : undefined);
    } catch (error) {
      status.textContent = error.message;
    } finally {
      pasting = false;
      applyDeferred();
      $('files-paste').disabled = false;
    }
  }

  function confirmDelete() {
    if (!canWrite || !selected || deletion.open) return;
    deleting = item(selected);
    $('delete-detail').textContent = `Delete “${label(deleting)}” from the server? This cannot be undone.` +
      (selected.directory ? ' Only empty folders can be deleted.' : '');
    $('delete-error').hidden = true;
    deletion.showModal();
  }
  $('files-delete').addEventListener('click', confirmDelete);
  $('files-paste').addEventListener('click', () => paste());
  $('delete-cancel').addEventListener('click', () => deletion.close());
  deletion.addEventListener('cancel', event => {
    if ($('delete-confirm').disabled) event.preventDefault();
  });
  $('delete-confirm').addEventListener('click', async () => {
    const source = deleting;
    $('delete-confirm').disabled = $('delete-cancel').disabled = true;
    try {
      await change('delete', source);
      deletion.close();
      if (clipboard && label(clipboard) === label(source)) clipboard = undefined;
      await refreshAfter(source.folder, `Deleted ${label(source)}.`);
    } catch (error) {
      $('delete-error').textContent = error.message;
      $('delete-error').hidden = false;
    } finally {
      $('delete-confirm').disabled = $('delete-cancel').disabled = false;
    }
  });

  async function saveAs() {
    const url = download.href;
    try {
      const handle = await window.showSaveFilePicker({ suggestedName: selected.name, startIn: 'desktop' });
      const response = await dashboardFetch(url);
      if (!response.ok || !response.headers.get('Content-Disposition')?.startsWith('attachment')) {
        throw new Error('Download failed. Refresh the folder and try again.');
      }
      await response.body.pipeTo(await handle.createWritable());
      status.textContent = `Saved ${handle.name}.`;
    } catch (error) {
      if (error.name !== 'AbortError') status.textContent = `${error.message} Try Download instead.`;
    }
  }

  details.addEventListener('contextmenu', event => {
    if (search.disabled) return;
    event.preventDefault();
    menu.hidePopover();
    const control = event.target.closest('tr')?.querySelector('.file-name');
    const entry = entries.find(entry => entry.name === control?.dataset.name);
    select(entry);
    (control || details).focus({ preventScroll: true });
    menu.replaceChildren();
    function action(text, run, shortcut, disabled = false) {
      const option = button(text, () => {
        menu.hidePopover();
        (control || details).focus({ preventScroll: true });
        run();
      }, text === 'Delete' ? 'danger' : '');
      option.setAttribute('role', 'menuitem');
      if (shortcut) option.append(element('kbd', shortcut));
      option.disabled = disabled;
      menu.append(option);
    }
    if (entry) {
      action(entry.directory ? 'Open' : canWrite && entry.editable ? 'Edit' : 'Preview', openSelected, 'Enter');
      if (!entry.directory) {
        action('Download', () => download.click());
        if (window.showSaveFilePicker) action('Save as…', saveAs);
      }
      if (canWrite) {
        menu.append(element('hr'));
        action('Copy', copySelected, 'Ctrl+C');
        action('Paste', () => paste(entry.directory ? dropFolders.get(control.closest('tr')) : location), 'Ctrl+V', !clipboard || pasting);
        action('Rename', () => nameDialog(entry), 'F2');
        action('Delete', confirmDelete, 'Del');
      }
    } else {
      if (canWrite) {
        action('New folder', () => nameDialog());
        action('Upload', () => upload.click());
        action('Paste', () => paste(), 'Ctrl+V', !clipboard || pasting);
      }
      action('Refresh', () => browse(location));
    }
    menu.showPopover();
    menu.style.left = Math.max(6, Math.min(event.clientX, innerWidth - menu.offsetWidth - 6)) + 'px';
    menu.style.top = Math.max(6, Math.min(event.clientY, innerHeight - menu.offsetHeight - 6)) + 'px';
    menu.querySelector('button').focus({ preventScroll: true });
  });
  menu.addEventListener('keydown', event => {
    const options = [...menu.querySelectorAll('button:enabled')];
    const index = options.indexOf(document.activeElement);
    const next = { ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: options.length - 1 }[event.key];
    if (event.key === 'Tab') menu.hidePopover();
    if (next === undefined) return;
    event.preventDefault();
    options[(next + options.length) % options.length].focus();
  });
  panel.addEventListener('keydown', event => {
    if (!canWrite || search.disabled || event.altKey || event.target.closest('input,textarea,[contenteditable]')) return;
    if (event.ctrlKey || event.metaKey) {
      if (event.key.toLowerCase() === 'v' && clipboard) paste();
      else if (event.key.toLowerCase() === 'c' && selected && rows.contains(event.target)) copySelected();
      else return;
    } else if (selected && rows.contains(event.target) && event.key === 'Delete') confirmDelete();
    else if (selected && rows.contains(event.target) && event.key === 'F2') nameDialog(selected);
    else return;
    event.preventDefault();
  });

  let parentFolder;
  function nameDialog(entry) {
    renaming = entry && item(entry);
    parentFolder = location;
    $('folder-title').textContent = entry ? 'Rename' : 'New folder';
    $('folder-create').textContent = entry ? 'Rename' : 'Create';
    folderName.labels[0].textContent = entry ? 'New name' : 'Folder name';
    $('folder-parent').textContent = label(renaming || parentFolder);
    $('folder-error').hidden = true;
    folderName.value = entry?.name || '';
    folderDialog.showModal();
    const dot = folderName.value.lastIndexOf('.');
    folderName.setSelectionRange(0, !entry?.directory && dot > 0 ? dot : folderName.value.length);
  }
  $('files-new').addEventListener('click', () => nameDialog());
  $('folder-cancel').addEventListener('click', () => folderDialog.close());
  folderDialog.addEventListener('cancel', (event) => {
    if ($('folder-create').disabled) event.preventDefault();
  });
  $('folder-form').addEventListener('submit', async (event) => {
    event.preventDefault();
    if ($('folder-create').disabled) return;
    const name = folderName.value.trim();
    const errorBox = $('folder-error');
    if (!name || name === '.' || name === '..' || /[\\/:]/.test(name)) {
      errorBox.textContent = 'Enter a single name without slashes or colons.';
      errorBox.hidden = false;
      folderName.focus();
      return;
    }
    const target = { root: parentFolder.root, path: childPath(parentFolder.path, name) };
    const controls = [folderName, $('folder-create'), $('folder-cancel')];
    for (const control of controls) control.disabled = true;
    try {
      if (renaming) await change('rename', renaming, { name });
      else await request(api('folder', target), { method: 'POST' });
      folderDialog.close();
      await refreshAfter(parentFolder, renaming ? `Renamed to ${name}.` : `Created ${label(target)}.`, name);
    } catch (error) {
      errorBox.textContent = error.message;
      errorBox.hidden = false;
    } finally {
      for (const control of controls) control.disabled = false;
      if (folderDialog.open) folderName.focus();
    }
  });

  rows.addEventListener('keydown', (event) => {
    const index = event.target.closest('tr')?.sectionRowIndex;
    if (index === undefined || event.altKey || event.ctrlKey || event.metaKey) return;
    const end = rows.rows.length - 1;
    const next = { ArrowUp: Math.max(0, index - 1), ArrowDown: Math.min(end, index + 1), Home: 0, End: end }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    const control = rows.rows[next].querySelector('button');
    select(entries.find((entry) => entry.name === control.dataset.name));
    control.focus();
  });
  for (const control of document.querySelectorAll('[data-file-sort]')) {
    control.addEventListener('click', () => {
      const column = control.dataset.fileSort;
      sortDirection = column === sortBy ? -sortDirection : 1;
      sortBy = column;
      $('files-table').querySelector('[aria-sort]').removeAttribute('aria-sort');
      control.closest('th').setAttribute('aria-sort', sortDirection === 1 ? 'ascending' : 'descending');
      renderEntries();
    });
  }
  open.addEventListener('click', openSelected);
  $('files-back').addEventListener('click', () => history.back());
  $('files-forward').addEventListener('click', () => history.forward());
  $('files-up').addEventListener('click', () => browse({ root: location.root, path: parentPath(location.path) }, true));
  $('files-folders-toggle').addEventListener('click', (event) => {
    const control = event.currentTarget;
    control.setAttribute('aria-expanded', String(control.getAttribute('aria-expanded') === 'false'));
  });
  $('files-refresh').addEventListener('click', () => browse(location));
  $('files-logout').addEventListener('click', async () => {
    try {
      await request('/api/files/logout', { method: 'POST' });
      livePage.close();
      await loadAccess();
    } catch (error) {
      status.textContent = error.message;
    }
  });
  history.replaceState({ navigationID, navigationIndex }, '', window.location.href);
  window.addEventListener('popstate', (event) => {
    if (event.state?.navigationID === navigationID) navigationIndex = event.state.navigationIndex;
    else {
      navigationIndex = 0;
      navigationEnd = 0;
      history.replaceState({ navigationID, navigationIndex }, '', window.location.href);
    }
    browseFromURL();
  });
  loadAccess();
}
