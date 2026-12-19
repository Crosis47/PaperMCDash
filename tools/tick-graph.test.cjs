// Run with node --test tools/tick-graph.test.cjs
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const app = fs.readFileSync(require.resolve('../web/app.js'), 'utf8');

function chart() {
  const bars = [], label = {};
  const env = {
    performance: {now: () => env.time}, time: 0, latest: {stats: {}},
    window: {}, document: {}, feed: {stopped:false}, graph: {clientWidth: 1000, clientHeight: 64},
    ctx: {setTransform() {}, clearRect() { bars.length = 0; },
      fillRect(x, y, width, height) { if (height < 0) bars.push({x, width, height}); }},
    $: () => label, requestAnimationFrame() { return 1; }, label, bars,
    ticks: [], playback: null, accent: 'blue', danger: 'red'
  };
  vm.runInNewContext(app.slice(app.indexOf('function tickTime('), app.indexOf('function renderTicks(')), env);
  return env;
}

test('late batches do not snap playback, leak future spikes or double count ticks', () => {
  const g = chart();
  const ticks = Array.from({length: 30}, (_, i) => ({number:i+1, time:1000+i*50, ms:i===5?120:5}));
  g.bufferTicks(ticks.slice(0,21), 2000, true);
  g.time = 230;
  g.drawTicks();
  assert.equal(g.bars.length, 5);
  assert.equal(g.label.textContent, '5.00 ms');
  assert.equal(g.bars[0].height, -5);
  const before = g.bars[0].x;
  g.bufferTicks(ticks.slice(2), 2450, true);
  g.drawTicks();
  assert.equal(g.bars[0].x, before);
  assert.equal(g.ticks.length, 30);
  g.time = 255;
  g.drawTicks();
  assert.equal(g.label.textContent, '120.00 ms');
  assert.equal(g.bars.at(-1).height, -60);
  g.time = 6000;
  assert.equal(g.tickTime(g.playback), 2450);
});

test('snapshot spacing follows adjacent ticks without bridging missing ticks or stalls', () => {
  const g = chart();
  g.bufferTicks([0,64,100,200,500].map((time,i) =>
    ({number:[1,2,3,5,6][i], time, ms:2})), 550, false);
  g.drawTicks();
  const gap = i => g.bars[i+1].x - g.bars[i].x - g.bars[i].width;
  assert.ok(Math.abs(gap(0) - 0.7) < 0.001);
  assert.ok(Math.abs(gap(1) - 0.7) < 0.001);
  assert.ok(gap(2) > 5 && gap(3) > 25);
  assert.equal(g.frame, 0);
});
