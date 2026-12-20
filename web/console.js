const ansiConsoleColors = [
  '#000000', '#cd3131', '#0dbc79', '#e5a50a', '#2472c8', '#bc3fbc', '#11a8cd', '#e5e5e5',
  '#767676', '#f14c4c', '#23d18b', '#f5f543', '#3b8eea', '#d670d6', '#29b8db', '#ffffff',
];
const minecraftConsoleColors = [
  '#000000', '#0000aa', '#00aa00', '#00aaaa', '#aa0000', '#aa00aa', '#ffaa00', '#aaaaaa',
  '#555555', '#5555ff', '#55ff55', '#55ffff', '#ff5555', '#ff55ff', '#ffff55', '#ffffff',
];

function consoleIndexedColor(index) {
  if (!Number.isInteger(index) || index < 0 || index > 255) return;
  if (index < 16) return ansiConsoleColors[index];
  if (index >= 232) {
    const gray = 8 + (index - 232) * 10;
    return `rgb(${gray}, ${gray}, ${gray})`;
  }
  const cube = [0, 95, 135, 175, 215, 255];
  const offset = index - 16;
  return `rgb(${cube[Math.floor(offset / 36)]}, ${cube[Math.floor(offset / 6) % 6]}, ${cube[offset % 6]})`;
}

function consoleRGBColor(channels) {
  if (channels.length === 3 && channels.every(value => Number.isInteger(value) && value >= 0 && value <= 255)) {
    return `rgb(${channels.join(', ')})`;
  }
}

function applyConsoleANSI(style, sequence) {
  const parameters = sequence.split(';');
  for (let i = 0; i < parameters.length; i++) {
    const [code, ...subparameters] = parameters[i].split(':');
    const value = Number(code);
    if (value === 0) style = {};
    else if (value === 1) style.bold = true;
    else if (value === 2) style.dim = true;
    else if (value === 3) style.italic = true;
    else if (value === 4) style.underline = true;
    else if (value === 7) style.inverse = true;
    else if (value === 9) style.strike = true;
    else if (value === 22) style.bold = style.dim = false;
    else if (value === 23) style.italic = false;
    else if (value === 24) style.underline = false;
    else if (value === 27) style.inverse = false;
    else if (value === 29) style.strike = false;
    else if (value === 39) delete style.color;
    else if (value === 49) delete style.background;
    else if (value >= 30 && value <= 37) style.color = ansiConsoleColors[value - 30];
    else if (value >= 40 && value <= 47) style.background = ansiConsoleColors[value - 40];
    else if (value >= 90 && value <= 97) style.color = ansiConsoleColors[value - 82];
    else if (value >= 100 && value <= 107) style.background = ansiConsoleColors[value - 92];
    else if (value === 38 || value === 48) {
      let [mode, ...channels] = subparameters;
      if (!mode) {
        mode = parameters[++i];
        const count = mode === '5' ? 1 : mode === '2' ? 3 : 0;
        channels = parameters.slice(i + 1, i + 1 + count);
        i += count;
      }
      const color = mode === '5' ? consoleIndexedColor(Number(channels[0]))
        : mode === '2' ? consoleRGBColor(channels.slice(-3).map(Number))
          : undefined;
      if (color) style[value === 38 ? 'color' : 'background'] = color;
    }
  }
  return style;
}

function applyConsoleMinecraft(style, code) {
  if (code.length === 14) return { color: `#${code.slice(3).replaceAll('§', '')}` };
  const value = code[1].toLowerCase();
  if ('0123456789abcdef'.includes(value)) return { color: minecraftConsoleColors[parseInt(value, 16)] };
  if (value === 'r') return {};
  if (value === 'l') style.bold = true;
  if (value === 'm') style.strike = true;
  if (value === 'n') style.underline = true;
  if (value === 'o') style.italic = true;
  return style;
}

