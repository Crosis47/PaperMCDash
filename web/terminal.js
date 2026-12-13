// xterm.js 6.0.0, distributed locally with xterm.css and xterm.LICENSE.txt.
import '/xterm.js';

export async function startTerminal() {
  const screen = document.getElementById('terminal-screen');
  const status = document.getElementById('terminal-status');
  const toggle = document.getElementById('terminal-toggle');
  const encoder = new TextEncoder();
  let socket;
  let terminal;
  let retry;
  let paused = false;

  const css = document.createElement('link');
  css.rel = 'stylesheet';
  css.href = '/xterm.css';
  await new Promise((resolve, reject) => {
    css.onload = resolve;
    css.onerror = reject;
    document.head.append(css);
  });

  function disconnect() {
    clearTimeout(retry);
    socket?.close();
    socket = null;
    terminal?.dispose();
    terminal = null;
    screen.replaceChildren();
    status.textContent = 'Terminal disconnected';
    toggle.textContent = 'Connect';
  }

  function send(text) {
    if (socket?.readyState === WebSocket.OPEN) socket.send(encoder.encode(text));
  }

  function connect() {
    disconnect();
    status.textContent = 'Connecting to Paper…';
    toggle.textContent = 'Disconnect';
    const url = new URL('/api/console/terminal', location.href);
    url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const client = new WebSocket(url);
    client.binaryType = 'arraybuffer';
    socket = client;
    client.onmessage = event => {
      if (client !== socket) return;
      if (typeof event.data !== 'string') {
        terminal.write(new Uint8Array(event.data));
        return;
      }
      const [cols, rows] = JSON.parse(event.data);
      terminal = new window.Terminal({
        cols, rows, scrollback: 5000, cursorBlink: true, fontSize: 14,
        fontFamily: 'Consolas, "Liberation Mono", monospace',
        theme: { background: '#101418', foreground: '#edf2f4' },
      });
      terminal.open(screen);
      // tmux already answers terminal queries. Forward only user input.
      terminal.onKey(({ key, domEvent }) => {
        if (domEvent.isTrusted) send(key);
      });
      terminal.attachCustomKeyEventHandler(event => {
        if (event.ctrlKey && event.key === 'c' && terminal.hasSelection()) return false;
        return !(event.ctrlKey && event.shiftKey && event.key.toLowerCase() === 'v');
      });
      status.textContent = 'Live Paper terminal';
      if (document.activeElement === document.body) terminal.focus();
    };
    client.onclose = event => {
      if (client !== socket) return;
      disconnect();
      status.textContent = (event.reason || 'Terminal disconnected') + ' · Retrying…';
      toggle.textContent = 'Disconnect';
      retry = setTimeout(connect, 4000);
    };
  }

  screen.addEventListener('paste', event => {
    event.preventDefault();
    event.stopPropagation();
    const text = event.clipboardData.getData('text/plain');
    if (event.isTrusted && text) send(text.replace(/[\x00-\x1f\x7f]+/g, ' ').slice(0, 4096));
  }, true);
  toggle.addEventListener('click', () => {
    paused = !paused;
    if (paused) disconnect();
    else connect();
  });
  window.addEventListener('pagehide', disconnect);
  window.addEventListener('pageshow', event => {
    if (event.persisted && !paused) connect();
  });
  connect();
}
