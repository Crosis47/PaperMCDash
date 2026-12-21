// Run with node --test tools/tick-graph.test.cjs
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const app = fs.readFileSync(require.resolve('../web/app.js'), 'utf8');
const metrics = {number:new Intl.NumberFormat('en-US')};
vm.runInNewContext(app.slice(app.indexOf('function tickSeverity('), app.indexOf('function setupHealth(')), metrics);

test('Ask AI preserves the selected individual tick peak, boundaries and sequence gaps', () => {
  const readings = [500, 20, 50, 70, 200, 101, 300].map((ms, i) => ({
    number:i + (i >= 4 ? 2 : 1), time:i * 100, ms, slot:0,
  }));
  const summary = metrics.summarizeTickGraph(readings, {start:100, end:500});
  assert.equal(summary.observedTicks, 5);
  assert.equal(summary.over50ms, 3);
  assert.equal(summary.maxTickMs, 200);
  assert.equal(summary.longestIndividualTicks[0].endUnixMs, 400);
  assert.equal(summary.longestRunOver50ms, 2);
  assert.equal(summary.missingBetween, 1);
  assert.equal(summary.medianMs, 70);
  assert.equal(metrics.summarizeTickGraph(readings, {start:900,end:1000}), null);
});

test('isolated slight overruns stay healthy and use the actual sample count', () => {
  const readings = metrics.consistencyReadings({avg:12, max:56.8, count:1200},
    {p95:18, p99:27, overBudget:5, longestRun:1}, true);
  assert.ok(readings.every(r => r[2] === 'tick-good'));
  assert.equal(readings[4][1], '5 / 1,200');
  assert.equal(readings[5][1], '99.58%');
  assert.equal(readings[6][1], '1 tick');
});

test('confirmed load uses separate streak, frequency and duration thresholds', () => {
  const readings = metrics.consistencyReadings({avg:40, max:200, count:100},
    {p95:50, p99:80, overBudget:5, longestRun:2}, true);
  assert.deepEqual(Array.from(readings, r => r[2]), [
    'tick-warn','tick-slow','tick-warn','tick-slow','tick-slow','tick-slow','tick-warn'
  ]);
  assert.equal(readings[5][1], '95.00%');
});

function assess({tps=20, tps5=20, avg=12, count=1200, p95=18, p99=27, overBudget=5, longestRun=1} = {}) {
  const minute = {avg, count, max:240};
  const consistency = {p95, p99, overBudget, longestRun};
  const pressure = metrics.tickPressure({tps, mspt:avg}, {
    tps5, windows:[{avg, count:Math.min(count,100)}, {}, minute], consistency
  });
  return {pressure, readings:metrics.consistencyReadings(minute, consistency, pressure)};
}

test('healthy context keeps isolated peaks, brief TPS dips and short runs green', () => {
  for (const example of [{}, {tps5:19.2}, {longestRun:2}, {p95:42},
    {p99:55, overBudget:15}, {count:15, overBudget:1, p95:240, p99:240}]) {
    const {pressure, readings} = assess(example);
    assert.equal(pressure, false);
    assert.ok(readings.every(r => r[2] === 'tick-good'));
    assert.equal(readings[3][1], '240.00 ms');
    assert.match(readings[3][3], /do not confirm/);
  }
});

test('healthy averages do not mask sustained stalls, repeated spikes or corroborated load', () => {
  for (const example of [{tps5:16}, {tps:17}, {tps:19, tps5:19}, {longestRun:5},
    {overBudget:60}, {overBudget:15,p99:90}, {avg:42,tps5:19}, {avg:52}]) {
    assert.equal(assess(example).pressure, true, JSON.stringify(example));
  }
  assert.equal(metrics.tickPressure({tps:20,mspt:10}, null), false);
  assert.equal(metrics.tickPressure({tps:15,mspt:10}, null), true);
});

function chart() {
  const bars = [], colors = new Set();
  const label = {classList:{add:c=>colors.add(c), contains:c=>colors.has(c), remove:()=>colors.clear()}};
  const env = {
    performance: {now: () => env.time}, time: 0, latest: {stats: {}},
    window: {}, document: {}, feed: {stopped:false}, graph: {clientWidth: 1000, clientHeight: 64},
    ctx: {setTransform() {}, clearRect() { bars.length = 0; },
      fillRect(x, y, width, height) { if (height < 0) bars.push({x, width, height, color:this.fillStyle}); }},
    $: () => label, label, bars,
    ticks: [], playback: null, frozenTicks:null, tickScale:null, reducedMotion:{matches:false}, tickRange:{period:end=>({start:end-10000,end})},
    accent: 'blue', danger: 'red', tickSeverity: metrics.tickSeverity,
    pressure:false, colors
  };
  vm.runInNewContext(app.slice(app.indexOf('function plotTime('), app.indexOf('const reducedMotion')) +
    app.slice(app.indexOf('function plotScale('), app.indexOf('let healthClock')) +
    app.slice(app.indexOf('function bufferTicks('), app.indexOf('function renderTicks(')), env);
  const buffer = env.bufferTicks;
  env.bufferTicks = (batch, end, animate) => buffer(batch, env.extendPlot(env.playback, end, animate ? 1000 : 0));
  return env;
}