function appendConsoleRun(fragment, text, style, level) {
  if (!text) return;
  const { color, background, bold, dim, italic, inverse, underline, strike } = style;
  if (!(color || background || bold || dim || italic || inverse || underline || strike || level)) {
    fragment.append(text);
    return;
  }
  const span = document.createElement('span');
  span.textContent = text;
  if (level) span.className = `console-level-${level.toLowerCase()}`;
  if (inverse) {
    span.style.color = background || 'var(--console-background)';
    span.style.backgroundColor = color || 'var(--console-foreground)';
  } else {
    if (color) span.style.color = color;
    if (background) span.style.backgroundColor = background;
  }
  if (bold) span.style.fontWeight = 'bold';
  if (dim) span.style.opacity = '0.7';
  if (italic) span.style.fontStyle = 'italic';
  if (underline || strike) span.style.textDecorationLine = [underline && 'underline', strike && 'line-through'].filter(Boolean).join(' ');
  fragment.append(span);
}

function renderConsoleOutput(text) {
  const fragment = document.createDocumentFragment();
  // Match terminal controls, Minecraft formatting, and plain Paper log headers.
  const tokens = /\x1b\[([0-?]*)([ -/]*)([@-~])|\x1b\][^\x07\x1b\r\n]*(?:\x07|\x1b\\)|§x(?:§[0-9a-f]){6}|§[0-9a-fklmnor]|^(\[\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:\] \[[^\]\r\n]+\/| ))(WARN|ERROR|FATAL)(?=\]:)/gmi;
  let style = {};
  let start = 0;
  for (const match of text.matchAll(tokens)) {
    const [token, parameters, intermediate, operation, prefix, level] = match;
    appendConsoleRun(fragment, text.slice(start, match.index), style);
    if (level) {
      appendConsoleRun(fragment, prefix, style);
      appendConsoleRun(fragment, level, style, style.color || style.inverse ? undefined : level);
    } else if (token.startsWith('§')) {
      style = applyConsoleMinecraft(style, token);
    } else if (operation === 'm' && !intermediate && /^[0-9;:]*$/.test(parameters)) {
      style = applyConsoleANSI(style, parameters);
    }
    start = match.index + token.length;
  }
  appendConsoleRun(fragment, text.slice(start), style);
  return fragment;
}

