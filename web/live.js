'use strict';

// One read-only stream for the active page. The native terminal retains its
// separate binary protocol and write permissions.
const livePage = (() => {
  const page = document.body.dataset.page;
  const badge = document.getElementById('live-status');
  const listeners = new Map(), subscriptions = [];
  let socket, retryTimer, watchdog, endpoint, stopped = false, streaming = false, retry = 1000;
  function on(topic, fn) {
    if (!listeners.has(topic)) listeners.set(topic, []);
    listeners.get(topic).push(fn);
  }
  function emit(topic, data) {
    for (const fn of listeners.get(topic) || []) fn(data);
  }
  // Collapse bursts during an in-flight fetch into one trailing refresh.
  function watch(topics, fn, interval = 15000) {
    let running = false, again = false, timer;
    async function run() {
      clearTimeout(timer);
      if (stopped) return;
      if (running) { again = true; return; }
      running = true;
      let failed = false;
      try { await fn(); }
      catch { failed = true; }
      finally {
        running = false;
        if (again) { again = false; timer = setTimeout(run, 50); }
        else if (!stopped && (!streaming || failed)) timer = setTimeout(run, typeof interval === 'function' ? interval() : interval);
      }
    }
    for (const topic of topics.split(' ')) on(topic, run);
    subscriptions.push({run, stop: () => clearTimeout(timer)});
    if (streaming || (!socket && endpoint && !stopped)) run();
    return run;
  }
  function status(label, active) {
    streaming = active;
    badge.hidden = false;
    badge.dataset.live = String(active);
    badge.textContent = label;
  }
  function offline() {
    clearTimeout(watchdog);
    if (stopped) return;
    const wasLive = streaming;
    status('HTTP fallback · reconnecting', false);
    if (wasLive || retry === 1000) for (const item of subscriptions) item.run();
    retryTimer = setTimeout(connect, retry);
    retry = Math.min(30000, retry * 2);
  }
  function connect() {
    if (stopped || !endpoint) return;
    clearTimeout(retryTimer);
    let client;
    try { client = socket = new WebSocket(endpoint); }
    catch { offline(); return; }
    function timeout() {
      if (socket !== client) return;
      socket = null;
      client.close();
      offline();
    }
    watchdog = setTimeout(timeout, 6000);
    client.onmessage = event => {
      if (socket !== client) return;
      clearTimeout(watchdog);
      watchdog = setTimeout(timeout, 18000);
      const data = JSON.parse(event.data);
      if (data?.event === 'ready') {
        retry = 1000;
        status('Live · connected', true);
        for (const item of subscriptions) { item.stop(); item.run(); }
      } else if (data?.event !== 'heartbeat') {
        emit(data?.event || 'health', data);
      }
    };
    client.onclose = () => {
      if (socket === client) { socket = null; offline(); }
    };
  }
  function close() {
    if (!stopped) { endpoint = undefined; badge.hidden = true; }
    clearTimeout(watchdog);
    clearTimeout(retryTimer);
    const old = socket;
    socket = null;
    old?.close();
    streaming = false;
    for (const item of subscriptions) item.stop();
  }
  function start(params = {}) {
    const url = new URL(page === 'files' ? '/api/files/live' : '/api/live', location.href);
    url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    url.search = new URLSearchParams({...params, page});
    if (endpoint === url.href && socket) return;
    close();
    endpoint = url.href;
    status('Connecting…', false);
    retry = 1000;
    connect();
  }
  window.addEventListener('pagehide', () => { stopped = true; close(); });
  window.addEventListener('pageshow', () => {
    if (stopped) { stopped = false; retry = 1000; connect(); }
  });
  if (page !== 'files') document.addEventListener('DOMContentLoaded', () => start(), {once:true});
  function append(previous, change, limit) {
    const text = change.reset ? change.text : (previous || '') + change.text;
    if (text.length <= limit) return text;
    const tail = text.slice(-limit);
    return tail.slice(tail.indexOf('\n') + 1);
  }
  return {on, watch, start, close, append, get streaming() {return streaming;}, get stopped() {return stopped;}};
})();
