const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const source = require('node:fs').readFileSync(require.resolve('../web/app.js'), 'utf8');
const start = source.indexOf('function setupDashboardPanels()');
const setup = source.slice(start, source.indexOf("\nif (page === 'dashboard')", start));

function fixture(storage = new Map()) {
  const nodes = {};
  const document = {documentElement: {clientHeight: 1200}, querySelectorAll: () => []};
  const $ = id => nodes[id] ??= {
    id, hidden: false, contains: node => node === nodes[id],
    addEventListener(type, action) { this[type] = action; }
  };
  const window = $('window');
  window.scrollY = 150;
  const box = end => ({getBoundingClientRect: () => ({bottom: end() - window.scrollY})});
  const health = $('health-panels'), updates = $('release-fold');
  const sections = [$('tick-fold'), $('bandwidth-fold'), $('plan-history')];
  const heights = [300, 120, 100];
  sections.forEach((section, i) => {
    section.firstElementChild = box(() => 0);
    section.lastElementChild = box(() => heights[i]);
  });
  health.querySelectorAll = () => sections;
  $('server-health').querySelector = () => ({setAttribute() {}});
  nodes['health-metrics'] = box(() => 300);
  const bottom = () => 600 + sections.reduce((sum, section, i) =>
    sum + (section.open && !section.hidden && !health.hidden ? heights[i] : 0), 0);
  nodes['update-table-heading'] = box(bottom);
  updates.querySelector = () => box(() => bottom() + 60);
  let pending;
  vm.runInNewContext(setup + '\nsetupDashboardPanels()', {
    $, document, window, ResizeObserver: class {},
    requestAnimationFrame(fn) { pending = fn; return 1; },
    localStorage: {
      getItem: key => storage.get(key) ?? null,
      setItem: (key, value) => storage.set(key, value),
      removeItem: key => storage.delete(key)
    }
  });
  function resize(height) {
    document.documentElement.clientHeight = height;
    window.resize();
    pending();
    // Deliver coalesced native toggle events after the layout changes.
    for (const panel of [...sections, updates]) panel.toggle();
    return [!health.hidden, updates.open, ...sections.map(section => !health.hidden && section.open)];
  }
  return {$, resize, storage, document};
}

test('height reserves filters first and restores details without saving automatic changes', () => {
  const {resize, storage} = fixture();
  assert.deepEqual(resize(250), [false, false, false, false, false]);
  assert.deepEqual(resize(600), [true, false, false, false, false]);
  assert.deepEqual(resize(660), [true, true, false, false, false]);
  assert.deepEqual(resize(960), [true, true, true, false, false]);
  assert.deepEqual(resize(1080), [true, true, true, true, false]);
  assert.deepEqual(resize(1180), [true, true, true, true, true]);
  assert.deepEqual(resize(660), [true, true, false, false, false]);
  assert.equal(storage.size, 0);
});

test('manual choices survive resizing and reload until Fit to window is selected', () => {
  const {$, resize, storage} = fixture();
  resize(660);
  $('bandwidth-fold').open = true;
  $('bandwidth-fold').toggle();
  assert.deepEqual(resize(780), [true, true, false, true, false]);
  const next = fixture(storage);
  assert.equal(next.resize(660)[3], true);
  next.$('fit-panels').onclick();
  assert.equal(next.resize(660)[3], false);
  assert.equal(storage.size, 0);
});

test('focused update controls stay available while resizing', () => {
  const {$, resize, document} = fixture();
  document.activeElement = $('release-fold');
  assert.equal(resize(540)[1], true);
  document.activeElement = null;
  $('release-fold').focusout();
  assert.equal(resize(540)[1], false);
});