function setupLogHistory() {
  const search = $('log-search');
  const exclude = $('log-exclude');
  const rules = $('log-rule-list');
  const match = $('log-match');
  const addRule = $('log-add-rule');
  const follow = $('log-follow');
  const whitelist = $('log-whitelist');
  const levels = Array.from(document.querySelectorAll('[data-level]'));
  let debounce;
  let lastText;
  function following() {
    return selected === 'latest.log' && follow.checked;
  }
  function renderLines(text, players = []) {
    const fragment = document.createDocumentFragment();
    const term = search.value.trim().toLowerCase();
    for (const [index, line] of text.split('\n').entries()) {
      if (!line) { fragment.append('\n'); continue; }
      const row = element('span', '', 'log-line');
      if (/[/\[](ERROR|SEVERE|FATAL)\]/i.test(line)) row.classList.add('log-error');
      else if (/[/\[]WARN(ING)?\]/i.test(line)) row.classList.add('log-warning');
      row.append(renderConsoleOutput(line));
      if (term) {
        const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
        const nodes = [];
        while (walker.nextNode()) nodes.push(walker.currentNode);
        for (const node of nodes) {
          const lower = node.data.toLowerCase();
          let start = 0;
          for (let i = lower.indexOf(term); i >= 0; i = lower.indexOf(term, start)) {
            node.before(node.data.slice(start, i), element('mark', node.data.slice(i, i + term.length)));
            start = i + term.length;
          }
          if (start) node.data = node.data.slice(start);
        }
      }
      const name = players[index];
      if (name) {
        const copy = element('button', name, 'log-player-copy');
        copy.type = 'button';
        copy.title = 'Copy username';
        copy.setAttribute('aria-label', 'Copy username ' + name);
        copy.addEventListener('click', async () => {
          try {
            await navigator.clipboard.writeText(name);
            status.textContent = 'Copied ' + name;
          } catch {
            const selection = window.getSelection();
            selection.selectAllChildren(copy);
            status.textContent = 'Username selected. Use your device’s copy command.';
          }
        });
        row.prepend(copy);
      }
      fragment.append(row);
    }
    output.replaceChildren(fragment);
  }
  const filter = $('history-filter');
  const files = $('history-files');
  const status = $('history-status');
  const output = $('history-output');
  window.logPageText = () => output.hidden ? '' : lastText;
  let archives = [];
  let selected = '';
  let positions = [];
  let pageIndex = 0;
  let pending;
  const ranges = new Map();
  const visible = new Set();
  let scanning;
  const observer = new IntersectionObserver(entries => {
    for (const entry of entries) {
      if (entry.isIntersecting && entry.target.isConnected) visible.add(entry.target);
      else visible.delete(entry.target);
    }
    loadRanges();
  }, { root: files });

  // Scan one visible rotation at a time, independently of the log viewer.
  async function loadRanges() {
    if (scanning) return;
    const controller = new AbortController();
    scanning = controller;
    for (const button of visible) {
      const name = button.dataset.name;
      let label = ranges.get(name);
      if (!label) {
        label = 'Time unavailable';
        try {
          const url = '/api/console/logs/' + encodeURIComponent(name) + '?range=1';
          const { start, end } = await request(url, { signal: controller.signal });
          if (start) label = start + ' – ' + end + (end < start ? ' (+1 day)' : '');
        } catch {
          // Keep unreadable or untimed logs selectable.
        }
        if (controller.signal.aborted) return;
        ranges.set(name, label);
      }
      button.querySelector('small').textContent = label;
      observer.unobserve(button);
      visible.delete(button);
    }
    scanning = null;
  }

  function resetViewer() {
    pending?.abort();
    lastText = undefined;
    output.replaceChildren();
    output.hidden = true;
    $('history-pages').hidden = true;
    status.textContent = '';
  }

  async function loadPage(index, polling = false) {
    if (!polling) resetViewer();
    const controller = new AbortController();
    pending = controller;
    if (!polling) status.textContent = 'Loading log…';
    try {
      const query = new URLSearchParams({ offset: positions[index], search: search.value.trim() });
      if (whitelist.checked) query.set('whitelist', '1');
      for (const button of levels) if (button.getAttribute('aria-pressed') === 'false') query.append('hide', button.dataset.level);
      for (const term of exclude.value.split(',').map(t => t.trim()).filter(Boolean)) query.append('exclude', term);
      query.set('match', match.value);
      for (const row of rules.children) {
        const value = row.querySelector('.rule-value').value;
        if (value.trim()) query.append('rule', [row.querySelector('.rule-field').value, row.querySelector('.rule-operator').value, value].join(':'));
      }
      if (following()) query.set('tail', '1');
      const url = '/api/console/logs/' + encodeURIComponent(selected) + '?' + query;
      const result = await request(url, { signal: controller.signal });
      if (controller.signal.aborted) return;
      pageIndex = index;
      positions.length = index + 1;
      if (result.more) positions.push(result.next);
      $('history-prev').disabled = index === 0;
      $('history-next').disabled = !result.more;
      $('history-page').textContent = 'Page ' + (index + 1);
      $('history-pages').hidden = !result.more && index === 0;
      if (following()) $('history-pages').hidden = true;
      if (lastText !== result.output) {
        lastText = result.output;
        renderLines(result.output, result.players);
        output.hidden = !result.output;
        output.scrollTop = following() ? output.scrollHeight : 0;
      }
      status.textContent = !result.output ? 'No lines to display.' : following() ? 'Following latest lines' : 'Browsing full log';
    } catch (error) {
      if (!controller.signal.aborted) status.textContent = error.message;
    } finally {
      if (pending === controller) {
        pending = null;
        if (queued) updateTail();
      }
    }
  }

  function selectFile(name) {
    selected = name;
    $('log-follow-label').hidden = name !== 'latest.log';
    $('history-file').textContent = name;
    for (const button of files.children) {
      button.setAttribute('aria-current', String(button.dataset.name === name));
    }
    positions = [0];
    loadPage(0);
  }

  function showFiles() {
    const query = filter.value.trim().toLowerCase();
    const matches = archives.filter(name => name.includes(query));
    observer.disconnect();
    visible.clear();
    files.replaceChildren(...matches.map(name => {
      const button = element('button', name);
      button.dataset.name = name;
      if (name === 'latest.log') ranges.set(name, 'Current Paper log');
      button.append(element('small', ranges.get(name) || 'Reading times…'));
      if (!ranges.has(name)) observer.observe(button);
      button.type = 'button';
      button.setAttribute('aria-current', String(name === selected));
      button.addEventListener('click', () => selectFile(name));
      return button;
    }));
    if (!matches.length) {
      resetViewer();
      selected = '';
      $('history-file').textContent = '';
      status.textContent = archives.length ? 'No logs match this filter.' : 'No archived Paper logs found.';
    } else if (!matches.includes(selected)) {
      selectFile(matches[0]);
    }
  }

  async function reload() {
    scanning?.abort();
    scanning = null;
    ranges.clear();
    resetViewer();
    selected = '';
    files.replaceChildren();
    $('history-file').textContent = '';
    filter.value = '';
    filter.readOnly = true;
    status.textContent = 'Loading log history…';
    const controller = new AbortController();
    pending = controller;
    try {
      const names = await request('/api/console/logs', { signal: controller.signal });
      if (controller.signal.aborted) return;
      loaded = true;
      archives = names;
      const requested = new URLSearchParams(location.search).get('file');
      if (names.includes(requested)) selectFile(requested);
      filter.readOnly = false;
      showFiles();
    } catch (error) {
      if (!controller.signal.aborted) status.textContent = error.message;
    }
  }
  $('reload-logs').addEventListener('click', reload);
  let loaded = false;
  filter.addEventListener('input', showFiles);
  $('history-prev').addEventListener('click', () => loadPage(pageIndex - 1));
  $('history-next').addEventListener('click', () => loadPage(pageIndex + 1));
  function apply() {
    clearTimeout(debounce);
    if (selected) selectFile(selected);
  }
  function scheduleApply(event) {
    if (event.target === search && search.value.trim()) follow.checked = false;
    pending?.abort();
    clearTimeout(debounce);
    debounce = setTimeout(apply, 250);
  }
  function updateRules() {
    $('log-rules').hidden = !rules.childElementCount;
    addRule.disabled = rules.childElementCount >= 12;
  }
  addRule.addEventListener('click', () => {
    const row = $('log-rule-template').content.firstElementChild.cloneNode(true);
    rules.append(row);
    updateRules();
    const input = row.querySelector('.rule-value');
    row.querySelector('.rule-field').addEventListener('change', event => {
      input.placeholder = { level: 'INFO, WARN, ERROR…', plugin: 'Plugin name', line: 'Full log line…' }[event.target.value] || 'Enter text…';
    });
    row.querySelector('button').addEventListener('click', () => {
      row.remove();
      updateRules();
      apply();
      addRule.focus();
    });
    input.focus();
  });
  for (const input of [search, exclude, rules]) input.addEventListener('input', scheduleApply);
  match.addEventListener('change', apply);
  for (const button of levels) button.addEventListener('click', () => {
    button.setAttribute('aria-pressed', String(button.getAttribute('aria-pressed') !== 'true'));
    apply();
  });
  follow.addEventListener('change', apply);
  whitelist.addEventListener('change', () => {
    if (whitelist.checked) follow.checked = false;
    apply();
  });
  $('log-reset').addEventListener('click', () => {
    whitelist.checked = false;
    search.value = exclude.value = '';
    rules.replaceChildren();
    match.value = 'all';
    updateRules();
    for (const button of levels) button.setAttribute('aria-pressed', 'true');
    apply();
  });
  let tail, queued = false;
  async function updateTail() {
    if (!following() || document.hidden || window.getSelection().toString()) return;
    if (pending) { queued = true; return; }
    queued = false;
    // Complex filters run on the server, using the same rules as archive browsing.
    const filtered = whitelist.checked || search.value.trim() || exclude.value.trim() || rules.childElementCount ||
      levels.some(button => button.getAttribute('aria-pressed') === 'false');
    if (filtered || tail === undefined) return loadPage(0, true);
    if (tail !== lastText) {
      lastText = tail;
      renderLines(tail);
      output.hidden = !tail;
      output.scrollTop = output.scrollHeight;
      status.textContent = tail ? 'Following latest lines' : 'No lines to display.';
    }
  }
  async function updateNames() {
    const names = await request('/api/console/logs');
    if (JSON.stringify(names) === JSON.stringify(archives)) return;
    archives = names;
    filter.readOnly = false;
    showFiles();
  }
  livePage.watch('archiveList', async () => {
    if (!loaded) return reload();
    if (!livePage.streaming) { tail = undefined; await updateTail(); }
    await updateNames();
  }, 3000);
  livePage.on('log', change => {
    if (change.archives) updateNames().catch(() => {});
    if (change.missing) tail = undefined;
    if (change.text !== undefined) tail = livePage.append(tail, change, 131072);
    if (change.missing || change.text !== undefined) updateTail();
  });
  document.addEventListener('visibilitychange', () => { if (!document.hidden) updateTail(); });
  document.addEventListener('selectionchange', () => {
    if (tail !== undefined && tail !== lastText && !window.getSelection().toString()) updateTail();
  });
}