test('zoom works in either direction and keeps the minimum interval inside the current view', () => {
  const env = {};
  vm.runInNewContext(app.slice(app.indexOf('function selectedPeriod('), app.indexOf('function chartRange(')), env);
  const period = {start:10000, end:20000};
  const select = (a,b) => ({...env.selectedPeriod(period, a,b, 500)});
  assert.deepEqual(select(.25,.75), {start:12500,end:17500});
  assert.deepEqual(select(.75,.25), select(.25,.75));
  assert.deepEqual(select(.01,0), {start:10000,end:10500});
  assert.deepEqual(select(.99,1), {start:19500,end:20000});
  assert.equal(env.selectedPeriod(period,0,1,15000), undefined);
});

test('direct and file playback move continuously across irregular reports and stop at the last sample', () => {
  for (const [interval,delay] of [[250,500],[1000,1400]]) {
    const g = chart();
    let end = 10000, clock = g.extendPlot(null,end,delay);
    for (const jitter of [100,-50,-80,30,90,-90]) {
      g.time += interval + jitter;
      const before = g.plotTime(clock);
      end += interval;
      clock = g.extendPlot(clock,end,delay);
      assert.equal(g.plotTime(clock),before);
      g.time += 16;
      const step = g.plotTime(clock) - before;
      assert.ok(step > 14 && step < 18);
    }
    g.time += 30000;
    assert.equal(g.plotTime(clock),end);
    assert.equal(g.plotTime(g.extendPlot(clock,5000,delay)),5000-delay);
    assert.equal(g.plotTime(g.extendPlot(clock,end,0)),end);
  }
});

test('a fixed tick selection survives live buffer eviction and resumes at the latest reading', () => {
  const g = chart();
  g.bufferTicks([10,20,30].map((ms,i) => ({number:i+1,time:1000+i*50,ms})),1200,false);
  g.frozenTicks = g.ticks.slice();
  g.tickRange.fixed = {start:525,end:1075};
  g.tickRange.period = end => g.tickRange.fixed || {start:end-10000,end};
  g.bufferTicks([{number:1400,time:71000,ms:40}],71100,false);
  assert.equal(g.ticks.length,1);
  g.drawTicks();
  assert.equal(g.label.textContent,'20.00 ms');
  assert.equal(g.bars.length,2);
  g.tickRange.fixed = g.frozenTicks = undefined;
  g.drawTicks();
  assert.equal(g.label.textContent,'40.00 ms');
});

test('the same spike changes color with context without altering its height or label', () => {
  const g = chart();
  g.bufferTicks([{number:1,time:100,ms:90}], 200, false);
  for (const pressure of [false, true, false]) {
    g.pressure = pressure;
    g.drawTicks();
    assert.equal(g.bars[0].color, pressure ? 'red' : 'blue');
    assert.equal(g.bars[0].height, -60);
    assert.equal(g.label.textContent, '90.00 ms');
    assert.ok(g.colors.has(pressure ? 'tick-warn' : 'tick-good'));
  }
});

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
  assert.equal(g.plotTime(g.playback), 2450);
});

test('long and short ticks have identical widths and spacing across live batches', () => {
  const g = chart();
  g.graph.clientWidth = 1297;
  const ticks = [5, 35, 2, 49, 7, 50, 1].map((ms,i) =>
    ({number:i+1, time:1000 + 50*i + ms, ms}));
  g.bufferTicks(ticks.slice(0,4), 2000, true);
  g.time = 205;
  g.drawTicks();
  const before = g.bars.map(bar => bar.x);
  g.bufferTicks(ticks.slice(2), 2250, true);
  g.drawTicks();
  assert.deepEqual(g.bars.map(bar => bar.x), before);
  g.time = 400;
  g.drawTicks();
  assert.equal(g.bars.length, ticks.length);
  for (const [i,bar] of g.bars.entries()) {
    assert.equal(bar.width, g.bars[0].width);
    assert.equal(bar.height, -ticks[i].ms);
    if (i) assert.ok(Math.abs(bar.x - g.bars[i-1].x - bar.width - 0.7) < 0.001);
  }
});

test('catch-up ticks cannot cover a slow tick in the same slot', () => {
  const g = chart();
  g.bufferTicks([{number:1,time:100,ms:100},{number:2,time:120,ms:20},
    {number:3,time:125,ms:5}], 200, false);
  g.drawTicks();
  assert.deepEqual(g.bars.map(b => b.height), [-60, -12]);
});

test('snapshot spacing tolerates jitter without bridging missing ticks or stalls', () => {
  const g = chart();
  g.bufferTicks([0,64,100,200,500].map((time,i) =>
    ({number:[1,2,3,5,6][i], time, ms:2})), 550, false);
  g.drawTicks();
  const gap = i => g.bars[i+1].x - g.bars[i].x - g.bars[i].width;
  assert.ok(Math.abs(gap(0) - 0.7) < 0.001);
  assert.ok(Math.abs(gap(1) - 0.7) < 0.001);
  assert.ok(gap(2) > 5 && gap(3) > 25);
  assert.ok(!g.drawTicks());
});
