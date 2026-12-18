// Run with node --test tools/database-report.test.cjs
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const read = file => fs.readFileSync(path.join(__dirname, '../web', file), 'utf8');
const app = read('app.js');
const lib = {};
vm.runInNewContext(app.slice(app.indexOf('const mariaLabels'), app.indexOf('function analysisTable')) + '\n' + read('database-report.js'), lib);

const name = 'private</pre><script>alert(1)</script>';
const rows = Array.from({length:192}, (_,i) => lib.analysisMetrics({
  Time:i*900000, Last:i*900000+840000, Config:{INNODB_ADAPTIVE_HASH_INDEX:i<96?'OFF':'ON',Password:'secret'},
  Totals:{Statements:1000,Timer:i<96?2000000000000:1500000000000,TimedSeconds:900,QUESTIONS:900},
  Work:{[name]:{Reads:50,Writes:10}}, Storage:{[name]:100+i}, Seconds:900, Samples:15, Probe:30,
  Players:45,PlayerSamples:15,TickSamples:15,TPS:300,MSPT:120, DirtyPercent:1
}));
test('AI export is anonymized, structured and comparable',()=>{
  const r=lib.buildDatabaseReport(rows,0,172800000,false,true);
  assert.ok(r.analysisBrief.length);
  assert.equal(r.coverage.readiness,'Baseline available');
  assert.equal(r.intervals[0].length,r.columns.length);
  assert.equal(r.intervals[0][r.columns.indexOf('tps')],20);
  assert.equal(r.databases[0].growthBytes,191);
  assert.equal(r.comparisons[0].changePct,-25);
  assert.equal(r.comparisons[0].matchedPairs,96);
  assert.doesNotMatch(JSON.stringify(r),/secret|private/);
});
test('old samples retain nulls and HTML escapes opted-in names',()=>{
  const r=lib.buildDatabaseReport([{...rows[0],TickSamples:undefined,Storage:undefined}],0,86400000,true,false);
  assert.equal(r.intervals[0].tps,null);
  assert.equal(r.coverage.readiness,'Partial baseline');
  assert.equal(r.databases[0].database,name);
  const html = lib.reportHTML(r);
  assert.doesNotMatch(html,/<script>|secret/);
  assert.equal(html.split('<small>'+r.period.fromUTC+' to '+r.period.untilUTC+'</small><svg').length-1,4);
});
test('profiles and database names have separate opt-ins',()=>{
  const samples=[{...rows[0],Profiles:[{End:123,Samples:10,Hits:{SecretPlugin:5}}],
    SQLBySchema:{[name]:{Statements:10,Timer:20000000000}},Minecraft:{CPU:60,CPUCount:2}}];
  const r=lib.buildDatabaseReport(samples,0,86400000,false,true);
  assert.equal(r.databases[0].meanSqlMs,2);
  assert.equal(r.intervals[0][r.columns.indexOf('cpuPct')],30);
  assert.doesNotMatch(JSON.stringify(r),/SecretPlugin|private/);
  const named=lib.buildDatabaseReport(samples,0,86400000,false,true,{paperSettings:{}});
  assert.match(JSON.stringify(named.profiles),/SecretPlugin/);
  assert.doesNotMatch(JSON.stringify(named),/private/);
});
