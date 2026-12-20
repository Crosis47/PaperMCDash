const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const source = require('node:fs').readFileSync(require.resolve('../web/live.js'), 'utf8');

function fixture(page = 'dashboard') {
  const sockets = [], events = {}, timers = new Map(), badge = {dataset:{}};
  class WebSocket {
    constructor(url) { this.url = url; sockets.push(this); }
    sendData(data) { this.onmessage({data: JSON.stringify(data)}); }
    close() { this.onclose(); }
  }
  const addEventListener = (name, fn) => {events[name] = fn;};
  const env = {
    URL, URLSearchParams, WebSocket, location:new URL('https://host/'),
    window:{addEventListener}, document:{addEventListener,body:{dataset:{page}},getElementById:()=>badge},
    setTimeout(fn,ms) { timers.set(fn,ms); return fn; },
    clearTimeout(fn) { timers.delete(fn); }
  };
  vm.runInNewContext(source+'\nthis.feed=livePage;',env);
  function fire(ms) {
    const entry = [...timers].find(([,delay]) => delay === ms);
    assert.ok(entry, 'no timer for '+ms);
    timers.delete(entry[0]);
    return entry[0]();
  }
  return {feed:env.feed,events,sockets,timers,fire,badge};
}

test('health and resource updates share a stream, recover with HTTP and resync on reconnect', async () => {
  const {feed,sockets,events,fire,timers,badge} = fixture();
  let loads = 0, health = 0;
  feed.watch('inventory', () => loads++);
  feed.on('health', () => health++);
  events.DOMContentLoaded();
  assert.equal(sockets.length, 1);
  assert.equal(sockets[0].url, 'wss://host/api/live?page=dashboard');
  sockets[0].sendData({event:'ready'});
  sockets[0].sendData({event:'heartbeat'});
  sockets[0].sendData({samples:[]});
  await Promise.resolve();
  assert.equal(health, 1);
  assert.equal(loads, 1);
  sockets[0].sendData({event:'inventory'});
  await Promise.resolve();
  assert.equal(loads, 2);
  sockets[0].close();
  await Promise.resolve();
  assert.match(badge.textContent,/fallback/);
  assert.equal(loads, 3);
  assert.ok([...timers.values()].includes(15000));
  fire(1000);
  sockets[1].sendData({event:'ready'});
  await Promise.resolve();
  assert.equal(loads, 4);
  assert.equal(feed.streaming, true);
  assert.ok(![...timers.values()].includes(15000));
  events.pagehide();
  assert.equal(timers.size, 0);
  events.pageshow();
  assert.equal(sockets.length, 3);
});

test('folder changes ignore late frames and a silent socket retries', () => {
  const {feed,sockets,fire} = fixture('files');
  const changes = [];
  feed.on('folder', data => changes.push(data.id));
  feed.start({root:'Plugins',path:'one'});
  feed.start({root:'Plugins',path:'two'});
  sockets[0].sendData({event:'folder',id:1});
  sockets[1].sendData({event:'ready'});
  sockets[1].sendData({event:'folder',id:2});
  assert.deepEqual(changes,[2]);
  fire(18000);
  assert.equal(feed.streaming,false);
  fire(1000);
  assert.equal(sockets[2].url,'wss://host/api/files/live?root=Plugins&path=two&page=files');
});

test('log text stays bounded across appends and resets on rotation', () => {
  const {feed} = fixture();
  assert.equal(feed.append('first\n',{text:'second\n'},10),'second\n');
  assert.equal(feed.append('first\n',{text:'new\n',reset:true},10),'new\n');
});
