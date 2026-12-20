const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const app = require('node:fs').readFileSync(require.resolve('../web/app.js'), 'utf8');
const lib = {};
vm.runInNewContext(app.slice(app.indexOf('const columnOrders'), app.indexOf('function enableColumnSorting')), lib);

function row(text, value) {
  return lib.sortValues({cells:[{textContent:text}]}, value);
}

test('column sort uses natural names and version numbers without mutating the default order', () => {
  const newer = row('1.10.0'), older = row('1.9.0'), first = row('1.2.0');
  const rows = [newer, first, older];
  assert.deepEqual(lib.sortedRows(rows, 0, 1), [first, older, newer]);
  assert.deepEqual(lib.sortedRows(rows, 0, -1), [newer, older, first]);
  assert.deepEqual(rows, [newer, first, older]);
  const ten = row('User10 Java', 'User10'), two = row('user2 Bedrock', 'user2');
  assert.deepEqual(lib.sortedRows([ten, two], 0, 1), [two, ten]);
});

test('raw numbers sort across units and rounded ties with unavailable values last', () => {
  const missing = row('—'), large = row('1 MiB', 1048577), medium = row('1 MiB', 1048576);
  const small = row('900 KiB', 921600), zero = row('0 B', 0), unknown = row('Unavailable', null);
  const rows = [missing, large, zero, small, unknown, medium];
  assert.deepEqual(lib.sortedRows(rows, 0, 1), [zero, small, medium, large, missing, unknown]);
  assert.deepEqual(lib.sortedRows(rows, 0, -1), [large, medium, small, zero, missing, unknown]);
});

test('equal measurements preserve preset order and original row objects', () => {
  const a = row('2.00', 2), b = row('2.00', 2), c = row('10.00', 10);
  const result = lib.sortedRows([a, c, b], 0, -1);
  assert.equal(result[0], c);
  assert.equal(result[1], a);
  assert.equal(result[2], b);
});
