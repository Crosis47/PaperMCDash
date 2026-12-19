const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const source = require('node:fs').readFileSync(require.resolve('../web/network.js'),'utf8');
const lib = {};
vm.runInNewContext(source.slice(0,source.indexOf('function setupNetwork(')),lib);
test('SQL hints explain uncertain matches and tolerate older companions',()=>{
  assert.equal(lib.sqlEvidence(undefined),'');
  assert.equal(lib.sqlEvidence(['loader','pool']),'Plugin class loader · Pool name (estimated)');
  assert.equal(lib.sqlEvidence(['conflict','private thread']),'Conflicting plugin matches');
  assert.equal(lib.sqlEvidence(['unknown']),'No plugin identified');
});
const players = [
  {traffic:{intervalMs:1000, groups:{Chunks:[0,2000],'Plugin messages':[100,0]},channels:{'lss:a':[100,0,500,0]}}},
  {traffic:{intervalMs:2000, groups:{Entities:[100,100],'Plugin messages':[0,400]},channels:{'lss:b':[0,400,0,600]}}},
  {}
];
test('player breakdown uses each measured interval and does not add plugin bytes twice',()=>{
  const all = lib.trafficRates(players);
  assert.equal(all.rx,1200);
  assert.equal(all.tx,18000);
  assert.equal(all.top,'Chunks');
  assert.equal(lib.trafficRates([players[1]]).top,'Plugin messages');
  assert.equal(lib.transferSize(1536),'1.5 KiB');
});
test('channel attribution combines session bytes and preserves per-player filtering',()=>{
  const owners = {'lss:a':'VoxyServerSide','lss:b':'VoxyServerSide'};
  const [vox] = lib.channelTotals(players,owners);
  assert.equal(vox.name,'VoxyServerSide');
  assert.deepEqual([...vox.values],[800,1600,500,600]);
  assert.deepEqual([...lib.channelTotals([players[1]],owners)[0].values],[0,1600,0,600]);
  assert.equal(lib.channelTotals(players,{}).length,2);
});