function setupConsoleCompletions(input, list, load) {
  let commands = [];
  let nextLoad = 0;
  let loading = false;
  let dismissed = false;
  let choices = [];
  let selected = -1;

  function close() {
    list.hidden = true;
    input.setAttribute('aria-expanded', 'false');
    input.removeAttribute('aria-activedescendant');
    selected = -1;
  }

  function render() {
    close();
    if (dismissed || document.activeElement !== input || input.readOnly ||
        input.selectionStart !== input.value.length || input.selectionEnd !== input.value.length) return;
    const match = /^(\s*\/?)([^\s/]*)(?:([ \t]+)([^\s/]*))?$/.exec(input.value);
    if (!match || !input.value.trim()) return;
    const [, prefix, name, separator, argument] = match;
    const normalized = name.toLowerCase();
    if (separator) {
      const entry = commands.find(command => command.name.toLowerCase() === normalized);
      choices = (entry?.subcommands || []).filter(option => option.toLowerCase().startsWith(argument.toLowerCase()))
        .map(option => `${prefix}${name}${separator}${option}`);
    } else {
      const names = commands.filter(command => command.name.toLowerCase().startsWith(normalized)).map(command => command.name);
      const short = names.filter(option => !option.includes(':'));
      const qualified = names.filter(option => option.includes(':'));
      choices = [...short, ...qualified].map(option => prefix + option);
    }
    choices = choices.slice(0, 8);
    if (!choices.length) return;
    list.replaceChildren(...choices.map((choice, index) => {
      const option = document.createElement('li');
      option.id = `console-option-${index}`;
      option.setAttribute('role', 'option');
      option.setAttribute('aria-selected', 'false');
      option.textContent = choice.trimStart();
      return option;
    }));
    list.hidden = false;
    input.setAttribute('aria-expanded', 'true');
  }

  async function update() {
    dismissed = false;
    render();
    if (loading || Date.now() < nextLoad) return;
    loading = true;
    try {
      commands = await load();
      nextLoad = Date.now() + 60_000;
      render();
    } catch {
      nextLoad = Date.now() + 5_000;
    } finally {
      loading = false;
    }
  }

  function accept(index) {
    input.value = choices[index] + ' ';
    input.setSelectionRange(input.value.length, input.value.length);
    dismissed = true;
    close();
  }

  input.addEventListener('focus', update);
  input.addEventListener('input', event => {
    if (!event.isComposing) update();
  });
  input.addEventListener('compositionend', update);
  input.addEventListener('blur', close);
  input.form.addEventListener('submit', () => {
    dismissed = true;
    close();
  });
  list.addEventListener('mousedown', event => event.preventDefault());
  list.addEventListener('click', event => {
    const index = Array.from(list.children).indexOf(event.target.closest('[role="option"]'));
    if (index >= 0) accept(index);
  });
  input.addEventListener('keydown', event => {
    if (event.isComposing) return;
    const { key } = event;
    if (key === 'ArrowDown' && list.hidden) {
      dismissed = false;
      render();
    }
    if (list.hidden) return;
    if (key === 'Escape') {
      event.preventDefault();
      dismissed = true;
      close();
    } else if (key === 'ArrowDown' || key === 'ArrowUp') {
      event.preventDefault();
      const direction = key === 'ArrowDown' ? 1 : -1;
      if (selected >= 0) list.children[selected].setAttribute('aria-selected', 'false');
      const start = selected < 0 && direction < 0 ? 0 : selected;
      selected = (start + direction + choices.length) % choices.length;
      const option = list.children[selected];
      option.setAttribute('aria-selected', 'true');
      input.setAttribute('aria-activedescendant', option.id);
      option.scrollIntoView({ block: 'nearest' });
    } else if ((key === 'Tab' && !event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey) ||
               (key === 'Enter' && selected >= 0)) {
      event.preventDefault();
      accept(Math.max(0, selected));
    } else if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(key)) {
      close();
    }
  });
}
