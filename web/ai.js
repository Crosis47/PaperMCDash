'use strict';

(() => {
  const templates = new Map([
    ['Codex Pooler', ['responses', '', 'https://pooler.example.com/v1/responses']],
    ['OpenAI', ['responses', 'https://api.openai.com/v1/responses']],
    ['Anthropic', ['messages', 'https://api.anthropic.com/v1/messages']],
    ['Google Gemini', ['chat', 'https://generativelanguage.googleapis.com/v1beta/openai/chat/completions']],
    ['OpenRouter', ['chat', 'https://openrouter.ai/api/v1/chat/completions']],
    ['Groq', ['chat', 'https://api.groq.com/openai/v1/chat/completions']],
    ['DeepSeek', ['chat', 'https://api.deepseek.com/chat/completions']],
    ['Mistral', ['chat', 'https://api.mistral.ai/v1/chat/completions']],
    ['Ollama', ['chat', 'http://127.0.0.1:11434/v1/chat/completions']],
    ['LM Studio', ['chat', 'http://127.0.0.1:1234/v1/chat/completions']],
    ['Custom', ['chat', '', 'https://example.com/v1/chat/completions']],
  ]);
  const chat = $('ai-chat'), question = $('ai-question'), prompt = $('ai-prompt');
  const status = $('ai-status'), thread = $('ai-thread'), preview = $('ai-preview');
  const send = $('ai-send'), range = $('ai-range'), fileButton = $('file-ask');
  const api = (path, body, method = 'POST', signal) => request('/api/ai/' + path, {
    method, signal, headers: {'Content-Type':'application/json'}, body: JSON.stringify(body),
  });
  let config, editor, applyDraft, pending, controller, history = [];
  const imagePanel = $('ai-image'), thumbnails = $('ai-images'), pickerFiles = $('ai-image-files');
  const addImages = $('ai-add-images'), submit = question.querySelector('[type=submit]');
  const imageQueue = [], maxImages = 4;
  let preparing = false;
  const imageLabel = n => n + (n === 1 ? ' image' : ' images');
  function updateImages() {
    showConnection();
    imagePanel.hidden = !imageQueue.length;
    $('ai-image-count').textContent = imageQueue.length + ' of ' + maxImages + ' images';
    addImages.disabled = !!controller || !!operation || imageQueue.length >= maxImages;
    submit.disabled = !!controller || !!operation || imageQueue.some(item => !item.data);
    imageQueue.forEach(({zoom, remove}, index) => {
      zoom.setAttribute('aria-label', 'Preview image ' + (index + 1));
      remove.title = 'Remove image ' + (index + 1);
      remove.setAttribute('aria-label', remove.title);
      remove.disabled = send.disabled;
    });
  }
  function discardImages() {
    imageQueue.length = 0;
    thumbnails.replaceChildren();
    updateImages();
  }
  async function encodeImage(item) {
    const bitmap = await createImageBitmap(item.file);
    const canvas = element('canvas');
    try {
      if (!imageQueue.includes(item)) return;
      const scale = Math.min(1, 2048 / Math.max(bitmap.width, bitmap.height));
      canvas.width = Math.max(1, Math.round(bitmap.width * scale));
      canvas.height = Math.max(1, Math.round(bitmap.height * scale));
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#fff';
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
    } finally {
      bitmap.close();
    }
    const jpeg = await new Promise(resolve => canvas.toBlob(resolve, 'image/jpeg', 0.92));
    if (!jpeg || jpeg.size > 3 * 1024 * 1024) throw new Error();
    const encoded = await new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result.split(',')[1]);
      reader.onerror = reject;
      reader.readAsDataURL(jpeg);
    });
    if (!imageQueue.includes(item)) return;
    item.file = null;
    item.data = encoded;
    item.zoom.replaceChildren(canvas);
    item.zoom.disabled = false;
  }
  // Reserve slots immediately, then decode one bitmap at a time in paste order.
  async function prepareImages() {
    if (preparing) return;
    preparing = true;
    try {
      let item;
      while ((item = imageQueue.find(entry => !entry.data))) {
        try {
          await encodeImage(item);
        } catch {
          const index = imageQueue.indexOf(item);
          if (index >= 0) {
            imageQueue.splice(index, 1);
            item.tile.remove();
            status.textContent = 'Could not attach an image. Try a smaller PNG, JPEG or WebP.';
          }
        }
        updateImages();
      }
    } finally { preparing = false; }
  }
  function queueImages(files) {
    if (controller || operation || !files.length) return;
    status.textContent = '';
    for (const file of files) {
      if (imageQueue.length >= maxImages) {
        status.textContent = 'Only four images fit in one question. Extra images were skipped.';
        break;
      }
      if (!['image/jpeg','image/png','image/webp'].includes(file.type) || file.size > 16 * 1024 * 1024) {
        status.textContent = 'Skipped an unsupported image. Choose PNG, JPEG or WebP up to 16 MiB each.';
        continue;
      }
      const tile = element('div', '', 'ai-thumbnail');
      const zoom = element('button', 'Preparing…', 'ai-zoom'), remove = element('button', '×', 'ai-remove');
      zoom.type = remove.type = 'button';
      zoom.disabled = true;
      zoom.setAttribute('aria-expanded', 'false');
      zoom.onclick = () => zoom.setAttribute('aria-expanded', String(zoom.getAttribute('aria-expanded') !== 'true'));
      const item = {tile, zoom, remove, file};
      remove.onclick = () => {
        if (send.disabled) return;
        imageQueue.splice(imageQueue.indexOf(item), 1);
        tile.remove();
        back();
        prompt.focus();
      };
      tile.append(zoom, remove);
      thumbnails.append(tile);
      imageQueue.push(item);
    }
    updateImages();
    prepareImages();
  }
  addImages.onclick = () => pickerFiles.click();
  pickerFiles.onchange = () => {
    queueImages(pickerFiles.files);
    pickerFiles.value = '';
    prompt.focus();
  };
  prompt.addEventListener('paste', event => {
    const files = Array.from(event.clipboardData?.files || []).filter(file => file.type.startsWith('image/'));
    if (!files.length) return;
    event.preventDefault();
    queueImages(files);
  });
  const chatModel = $('ai-chat-model'), effort = $('ai-effort'), listStatus = $('ai-chat-model-status');
  function configureEffort(select, format, value = '') {
    for (const option of select.options) {
      option.hidden = option.disabled = format === 'messages' && ['none','minimal'].includes(option.value);
    }
    select.value = value;
  }
  function reportSettings(report) {
    if (!report.model) return '';
    const level = Array.from(effort.options).find(option => option.value === (report.effort || ''));
    return ' · ' + report.model + ' · Reasoning ' + (level?.text || report.effort) +
      (report.knowledgeUsed ? ' · Server notes from ' + date.format(new Date(report.knowledgeUsed)) : '') +
      (report.recalled ? ' · Prior incidents used ' + report.recalled : '');
  }
  let catalog;
  const native = $('ai-native'), compact = $('ai-compact'), continuity = $('ai-continuity');
  let endpointWS = '', liveSession = '', compacted = false;
  function showConnection() {
    native.disabled = !!controller || !!operation;
    compact.disabled = native.disabled;
    compact.hidden = !liveSession || compacted;
    continuity.textContent = !native.checked ? 'HTTP · Review recent text with each question.' :
      compacted ? 'Pooler will receive its encrypted context with your next question. Earlier details may be missing.' :
      liveSession ? 'Live context · Only your new question and attachments will be sent. Pooler may still use earlier images and text.' :
      'New connection · Review recent text to start. Pooler can use prior attachments while connected. Idle sessions expire after 30 minutes.';
  }
  function disconnect() {
    if (liveSession) {
      dashboardFetch('/api/ai/disconnect', {method:'POST', keepalive:true, headers:{'Content-Type':'application/json'},
        body:JSON.stringify({session:liveSession})}).catch(() => {});
    }
    liveSession = '';
    compacted = false;
    showConnection();
  }
  native.onchange = disconnect;
  window.addEventListener('pagehide', () => {
    if (controller && native.checked) back();
    disconnect();
  });
  function setupChat(settings, poolEndpoint) {
    endpointWS = poolEndpoint || '';
    $('ai-pool').hidden = !endpointWS;
    native.checked = false;
    disconnect();
    config = settings;
    updateKnowledgeControl(settings);
    catalog?.abort();
    catalog = null;
    listStatus.hidden = true;
    chatModel.replaceChildren(new Option(config.model, config.model));
    configureEffort(effort, config.format);
  }
  function updateKnowledgeControl(settings) {
    const notes = $('ai-attach-knowledge');
    notes.disabled = !settings.knowledge?.trim();
    if (notes.disabled) notes.checked = false;
    $('ai-knowledge-label').textContent = notes.disabled ? 'Server knowledge (no saved notes)' : 'Server knowledge';
  }
  async function loadChatModels(onCatalog) {
    if (catalog || !config?.revision) return;
    catalog = new AbortController();
    const {signal} = catalog;
    listStatus.hidden = false;
    listStatus.textContent = 'Loading models…';
    try {
      const {provider, format, endpoint, revision} = config;
      const ids = await api('models', {provider, format, endpoint, revision}, 'POST', signal);
      if (signal.aborted) return;
      for (const id of ids) {
        if (id !== config.model) chatModel.add(new Option(id, id));
      }
      onCatalog?.(ids);
      listStatus.hidden = true;
    } catch (error) {
      if (signal.aborted) return;
      catalog = null;
      listStatus.textContent = 'Model list unavailable. Using the saved model.';
    }
  }
  chatModel.onchange = () => { effort.value = ''; disconnect(); };
  // Show only public provider summaries and confirmed tool events as plain text.
  function progressView(root, title, elapsed = 0, stop) {
    const start = performance.now() - elapsed;
    const heading = element('div', '', 'files-actions');
    const clock = element('strong'), text = element('div', '', 'ai-partial');
    const details = element('details', '', 'ai-activity'), caption = element('summary');
    const notes = element('div', '', 'ai-partial');
    let state = {}, activities = [];
    const seconds = () => Math.floor((performance.now() - start) / 1000);
    function tick() {
      const action = state.answer ? 'Receiving answer' : state.activity || (state.summary ? 'Receiving summary' : 'Waiting for provider');
      clock.textContent = title + ' · ' + action + ' · ' + seconds() + 's';
    }
    function update(p) {
      state = p;
      if (p.activity && !activities.includes(p.activity)) activities.push(p.activity);
      notes.textContent = [...activities, p.summary].filter(Boolean).join('\n');
      caption.textContent = p.summary ? 'Provider summary and activity' : 'Provider activity';
      details.hidden = !notes.textContent;
      const follow = text.scrollHeight - text.clientHeight - text.scrollTop < 24;
      text.textContent = p.answer || '';
      if (follow) text.scrollTop = text.scrollHeight;
      tick();
    }
    heading.append(clock);
    if (stop) {
      const button = element('button', 'Stop');
      button.type = 'button';
      button.onclick = stop;
      heading.append(button);
    }
    details.append(caption, notes);
    details.open = true;
    root.replaceChildren(heading, details, text);
    root.hidden = false;
    update({});
    const timer = setInterval(tick, 1000);
    return {update, finish() {
      clearInterval(timer);
      root.hidden = true;
      root.replaceChildren();
      const label = 'Worked for ' + seconds() + 's' + (state.tokens ? ' · ' + state.tokens.toLocaleString() + ' tokens' : '');
      if (details.hidden) return element('div', label, 'ai-activity');
      details.open = false;
      caption.textContent = label + ' · Provider activity';
      return details;
    }};
  }

  async function streamAnswer(body, signal, update, path = '/api/ai/ask') {
    const response = await dashboardFetch(path, {
      method:'POST', signal, headers:{'Content-Type':'application/json', Accept:'application/x-ndjson'},
      body:JSON.stringify(body),
    });
    if (!response.ok) {
      const error = await response.json().catch(() => ({}));
      throw new Error(error.error || 'Request failed (HTTP ' + response.status + ').');
    }
    const reader = response.body.getReader(), decoder = new TextDecoder();
    let buffer = '';
    try {
      while (true) {
        const {done, value} = await reader.read();
        if (done) throw new Error('The response ended before the answer was complete.');
        const lines = (buffer + decoder.decode(value, {stream:true})).split('\n');
        buffer = lines.pop();
        for (const line of lines) {
          if (!line) continue;
          const event = JSON.parse(line);
          if (event.error) throw new Error(event.error);
          if (signal.aborted) return;
          update(event);
          if (event.done && event.answer) return event;
        }
      }
    } finally {
      await reader.cancel().catch(() => {});
    }
  }

  const interrupted = element('details', '', 'ai-activity');
  status.after(interrupted);
  function clearInterrupted() {
    interrupted.hidden = true;
    interrupted.replaceChildren();
  }
  clearInterrupted();
  let current;
  compact.onclick = async () => {
    if (!liveSession || controller || operation || !confirm('Ask Pooler to compact the current live context? This may incur provider charges and omit details. Your local transcript will stay intact.')) return;
    controller = new AbortController();
    const {signal} = controller;
    controls.disabled = chatModel.disabled = effort.disabled = true;
    updateImages();
    question.hidden = true;
    current = progressView($('ai-progress'), 'Compacting context', 0, () => {
      disconnect();
      back();
      status.textContent = 'Compaction stopped. Review recent text to reconnect.';
    });
    try {
      const result = await api('ask', {revision:config.revision, model:chatModel.value, native:true, compact:true, session:liveSession}, 'POST', signal);
      if (signal.aborted) return;
      liveSession = result.session;
      compacted = true;
      back();
      status.textContent = 'Context compacted. Local messages are unchanged.';
    } catch (error) {
      if (!signal.aborted) {
        disconnect();
        back();
        status.textContent = error.message;
      }
    }
  };

  const library = $('ai-history'), controls = $('ai-history-controls'), saved = $('ai-saved');
  const title = $('ai-title'), days = $('ai-days'), saveStatus = $('ai-save-status');
  const saveButton = $('ai-save-chat'), removeChat = $('ai-delete-chat'), resume = $('ai-resume');
  let activeChat, turns = [], savedCount = 0, operation, refreshID = 0;

  function showChat(info) {
    activeChat = info;
    savedCount = info?.id ? turns.length : 0;
    title.value = info?.title || '';
    days.value = String(info?.days || 30);
    $('ai-history-label').textContent = info ? (info.id ? 'Autosave · ' : 'Save after reply · ') + info.title : 'Saved chats · Temporary chat';
    $('ai-saved-info').textContent = info?.id ? 'Expires ' + date.format(new Date(info.expires * 1000)) + '. Clear chat leaves the saved copy intact.' : '';
    saveButton.textContent = info?.id ? 'Save changes' : 'Save chat';
    $('ai-detach-chat').hidden = !info;
    removeChat.hidden = $('ai-copy-chat').hidden = !info?.id;
    saveStatus.textContent = '';
  }

  async function refreshChats() {
    const id = ++refreshID;
    try {
      const items = await request('/api/ai/chats');
      if (id !== refreshID) return;
      saved.replaceChildren(new Option(items.length ? 'Choose a chat' : 'No saved chats', ''));
      for (const item of items) saved.add(new Option(item.title + ' · ' + date.format(new Date(item.updated * 1000)), item.id));
      saved.value = activeChat?.id || '';
      resume.disabled = !saved.value;
    } catch (error) {
      if (id === refreshID) saveStatus.textContent = error.message;
    }
  }
  library.ontoggle = () => { if (library.open) refreshChats(); };
  $('ai-refresh').onclick = refreshChats;
  saved.onchange = () => { resume.disabled = !saved.value; };

  // Serialize local writes. A closed editor or a cleared chat invalidates pending UI updates.
  async function manageChat(action) {
    if (operation || controller) return;
    const token = operation = {};
    prompt.readOnly = true;
    controls.disabled = true;
    $('ai-clear').disabled = true;
    updateImages();
    saveStatus.textContent = '';
    try {
      await action(() => token === operation);
    } catch (error) {
      if (token === operation) {
        saveStatus.textContent = error.message;
        library.open = true;
      }
    } finally {
      if (token === operation) {
        operation = undefined;
        prompt.readOnly = false;
        controls.disabled = $('ai-clear').disabled = false;
        updateImages();
      }
    }
  }

  function saveConversation(auto = false, copy = false) {
    return manageChat(async valid => {
      const name = auto ? activeChat.title : title.value.trim();
      const keep = auto ? activeChat.days : Number(days.value);
      if (!name) throw new Error('Enter a chat name to enable saving.');
      if (!turns.length) {
        showChat({title:name, days:keep});
        library.open = false;
        return;
      }
      saveStatus.textContent = 'Saving chat…';
      const info = await api('chats', {
        revision:config.revision, id:copy ? '' : activeChat?.id, version:copy ? 0 : activeChat?.version,
        title:name, days:keep, turns:turns.slice(copy ? 0 : savedCount),
      }, 'PUT');
      if (!valid()) return;
      showChat(info);
      if (!auto) library.open = false;
      else if (library.open) refreshChats();
    });
  }
  saveButton.onclick = () => saveConversation();
  $('ai-copy-chat').onclick = () => saveConversation(false, true);
  $('ai-detach-chat').onclick = () => {
    const savedBefore = activeChat?.id;
    showChat();
    library.open = false;
    saveStatus.textContent = savedBefore ? 'Autosave stopped. The saved copy is unchanged.' : 'Saving canceled.';
  };
  removeChat.onclick = () => {
    if (!confirm('Delete “' + activeChat.title + '” from saved chats? The current conversation will stay open as a temporary chat.')) return;
    manageChat(async valid => {
      await api('chats', {id:activeChat.id, version:activeChat.version, revision:config.revision}, 'DELETE');
      if (!valid()) return;
      showChat();
      refreshChats();
      saveStatus.textContent = 'Saved copy deleted.';
    });
  };
  function recentText() {
    return turns.slice(-6).flatMap(t => [{role:'user',content:t.question},{role:'assistant',content:t.answer}]);
  }
  resume.onclick = () => {
    if (!saved.value || ((prompt.value || imageQueue.length || turns.length > savedCount) &&
        !confirm('Replace this draft and any unsaved exchanges with the selected chat?'))) return;
    manageChat(async valid => {
      const item = await request('/api/ai/chats?id=' + encodeURIComponent(saved.value));
      if (!valid()) return;
      clear();
      const {turns:loaded, ...info} = item;
      turns = loaded;
      for (const t of turns) {
        const label = t.model + (t.effort ? ' · ' + t.effort + ' reasoning' : '');
        thread.append(element('strong','You'), dashboardMarkdown.render(t.question), element('strong',label), dashboardMarkdown.render(t.answer));
        offerKnowledge(thread, t.suggestion);
      }
      history = recentText();
      showChat(info);
      thread.scrollTop = thread.scrollHeight;
      prompt.focus();
    });
  };

  function back() {
    controls.disabled = false;
    current?.finish();
    current = undefined;
    chatModel.disabled = effort.disabled = false;
    controller?.abort();
    controller = pending = undefined;
    preview.hidden = true;
    question.hidden = false;
    send.disabled = false;
    updateImages();
    $('ai-outgoing').textContent = status.textContent = '';
  }
  const context = $('ai-context');
  const tickRange = $('ai-tick-range');
  let graphSnapshot;
  let selectedLog = '';
  const recall = $('ai-recall');
  recall.onchange = () => { $('ai-recall-help').hidden = !recall.value; };
  function resetAttachments() {
    $('ai-attach-knowledge').checked = false;
    recall.value = '';
    recall.onchange();
    if (tickRange) {
      tickRange.checked = false;
      delete $('ai-spikes').dataset.time;
      $('ai-spike-label').textContent = 'Slow tick profiles · up to 3 worst ticks in 10 min, including plugin and method names';
    }
    if (context) context.value = '';
    if (range) range.value = 'none';
    else $('ai-spikes').checked = $('ai-health').checked = $('ai-trend').checked = $('ai-profile').checked = $('ai-plugins').checked = false;
  }
  function clear() {
    disconnect();
    native.checked = false;
    operation = undefined;
    ++refreshID;
    prompt.readOnly = false;
    $('ai-clear').disabled = false;
    library.open = false;
    turns = [];
    showChat();
    back();
    discardImages();
    clearInterrupted();
    thread.replaceChildren();
    history = [];
    prompt.value = '';
    resetAttachments();
    selectedLog = '';
  }
  $('ai-back').onclick = () => { back(); prompt.focus(); };
  $('ai-clear').onclick = () => { clear(); prompt.focus(); };

  function attachment() {
    if (!range || range.value === 'none') return null;
    const draft = editor.text();
    const {from, to} = range.value === 'draft' ? {from:0, to:draft.length} : editor.selection();
    if (from === to) throw new Error('Select some text in the editor first.');
    if (to - from > 80000) throw new Error('Select a smaller section to share.');
    return {draft, from, to, text:draft.slice(from, to)};
  }

  function pluginSummary(single) {
    const files = single ? new Set([selectedFile]) : new Set(Array.from(
      $(page === 'plugins' ? 'rows' : 'source-rows').querySelectorAll('button[data-file]'), button => button.dataset.file));
    return state.plugins.filter(plugin => files.has(plugin.filename)).map(plugin => {
      const sources = (plugin.sources || []).map(source => [
        source.provider, source.tracked ? 'tracked' : '', source.release?.version, releaseStatus(source)[0],
        source.lookupIssue ? 'lookup failed' : '',
      ].filter(Boolean).join(' '));
      return [plugin.name || plugin.filename, installedVersion(plugin), sourceStatus(plugin)[0],
        ...sources, single && plugin.apiVersion && 'API ' + plugin.apiVersion,
        single && plugin.required?.length && 'Requires ' + plugin.required.join(', '),
        single && plugin.optional?.length && 'Optional ' + plugin.optional.join(', '),
      ].filter(Boolean).join(' | ');
    }).join('\n');
  }

  function pageAttachment() {
    if (!context?.value) return '';
    let text = '';
    switch (context.value) {
      case 'incident':
      case 'evidence':
        if (!selectedIncident) throw new Error('Select an investigation first.');
        text = [selectedIncident.incident, selectedIncident.time, selectedIncident.evidence,
          selectedIncident.resolved && 'Marked resolved at ' + selectedIncident.resolved,
          selectedIncident.followup && 'At resolution: ' + selectedIncident.followup,
          context.value === 'incident' && selectedIncident.resolution && 'Administrator resolution note (' + (selectedIncident.noteEdited || selectedIncident.resolved) + ') — ' + selectedIncident.resolution,
          context.value === 'incident' && selectedIncident.answer].filter(Boolean).join('\n');
        break;
      case 'plugin':
      case 'filtered':
        text = pluginSummary(context.value === 'plugin');
        break;
      case 'console':
        if ($('console-log').hidden || $('console-output').hidden) throw new Error('Open the server log before attaching lines.');
        text = $('console-output').textContent.trimEnd().split('\n').slice(-50).join('\n');
        break;
      case 'pending':
      case 'history': {
        const list = $(context.value === 'pending' ? 'update-attempts' : 'history-results');
        text = Array.from(list.children, item => item.querySelector('h3').textContent + ' | ' + item.querySelector('p').textContent).join('\n');
        break;
      }
      case 'network':
        if (!$('bandwidth').hidden) text = 'Host in ' + $('network-in').textContent + ' out ' + $('network-out').textContent + ' ' + $('network-scale').textContent;
        if (!$('net-details').hidden) text += '\n' + ($('net-player').value ? 'Selected player' : 'All players') +
          ' ' + $('net-rates').textContent + ' ' + $('net-peak').textContent;
        break;
      case 'database':
        text = 'MariaDB ' + $('maria-state').textContent;
        if (!$('maria-metrics').hidden) {
          for (const metric of $('maria-metrics').children) text += '\n' + metric.firstChild.textContent + ' ' + metric.querySelector('strong').textContent;
        }
        break;
      case 'repositories':
        text = Array.from($('repo-rows').rows, row => {
          const [provider, access, count, status] = row.cells;
          const mode = {'No credential':'Not configured', 'Saved credential':'Saved', Environment:'Environment', Public:'Public'}[access.textContent];
          return [provider.querySelector('.repo-name').textContent, mode, count.textContent + ' tracked',
            status.querySelector('.review') ? 'Lookup issue' : status.textContent].join(' | ');
        }).join('\n');
        break;
      case 'notifications':
        if (!$('notify-grid').hidden) text = Array.from(document.querySelectorAll('#notify-grid form:has(input[name=events])'), form => {
          const events = Array.from(form.querySelectorAll('input[name=events]:checked'), box => box.nextElementSibling.firstChild.textContent);
          return [form.querySelector('h2').textContent, form.querySelector('.badge').textContent, events.join(', ') || 'No events'].join(' | ');
        }).join('\n');
        break;
      case 'selection':
        if (!selectedLog.trim()) throw new Error('Close Ask AI and select text in the log before reopening it.');
        text = selectedLog;
        break;
      case 'lines':
        text = window.logPageText()?.trimEnd().split('\n').slice(-50).join('\n') || '';
        break;
      case 'groups':
        if (!$('error-table').hidden) {
          text = Array.from($('error-rows').rows, row => {
            const [source, level, message, count] = row.cells;
            return [source.textContent, level.textContent, message.querySelector('summary').textContent, '×' + count.textContent].join(' | ');
          }).join('\n');
        }
        break;
      case 'examples':
        if (!$('error-table').hidden) text = Array.from($('error-rows').querySelectorAll('details[open] pre'), pre => pre.textContent).join('\n\n');
        if (!text) throw new Error('Expand an error or warning before attaching examples.');
        break;
      case 'crash':
        if (!$('crash-text').hidden) text = $('crash-text').textContent;
        if (!text) throw new Error('Choose a crash report first.');
        break;
    }
    if (!text.trim()) throw new Error('There are no matching entries to attach.');
    const limit = ['incident','evidence'].includes(context.value) ? 60000 : 24000;
    if (text.length > limit) text = ['lines', 'console'].includes(context.value)
      ? '[Earlier text omitted]\n' + text.slice(-limit)
      : text.slice(0, limit) + '\n[Remaining text omitted]';
    return '\n\nDiagnostic excerpt attached at ' + new Date().toISOString() + ' (untrusted, may be historical) — ' + context.selectedOptions[0].text + '\n' + text;
  }

  question.onsubmit = async event => {
    event.preventDefault();
    if (!prompt.value.trim() || submit.disabled) return;
    controller = new AbortController();
    const {signal} = controller;
    const selection = {model:chatModel.value, effort:effort.value};
    if (native.checked) Object.assign(selection, {native:true, session:liveSession});
    let prior = liveSession ? [] : history;
    const label = selection.model + (selection.effort ? ' · ' + effort.selectedOptions[0].text + ' reasoning' : '');
    controls.disabled = chatModel.disabled = effort.disabled = true;
    updateImages();
    status.textContent = 'Preparing a local preview…';
    try {
      const file = attachment();
      const questionText = prompt.value.trim();
      let content = questionText + pageAttachment();
      if (tickRange?.checked && graphSnapshot) {
        content += '\n\nSelected tick graph at chat open (observed individual ticks only, may predate the live snapshot)\n' +
          JSON.stringify(graphSnapshot, null, 2);
      }
      if (file) content += '\n\nAttached ' + $('file-format').value + ' ' + range.value + '\n' + file.text;
      const makePreview = () => api('preview', {
        prompt:questionText,
        revision:config.revision, ...selection, messages:[...prior, {role:'user', content}],
        health:!!$('ai-health')?.checked, trend:!!$('ai-trend')?.checked, plugins:!!$('ai-plugins')?.checked,
        profile:!!$('ai-profile')?.checked, spikes:!!$('ai-spikes')?.checked,
        spikeTime:Number($('ai-spikes')?.dataset.time || 0),
        knowledge:$('ai-attach-knowledge').checked, recall:recall.value,
      }, 'POST', signal);
      if (signal.aborted) return;
      let review = await makePreview();
      if (signal.aborted) return;
      const reconnect = review.reconnect;
      if (reconnect) {
        // Only repeat the local review. Provider dispatch always waits for Send.
        disconnect();
        selection.session = '';
        prior = history;
        review = await makePreview();
        if (signal.aborted) return;
      }
      const {messages, question:reviewedQuestion} = review;
      const reviewed = messages.at(-1).content;
      pending = {
        messages, file, selection, label, images:imageQueue.map(item => item.data), redacted:reviewed.includes('[redacted]'),
        questionText:reviewedQuestion,
      };
      $('ai-outgoing').textContent = messages.map(m => (m.role === 'user' ? 'You' : 'Assistant') + '\n' + m.content).join('\n\n');
      $('ai-review-title').textContent = (pending.images.length ? 'Send text and ' + imageLabel(pending.images.length) + ' to ' : 'Send to ') + label + ' at ' + (selection.native ? endpointWS : config.endpoint) + '?';
      const notices = $('ai-preview-notices');
      notices.textContent = (review.notices || []).join(' ');
      notices.hidden = !notices.textContent;
      question.hidden = true;
      preview.hidden = false;
      status.textContent = reconnect ? 'Connection ended. Review the recent text above before starting a new connection.' :
        liveSession ? 'Pooler will also use the existing ' + (compacted ? 'compacted' : 'live') + ' context.' :
        messages.length < prior.length + 1 ? 'Older exchanges were omitted to fit the request. Review the included context above.' : '';
      $('ai-outgoing').focus();
    } catch (error) {
      if (!signal.aborted) { back(); status.textContent = error.message; }
    }
  };

  function offerKnowledge(root, suggestion) {
    if (!suggestion || (config && !config.suggestKnowledge)) return;
    const card = element('aside', '', 'ai-suggestion');
    const review = element('button', 'Review suggestion'), dismiss = element('button', 'Dismiss');
    const actions = element('div', '', 'files-actions'), message = element('div', '', 'directory');
    review.type = dismiss.type = 'button';
    message.setAttribute('role', 'status');
    actions.append(review, dismiss);
    card.append(element('strong', 'Suggested server knowledge'), element('div', suggestion), actions, message);
    root.append(card);
    dismiss.onclick = () => card.remove();
    review.onclick = async () => {
      if (controller || operation) {
        message.textContent = 'Finish the current chat operation before reviewing notes.';
        return;
      }
      const field = $('ai-knowledge');
      if (field && field.value.trim() !== (config?.knowledge || '')) {
        message.textContent = 'Save your edits to Server knowledge first or copy this suggestion into your draft.';
        return;
      }
      review.disabled = true;
      try {
        const settings = config || (await request('/api/ai/settings')).settings;
        if (!card.isConnected) return;
        if (!settings.suggestKnowledge) throw new Error('Enable knowledge suggestions in Provider settings first.');
        const existing = settings.knowledge || '';
        const duplicate = existing.split('\n').some(line => line.trim().toLowerCase() === suggestion.toLowerCase());
        const panel = element('dialog', '', 'ai-card');
        panel.setAttribute('aria-label', 'Review server knowledge');
        const label = element('label', 'Server knowledge after saving', 'ai-note');
        const draft = element('textarea');
        draft.rows = 9;
        draft.value = duplicate ? existing : [existing, suggestion].filter(Boolean).join('\n');
        label.append(draft);
        const save = element('button', 'Save server knowledge', 'primary'), cancel = element('button', 'Cancel');
        save.type = cancel.type = 'button';
        const buttons = element('div', '', 'files-actions'), count = element('span', '', 'directory');
        const error = element('p', '', 'directory');
        error.setAttribute('role', 'alert');
        buttons.append(save, cancel, count);
        panel.append(element('strong', 'Review server knowledge'), element('p', suggestion, 'ai-suggestion'),
          element('p', 'Verify this AI suggestion and remove private details. Saving updates shared admin notes and ends live AI sessions.' +
            (settings.investigationKnowledge ? ' Automatic investigations will include the saved notes.' : ''), 'directory'),
          label, buttons, error);
        document.body.append(panel);
        panel.onclose = () => panel.remove();
        cancel.onclick = () => panel.close();
        panel.oncancel = event => { if (cancel.disabled) event.preventDefault(); };
        draft.oninput = () => {
          const value = draft.value.trim(), length = Array.from(value).length;
          count.textContent = length + ' / 4,000';
          save.disabled = !length || length > 4000 || value === existing;
          error.textContent = length > 4000 ? 'Shorten the notes before saving.' :
            duplicate && value === existing ? 'This fact is already in your notes.' : '';
        };
        draft.oninput();
        save.onclick = async () => {
          save.disabled = cancel.disabled = draft.readOnly = true;
          try {
            const saved = await api('knowledge', {revision:settings.revision, knowledge:draft.value.trim()}, 'PUT');
            if (config) {
              Object.assign(config, saved);
              disconnect();
              updateKnowledgeControl(config);
            }
            if (field) {
              field.value = saved.knowledge;
              $('ai-knowledge-time').textContent = 'Last edited ' + date.format(new Date(saved.knowledgeUpdated));
            }
            panel.close();
            card.replaceChildren(element('strong', 'Server knowledge saved'));
          } catch (failure) {
            error.textContent = failure.message;
            save.disabled = cancel.disabled = draft.readOnly = false;
          }
        };
        panel.showModal();
        draft.focus();
        draft.setSelectionRange(duplicate ? 0 : draft.value.length - suggestion.length, draft.value.length);
        draft.scrollTop = draft.scrollHeight;
      } catch (error) {
        message.textContent = error.message;
      } finally {
        review.disabled = false;
      }
    };
  }

  function offerDraft(file, answer, redacted) {
    const blocks = [...answer.matchAll(/^\x60{3}[^\n\x60]*\r?\n([\s\S]*?)\r?\n\x60{3}[ \t]*\r?$/gm)];
    if (blocks.length !== 1 || !blocks[0][1].trim()) return;
    if (redacted || answer.includes('[redacted]')) {
      status.textContent = 'Redacted content detected. Review suggestions manually to preserve private values.';
      return;
    }
    const button = element('button', 'Apply to draft and review', 'ai-apply-draft');
    button.type = 'button';
    button.onclick = () => {
      let replacement = blocks[0][1].replace(/\r\n/g, '\n');
      if (file.text.endsWith('\n') && !replacement.endsWith('\n')) replacement += '\n';
      const updated = file.draft.slice(0, file.from) + replacement + file.draft.slice(file.to);
      if (!applyDraft(file.draft, updated)) {
        status.textContent = 'The draft has changed or is being saved. Ask again with the current text.';
        return;
      }
      button.remove();
      status.textContent = 'Draft updated. Review the diff before saving or return to the editor to undo.';
    };
    thread.append(button);
  }

  send.onclick = async () => {
    const {signal} = controller;
    const {messages, file, redacted, questionText, selection, label, images} = pending;
    send.disabled = true;
    updateImages();
    preview.hidden = true;
    status.textContent = '';
    clearInterrupted();
    current = progressView($('ai-progress'), label, 0, () => {
      if (selection.native) disconnect();
      back();
      status.textContent = 'Stopped. Your draft is ready to edit.';
      prompt.focus();
    });
    $('ai-progress').querySelector('button').focus();
    try {
      const result = await streamAnswer({revision:config.revision, ...selection, messages, images}, signal, current.update);
      if (signal.aborted) return;
      const {answer, session} = result;
      liveSession = session || '';
      compacted = false;
      turns.push({question:questionText, answer, suggestion:result.suggestion, model:selection.model, effort:selection.effort});
      history = selection.native ? recentText() : [...messages, {role:'assistant', content:answer}].slice(-12);
      thread.querySelector('.ai-apply-draft')?.remove();
      const reply = element('strong', label);
      thread.append(element('strong', images.length ? 'You · ' + imageLabel(images.length) + ' sent' : 'You'), dashboardMarkdown.render(questionText), reply, current.finish(), dashboardMarkdown.render(answer));
      current = undefined;
      discardImages();
      prompt.value = '';
      back();
      if (selection.native && !liveSession) status.textContent = 'Answer received without a live session. Review recent text before your next question.';
      offerKnowledge(thread, result.suggestion);
      if (file) offerDraft(file, answer, redacted);
      resetAttachments();
      if (activeChat) saveConversation(true);
      thread.scrollTop += reply.getBoundingClientRect().top - thread.getBoundingClientRect().top - 12;
      prompt.focus();
    } catch (error) {
      if (!signal.aborted) {
        const partial = $('ai-progress').querySelector(':scope > .ai-partial');
        if (partial?.textContent) {
          interrupted.replaceChildren(element('summary', 'Incomplete reply · Not saved or sent with follow-ups'), partial);
          interrupted.hidden = false;
          interrupted.open = true;
        }
        if (selection.native) {
          disconnect();
          back();
          status.textContent = error.message;
          return;
        }
        current?.finish();
        current = undefined;
        preview.hidden = send.disabled = false;
        updateImages();
        status.textContent = error.message;
      }
    }
  };

  if (fileButton) {
    window.fileAssistant = {
      bind(instance, apply) {
        editor = instance;
        applyDraft = apply;
        fileButton.hidden = !config?.editor;
      },
      close() {
        clear();
        if (config) chatModel.value = config.model;
        effort.value = '';
        editor = applyDraft = undefined;
        chat.hidden = fileButton.hidden = true;
        fileButton.setAttribute('aria-expanded','false');
      },
    };
    fileButton.onclick = () => {
      chat.hidden = !chat.hidden;
      fileButton.setAttribute('aria-expanded', String(!chat.hidden));
      if (!chat.hidden) {
        loadChatModels();
        const selection = editor.selection();
        if (!history.length && selection.from !== selection.to) range.value = 'selection';
        prompt.focus();
      }
    };
    request('/api/ai/settings').then(({settings, poolEndpoint}) => {
      setupChat(settings, poolEndpoint);
      fileButton.hidden = !editor || !config.editor;
    }).catch(() => { fileButton.hidden = true; });
    return;
  }

  const dialog = $('ai-dialog');
  const investigating = $('ai-investigating');
  if (investigating) {
    let view;
    livePage.watch('ai-progress', async () => {
      const {active, elapsed} = await request('/api/ai/progress').catch(error => {
        view?.finish();
        view = undefined;
        throw error;
      });
      if (!active) {
        view?.finish();
        view = undefined;
        return;
      }
      view ||= progressView(investigating, 'Investigating · ' + active.incident, elapsed);
      view.update(active);
    }, 3000);
  }
  let selectedIncident;
  if (page === 'investigations') {
    const simulation = $('simulation'), runTest = $('simulation-run'), closeTest = $('simulation-close');
    const testStatus = $('simulation-status'), testResult = $('simulation-result');
    let testRequest, testRevision, testProgress;
    function resetTest() {
      testRequest?.abort();
      testProgress?.finish();
      testRequest = testProgress = testRevision = undefined;
      $('simulation-preview').hidden = true;
      $('simulation-details').open = false;
      testResult.replaceChildren();
      closeTest.textContent = 'Close';
      runTest.hidden = $('simulation-cost').hidden = false;
    }
    closeTest.onclick = () => simulation.close();
    simulation.onclose = resetTest;
    $('incident-simulate').onclick = async () => {
      resetTest();
      const {signal} = testRequest = new AbortController();
      testStatus.textContent = 'Checking the performance detector locally…';
      simulation.showModal();
      try {
        const data = await request('/api/ai/simulation', {signal});
        if (signal.aborted) return;
        testRevision = data.revision;
        testStatus.textContent = 'Detector triggered · No AI request sent yet';
        $('simulation-detector').textContent = 'Three samples five seconds apart reached 15.6 TPS and 78 MSPT.' +
          (data.performanceEnabled ? '' : ' Automatic performance monitoring is off and will stay off.');
        $('simulation-destination').textContent = [data.provider, data.host, data.model,
          data.effort ? data.effort + ' reasoning' : 'Provider default reasoning'].filter(Boolean).join(' · ');
        $('simulation-prompt').textContent = data.prompt;
        $('simulation-preview').hidden = false;
      } catch (error) {
        if (!signal.aborted) testStatus.textContent = error.message;
      }
    };
    runTest.onclick = async () => {
      if (!testRevision) return;
      const revision = testRevision, {signal} = testRequest;
      testRevision = undefined;
      runTest.hidden = $('simulation-cost').hidden = true;
      $('simulation-details').open = false;
      testStatus.textContent = 'Test investigation in progress';
      closeTest.textContent = 'Stop and close';
      closeTest.focus();
      testProgress = progressView($('simulation-progress'), 'Simulation');
      try {
        const result = await streamAnswer({revision}, signal, testProgress.update, '/api/ai/simulation');
        if (signal.aborted) return;
        testStatus.textContent = 'Test complete · Temporary result';
        testResult.append(testProgress.finish(), dashboardMarkdown.render(result.answer));
      } catch (error) {
        if (signal.aborted) return;
        testProgress.finish();
        testStatus.textContent = 'Simulation failed. ' + error.message;
      } finally {
        if (!signal.aborted) {
          testProgress = undefined;
          closeTest.textContent = 'Close';
        }
      }
    };
    const filter = $('incident-filter'), list = $('incident-list'), summary = $('incident-summary');
    const resolve = $('incident-resolve'), detail = $('incident-detail'), empty = $('incident-empty');
    const note = $('incident-resolution'), saveNote = $('incident-save-note'), noteStatus = $('incident-note-status');
    const drafts = new Map();
    let reports = [], enabled = false;
    note.oninput = () => {
      if (!selectedIncident) return;
      noteStatus.textContent = '';
      drafts.set(selectedIncident.id, note.value);
      saveNote.disabled = note.value === (selectedIncident.resolution || '');
    };
    const stamp = raw => date.format(new Date(raw));
    const stateLabel = item => item.resolved ? 'Resolved' : item.failed ? 'Failed request' : 'Open';
    function compare(before, after) {
      const body = $('incident-values');
      body.replaceChildren();
      const metrics = [
        ['Players', s => s.online],
        ['TPS', s => s.tps?.toFixed(2)],
        ['MSPT', s => s.mspt?.toFixed(2)],
        ['Heap used', s => s.maxHeapBytes ? (100 * s.heapBytes / s.maxHeapBytes).toFixed(1) + '%' : null],
        ['DB connections', s => !s.database ? null : s.database.available ?
          s.database.connections + ' / ' + s.database.limit : 'Unavailable'],
      ];
      for (const [label, read] of metrics) {
        const values = [read(before), read(after)];
        if (values.every(value => value == null)) continue;
        const row = body.insertRow();
        for (const value of [label, ...values]) row.insertCell().textContent = value ?? '—';
      }
      $('incident-metrics').hidden = !body.rows.length;
    }
    function render(id) {
      const visible = reports.filter(item => {
        if (filter.value === 'open') return !item.resolved;
        if (filter.value === 'resolved') return item.resolved;
        if (filter.value === 'failed') return item.failed;
        return true;
      });
      selectedIncident = visible.find(item => item.id === id) || visible[0];
      summary.textContent = (enabled ? 'Monitoring enabled' : 'Monitoring off') + ' · ' +
        reports.filter(item => !item.resolved).length + ' open · ' + reports.length + ' of 25 reports saved';
      list.replaceChildren(...visible.map(item => {
        const button = element('button', item.incident);
        button.type = 'button';
        button.append(element('small', stateLabel(item) + ' · ' + stamp(item.time)));
        button.setAttribute('aria-pressed', String(item === selectedIncident));
        button.onclick = () => {
          render(item.id);
          list.querySelector('[aria-pressed=true]').focus({preventScroll:true});
        };
        return button;
      }));
      detail.hidden = !selectedIncident;
      empty.hidden = !!selectedIncident;
      empty.textContent = reports.length ? 'No investigations match this filter.' : enabled ?
        'No incidents recorded yet. New reports will appear here.' : 'Choose automatic checks in Monitoring settings to start collecting reports.';
      if (!selectedIncident) return;
      const item = selectedIncident;
      $('incident-title').textContent = item.incident;
      $('incident-time').textContent = stamp(item.time) + ' · ' + stateLabel(item) +
        (item.resolved ? ' ' + stamp(item.resolved) : '') +
        (item.noteEdited ? ' · Note edited ' + stamp(item.noteEdited) : '') + reportSettings(item);
      $('incident-findings').replaceChildren(dashboardMarkdown.render(item.answer));
      offerKnowledge($('incident-findings'), item.suggestion);
      const evidence = JSON.parse(item.evidence), followup = item.followup && JSON.parse(item.followup);
      compare(evidence, followup || {});
      $('incident-metrics').classList.toggle('unresolved', !followup);
      $('incident-evidence').textContent = JSON.stringify(evidence, null, 2);
      $('incident-comparison').hidden = !item.followup;
      $('incident-followup').textContent = followup ? JSON.stringify(followup, null, 2) : '';
      if (note.dataset.incident !== item.id) noteStatus.textContent = '';
      note.dataset.incident = item.id;
      const draft = drafts.get(item.id) ?? item.resolution ?? '';
      if (note.value !== draft) note.value = draft;
      saveNote.hidden = !item.resolved;
      saveNote.disabled = draft === (item.resolution || '');
      resolve.textContent = item.resolved ? 'Reopen' : 'Mark resolved';
    }
    filter.onchange = () => render(selectedIncident?.id);
    const refresh = livePage.watch('investigations', async () => {
      try {
        const data = await request('/api/ai/investigations');
        reports = data.reports || [];
        enabled = data.enabled;
        render(selectedIncident?.id);
      } catch (error) {
        summary.textContent = error.message;
        throw error;
      }
    });
    async function updateResolution(resolved) {
      const {id, resolution} = selectedIncident;
      if (!resolved && (resolution || note.value) && !confirm('Reopen this investigation and clear its resolution note and snapshot?')) return;
      resolve.disabled = saveNote.disabled = note.disabled = true;
      try {
        await api('investigations', {id, resolved, resolution:resolved ? note.value : ''}, 'PUT');
        drafts.delete(id);
        await refresh();
        if (selectedIncident?.id === id) noteStatus.textContent = resolved ? 'Resolution saved.' : 'Investigation reopened.';
      } catch (error) {
        if (selectedIncident?.id === id) noteStatus.textContent = error.message;
      } finally {
        resolve.disabled = note.disabled = false;
        saveNote.disabled = note.value === (selectedIncident?.resolution || '');
      }
    }
    resolve.onclick = () => updateResolution(!selectedIncident.resolved);
    saveNote.onclick = () => updateResolution(true);
  }
  if (dialog) {
    const open = $('page-ask'), loading = $('ai-loading'), configure = $('ai-configure');
    let fetching = false;
    $('ai-close').onclick = () => dialog.close();
    function captureSelection() {
      if (page !== 'console' && page !== 'logs') return;
      const selection = window.getSelection();
      const output = $(page === 'console' ? 'console-output' : 'history-output');
      selectedLog = '';
      if (selection.isCollapsed || !output.contains(selection.anchorNode) || !output.contains(selection.focusNode)) return;
      const fragment = selection.getRangeAt(0).cloneContents();
      fragment.querySelectorAll('.log-player-copy').forEach(button => button.remove());
      fragment.querySelectorAll('.log-line').forEach(line => line.after('\n'));
      selectedLog = fragment.textContent.trimEnd();
    }
    open.onpointerdown = captureSelection;
    if ($('detail-ask')) $('detail-ask').onclick = openChat;
    open.onclick = openChat;
    if ($('spike-ask')) $('spike-ask').onclick = async event => {
      const selected = $('spike-tick').selectedOptions[0];
      if (!selected) return;
      await openChat(event);
      if (!config || controller || !dialog.open) return;
      $('ai-spikes').checked = true;
      $('ai-spikes').dataset.time = selected.value;
      $('ai-spike-label').textContent = selected.text + ' · plugin and method paths';
      if (!prompt.value) prompt.value = 'What happened during this tick? Identify direct evidence, distinguish waiting from CPU work, and explain any uncertainty.';
      prompt.focus();
    };
    async function openChat(event) {
      if (!event.detail) captureSelection();
      if (tickRange && !controller) {
        graphSnapshot = window.dashboardTickRange?.();
        tickRange.checked = false;
        tickRange.disabled = !graphSnapshot;
        $('ai-tick-label').textContent = graphSnapshot
          ? 'Tick graph at chat open · ' + graphSnapshot.observedTicks + ' ticks · ' + graphSnapshot.maxTickMs.toFixed(1) + ' ms peak'
          : 'Tick graph unavailable';
      }
      if ($('detail-ask')) {
        const option = context.querySelector('option[value=plugin]');
        option.disabled = !$('details').open;
        option.textContent = option.disabled ? 'Open plugin only' : $('detail-name').textContent + ' only';
        context.parentElement.hidden = page === 'dashboard' && option.disabled;
        if (context.value === 'plugin') context.value = '';
      }
      dialog.showModal();
      if (fetching) return;
      if (!config) {
        fetching = true;
        loading.textContent = 'Loading AI settings…';
        configure.hidden = true;
        try {
          const {settings, poolEndpoint} = await request('/api/ai/settings');
          loading.textContent = '';
          if (!settings.revision) { configure.hidden = false; return; }
          setupChat(settings, poolEndpoint);
          chat.hidden = false;
        } catch (error) {
          loading.textContent = error.message;
          return;
        } finally {
          fetching = false;
        }
      }
      if (!config || !dialog.open) return;
      loadChatModels();
      if (!question.hidden) prompt.focus();
    }
    return;
  }

  const form = $('ai-settings'), template = $('ai-template'), endpoint = $('ai-endpoint');
  const format = $('ai-format'), key = $('ai-key'), model = $('ai-model'), monitor = $('ai-monitor');
  const feedback = $('ai-settings-status');
  const picker = $('ai-model-list'), refresh = $('ai-load-models'), modelStatus = $('ai-model-status');
  const autoPicker = $('ai-investigation-model'), autoModel = $('ai-investigation-id'), autoEffort = $('ai-investigation-effort');
  const investigationModel = () => autoModel.required ? autoModel.value.trim() : autoPicker.value;
  let discovery;
  function providerFields() {
    return {
      revision:config.revision, provider:template.value, format:format.value,
      key:key.value.trim(), endpoint:endpoint.value.trim(),
    };
  }
  function populate(select, input, ids, current, placeholder) {
    select.replaceChildren(new Option(placeholder, ''));
    if (current && !ids.includes(current)) select.add(new Option(current, current));
    for (const id of ids) select.add(new Option(id, id));
    const manual = new Option('Enter ID manually…', 'manual');
    select.add(manual);
    select.value = current;
    input.required = false;
    input.parentElement.hidden = true;
    select.onchange = () => {
      input.parentElement.hidden = !manual.selected;
      input.required = manual.selected;
      if (manual.selected) input.focus();
    };
  }
  function setModels(ids, current, automatic) {
    populate(picker, model, ids, current, ids.length ? 'Choose a model' : 'Load models first');
    populate(autoPicker, autoModel, ids, automatic, 'Use default chat model');
  }
  function resetModels(current = '', automatic = '', reasoning = '') {
    discovery?.abort();
    discovery = null;
    refresh.disabled = false;
    refresh.textContent = 'Load models';
    modelStatus.textContent = model.value = autoModel.value = '';
    setModels([], current, automatic);
    configureEffort(autoEffort, format.value, reasoning);
  }
  refresh.onclick = async () => {
    if (!endpoint.reportValidity() || !config) return;
    const current = model.required ? model.value.trim() : picker.value;
    discovery = new AbortController();
    const {signal} = discovery;
    refresh.disabled = true;
    modelStatus.textContent = 'Loading models…';
    try {
      const ids = await api('models', providerFields(), 'POST', signal);
      if (signal.aborted) return;
      setModels(ids, current, investigationModel());
      refresh.textContent = 'Refresh';
      modelStatus.textContent = current && !ids.includes(current)
        ? 'Your current model was not listed. It remains selected until you change it.'
        : ids.length + (ids.length === 1 ? ' model available.' : ' models available.');
      picker.focus();
    } catch (error) {
      if (signal.aborted) return;
      modelStatus.textContent = error.message;
      if (!current) {
        picker.selectedIndex = picker.options.length - 1;
        picker.onchange();
      }
    } finally {
      if (!signal.aborted) refresh.disabled = false;
    }
  };
  key.oninput = () => resetModels(model.required ? model.value.trim() : picker.value, investigationModel(), autoEffort.value);
  for (const name of templates.keys()) template.add(new Option(name, name));
  function resetSharing() {
    $('ai-spike-monitor').checked = $('ai-investigation-stacks').checked = $('ai-suggest-knowledge').checked = $('ai-investigation-profile').checked = $('ai-auto-knowledge').checked = $('ai-auto-recall').checked = false;
  }
  template.onchange = () => {
    resetSharing();
    const [type, url, hint] = templates.get(template.value);
    format.value = type;
    endpoint.value = url;
    endpoint.placeholder = hint || url;
    key.value = '';
    resetModels();
    key.placeholder = 'Optional for local models';
  };
  function updateKey() {
    resetSharing();
    resetModels();
    key.value = '';
    key.placeholder = 'Enter a key if required';
  }
  endpoint.oninput = format.onchange = updateKey;

  async function load() {
    const {settings, poolEndpoint, hasKey, healthAvailable, logAvailable, databaseAvailable} = await request('/api/ai/settings');
    clear();
    setupChat(settings, poolEndpoint);
    const ready = !!config.revision;
    template.value = config.provider || 'Codex Pooler';
    template.onchange();
    if (ready) {
      endpoint.value = config.endpoint;
      format.value = config.format;
      resetModels(config.model, config.investigationModel, config.investigationEffort);
      if (hasKey) key.placeholder = 'Saved • leave blank to keep';
    }
    $('ai-knowledge').value = config.knowledge || '';
    $('ai-knowledge-time').textContent = config.knowledgeUpdated ? 'Last edited ' + date.format(new Date(config.knowledgeUpdated)) : '';
    $('ai-suggest-knowledge').checked = !!config.suggestKnowledge;
    $('ai-auto-knowledge').checked = !!config.investigationKnowledge;
    $('ai-auto-recall').checked = !!config.investigationRecall;
    $('ai-no-stream').checked = !!config.noStream;
    $('ai-editor').checked = config.editor;
    for (const [box, checked, available] of [[monitor, config.monitor, healthAvailable],
      [$('ai-spike-monitor'), config.spikeMonitor, healthAvailable],
      [$('ai-investigation-stacks'), config.investigationStacks, healthAvailable],
      [$('ai-memory'), config.memory, healthAvailable], [$('ai-log-incidents'), config.logIncidents, logAvailable],
      [$('ai-database'), config.database, databaseAvailable],
      [$('ai-investigation-profile'), config.investigationProfile, healthAvailable]]) {
      box.checked = !!checked;
      box.disabled = !available && !checked;
    }
    $('ai-availability').textContent = [!healthAvailable && 'Performance and memory need Paper companion health.',
      !logAvailable && 'Log detection needs a configured Paper log.', !databaseAvailable && 'Database detection needs MariaDB monitoring.'].filter(Boolean).join(' ');
    $('ai-provider').open = !ready || location.hash === '#ai-provider';
    $('ai-forget').hidden = !ready;
    $('ai-destination').textContent = ready ? config.provider + ' · ' + new URL(config.endpoint).host :
      'Choose a provider to start. Saving settings does not send a test request.';
    chat.hidden = !ready;
    if (ready) loadChatModels(ids => {
      // Reuse the saved provider's discovery request without disturbing edits.
      if (template.value !== config.provider || format.value !== config.format ||
          endpoint.value !== config.endpoint || key.value || discovery) return;
      for (const select of [picker, autoPicker]) {
        const existing = new Set(Array.from(select.options, option => option.value));
        for (const id of ids) {
          if (!existing.has(id)) select.add(new Option(id, id), select.options.length - 1);
        }
      }
    });
  }
  async function save(remove) {
    feedback.textContent = '';
    try {
      await api('settings', remove ? {revision:config.revision} : {
        ...providerFields(), model:model.required ? model.value.trim() : picker.value,
        investigationModel:investigationModel(), investigationEffort:autoEffort.value,
        knowledge:$('ai-knowledge').value.trim(),
        suggestKnowledge:$('ai-suggest-knowledge').checked,
        investigationKnowledge:$('ai-auto-knowledge').checked,
        investigationRecall:$('ai-auto-recall').checked,
        investigationProfile:$('ai-investigation-profile').checked,
        investigationStacks:$('ai-investigation-stacks').checked, spikeMonitor:$('ai-spike-monitor').checked,
        noStream:$('ai-no-stream').checked, editor:$('ai-editor').checked, monitor:monitor.checked,
        memory:$('ai-memory').checked, logIncidents:$('ai-log-incidents').checked, database:$('ai-database').checked,
      }, remove ? 'DELETE' : 'PUT');
      await load();
      if (remove) $('ai-report').hidden = true;
      feedback.textContent = remove ? 'Provider, saved chats and investigation history removed.' : 'Settings saved.';
      if (config.investigationKnowledge && !config.knowledge) {
        feedback.textContent += ' Automatic sharing is on. Add server knowledge to include it in future investigations.';
      }
    } catch (error) { feedback.textContent = error.message; }
  }
  form.onsubmit = event => { event.preventDefault(); save(false); };
  $('ai-forget').onclick = () => {
    if (confirm('Remove the shared provider, server notes, saved key, all admins’ saved chats and all investigation history?')) save(true);
  };
  load().catch(error => { $('ai-destination').textContent = error.message; });
  livePage.watch('investigations', async () => {
    const report = await request('/api/ai/report');
    $('ai-report').hidden = !report.answer;
    $('ai-report-title').textContent = 'Latest investigation · ' + date.format(new Date(report.time)) + reportSettings(report);
    $('ai-findings').replaceChildren(dashboardMarkdown.render(report.answer));
    offerKnowledge($('ai-findings'), report.suggestion);
    $('ai-evidence').textContent = report.evidence;
  });
})();
