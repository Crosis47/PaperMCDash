'use strict';

const packetGroups = ['Chunks','Entities','Blocks','Chat & commands','Inventory','Plugin messages','Movement','Other packets'];
const packetColors = ['#3682d4','#18a38c','#e29a33','#d65f91','#8963ce','#df6041','#77af38','#8291a5'];

function transferSize(value) {
  let i = 0;
  while (value >= 1024 && i < 4) { value /= 1024; i++; }
  return Number(value.toPrecision(3)) + ' ' + ['B','KiB','MiB','GiB','TiB'][i];
}

function trafficRates(players) {
  const groups = packetGroups.map(() => [0,0]);
  let rx = 0, tx = 0, top = '', peak = 0;
  for (const {traffic} of players) {
    if (!traffic) continue;
    for (const [name, pair] of Object.entries(traffic.groups || {})) {
      const group = groups[packetGroups.indexOf(name)];
      if (!group) continue;
      const factor = 8000 / traffic.intervalMs;
      rx += pair[0] * factor;
      tx += pair[1] * factor;
      group[0] += pair[0] * factor;
      group[1] += pair[1] * factor;
      if (group[0] + group[1] > peak) {
        peak = group[0] + group[1];
        top = name;
      }
    }
  }
  return {rx, tx, top, groups};
}

function channelTotals(players, owners) {
  const rows = new Map();
  for (const {traffic} of players) {
    for (const [id, values] of Object.entries(traffic?.channels || {})) {
      const name = Object.hasOwn(owners, id) ? owners[id] : id;
      if (!rows.has(name)) rows.set(name, {name, ids:new Set(), values:[0,0,0,0]});
      const row = rows.get(name);
      row.ids.add(id);
      values.forEach((v,i) => row.values[i] += i < 2 ? v * 8000 / traffic.intervalMs : v);
    }
  }
  return [...rows.values()];
}

function sqlEvidence(sources) {
  const descriptions = new Map([
    ['package','Plugin package'], ['loader','Plugin class loader'],
    ['pool','Pool name (estimated)'], ['worker','Worker name (estimated)'],
    ['unknown','No plugin identified'], ['conflict','Conflicting plugin matches']
  ]);
  return (sources || []).map(key => descriptions.get(key)).filter(Boolean).join(' · ');
}

function setupNetwork() {
  const details = $('net-details'), filter = $('net-player'), chart = $('net-chart');
  setupHealthRange();
  let frozenHistory, frozenSamples;
  healthRange.onChange(() => {
    frozenHistory = healthRange.fixed ? frozenHistory || history.slice() : undefined;
    frozenSamples = healthRange.fixed ? frozenSamples || samples.slice() : undefined;
    if (report) {
      renderBandwidth(frozenHistory || history, history.at(-1));
      draw();
    }
  });
  const hostNote = $('net-host').textContent;
  let report, history = [], samples = [], roster = '', lastUpdate = 0, rateScale;
  const sessions = new Map();
  const allPlayers = [];
  const amount = values => values[2] + values[3];
  function row(...cells) {
    const tr = element('tr');
    for (const cell of cells) {
      const td = element('td');
      td.append(cell);
      tr.append(td);
    }
    return tr;
  }
  function table(id, rows, message) {
    if (!rows.length) {
      const empty = row(message);
      empty.firstChild.colSpan = $(id).closest('table').tHead.rows[0].cells.length;
      rows.push(empty);
    }
    $(id).replaceChildren(...rows);
  }
  function transfers(rows) {
    return rows.sort((a,b) => amount(b.values) - amount(a.values)).map(({name,ids,values,evidence}) => {
      const label = element('div',name);
      if (ids && !ids.has(name)) label.append(element('small',[...ids].join(', ')));
      if (evidence) label.append(element('small',evidence));
      return sortValues(row(label, bitRate(values[0]), bitRate(values[1]), transferSize(values[2]),
        transferSize(values[3]), transferSize(amount(values))), name, ...values, amount(values));
    });
  }

  function draw() {
    if (!report || !chart?.clientWidth || details.hidden) return;
    const width = chart.clientWidth, height = chart.clientHeight, dpr = window.devicePixelRatio || 1;
    if (chart.width !== Math.round(width*dpr)) chart.width = Math.round(width*dpr);
    if (chart.height !== Math.round(height*dpr)) chart.height = Math.round(height*dpr);
    const ctx = chart.getContext('2d');
    const {start,end} = healthRange.period(report.samples.at(-1).time);
    const span = end-start;
    const points = (frozenSamples || samples).filter(p => p.time > start-5000 && p.time <= end);
    let peak = 0;
    for (const p of points) if (p.time > end-span) peak = Math.max(peak,p.rx+p.tx);
    $('net-peak').textContent = 'Peak ' + bitRate(peak);
    healthRange.labels($('net-start'), $('net-end'));
    const border = getComputedStyle(chart).getPropertyValue('--border');
    rateScale = plotScale(rateScale, peak || 1);
    // Cache each colour as a single path. A frame only moves and fills the
    // eight paths, even with ten minutes of readings in the selected range.
    const paths = packetColors.map(() => new Path2D());
    for (let i=0;i<points.length;i++) {
      const p = points[i], x = width*(1-(end-p.time)/span);
      const step = Math.min(3500,i ? p.time-points[i-1].time : 1000);
      const w = width*step/span;
      let y = height;
      p.groups.forEach(([rx,tx],index) => {
        const h = (rx+tx)*(height-4)/(peak || 1);
        if (h) paths[index].rect(x-w,y-h,w,h);
        y -= h;
      });
    }
    chartFrames(chart, () => {
      if (!report || !healthClock || details.hidden) return false;
      const lag = reducedMotion.matches || healthRange.fixed ? 0 : end - plotTime(healthClock);
      ctx.setTransform(dpr,0,0,dpr,0,0);
      ctx.clearRect(0,0,width,height);
      ctx.fillStyle = border;
      for (let i=1;i<4;i++) ctx.fillRect(0,height*i/4,width,1);
      const factor = (peak || 1) / rateScale();
      ctx.translate(width*Math.max(0,lag)/span,height*(1-factor));
      ctx.scale(1, factor);
      paths.forEach((path,index) => {
        ctx.fillStyle = packetColors[index];
        ctx.fill(path);
      });
      return lag > 0 || factor !== 1;
    });
  }

  function render() {
    if (!report || !details || details.hidden) return;
    const players = report.players || [], plugin = report.pluginTraffic;
    const names = players.map(p => p.name).sort();
    if (JSON.stringify(names) !== roster) {
      roster = JSON.stringify(names);
      const selected = filter.value;
      filter.replaceChildren(new Option('All players',''), ...names.map(n => new Option(n,n)));
      if (names.includes(selected)) filter.value = selected;
      else if (selected) frozenSamples = undefined;
      for (const name of sessions.keys()) if (!names.includes(name)) sessions.delete(name);
    }
    const selected = filter.value ? players.filter(p => p.name === filter.value) : players;
    const rates = trafficRates(selected);
    const time = report.samples.at(-1).time;
    const measured = selected.filter(p => p.traffic).length;
    const available = measured || !selected.length;
    function remember(series, r) {
      if (series.length && time === series.at(-1).time) return;
      series.push({time,...r});
      while (series[0].time <= time - 605000) series.shift();
    }
    if (!players.length || players.some(p=>p.traffic)) remember(allPlayers,trafficRates(players));
    const editions = new Map();
    const users = players.map(p => {
      const r = trafficRates([p]), t = p.traffic, rate = r.rx+r.tx;
      if (t) {
        editions.set(t.edition,(editions.get(t.edition)||0)+rate);
        if (!sessions.has(p.name)) sessions.set(p.name,[]);
        remember(sessions.get(p.name),r);
      }
      const ping = p.excluded === 'unavailable' ? 'Ping unavailable' : p.ping + ' ms' + (p.pingSource === 'geyser' ? ' via Geyser' : '');
      return {name:p.name, ping, t, r, rate, total:t ? t.received+t.sent : -1};
    });
    samples = filter.value ? sessions.get(filter.value) || [] : allPlayers;
    if (healthRange.fixed && !frozenSamples) frozenSamples = samples.slice();
    $('net-rates').textContent = available ? '↓ In ' + bitRate(rates.rx) + '    ↑ Out ' + bitRate(rates.tx) : 'Waiting for player counters';
    $('net-scope').textContent = filter.value || 'All online players';
    draw();
    table('net-groups', available ? rates.groups.map(([rx,tx],i) => {
      const name = element('span',packetGroups[i]);
      name.prepend(element('i','','packet-color packet-'+i));
      const share = rates.rx+rates.tx ? (rx+tx)*100/(rates.rx+rates.tx) : null;
      return sortValues(row(name,bitRate(rx),bitRate(tx),share == null ? '—' : share.toFixed(1)+'%'), packetGroups[i],rx,tx,share);
    }) : [], 'No packet readings available.');
    const sort = $('net-sort').value;
    users.sort((a,b) => (sort === 'name' ? 0 : b[sort]-a[sort]) || a.name.localeCompare(b.name));
    table('net-users',users.map(({name,ping,t,r,total}) => {
      const label = element('div',name);
      label.append(element('small',t ? t.edition+' · '+ping : ping));
      if (!t) return sortValues(row(label,'—','—','—','—','—','Unavailable'),name);
      return sortValues(row(label, bitRate(r.rx),bitRate(r.tx),transferSize(t.received),transferSize(t.sent),
        transferSize(total),r.top || 'Idle'),name,r.rx,r.tx,t.received,t.sent,total);
    }), 'No players online.');
    $('net-editions').textContent = users.filter(u=>u.t).length + '/' + users.length + ' measured' +
      [...editions].map(([name,v])=>' · '+name+' '+bitRate(v)).join('');
    table('net-channels',transfers(channelTotals(selected,plugin?.owners || {})), 'No plugin messages observed for these sessions.');
    const sockets = Object.entries(plugin?.sockets || {}).map(([name,[rx,tx,a,b]]) => ({
      name, evidence:sqlEvidence(plugin.sqlSources?.[name]), values:[rx*8000/plugin.intervalMs,tx*8000/plugin.intervalMs,a,b]
    }));
    table('net-sockets', transfers(sockets),plugin?.sockets ? 'Waiting for attributable socket activity.' : 'Socket counters unavailable.');
    $('net-socket-note').textContent = plugin?.sockets ?
      'SQL rows show how the companion identified a plugin. Unattributed · SQL includes database traffic with no unique match. Totals include loopback since monitoring started and can overlap other counters. Asynchronous events may be delayed.' :
      'For BlueMap’s built-in web server and other identifiable JVM connections, set plugin-sockets: true in PaperMCDash/config.yml and run dashreload. Flight Recorder adds overhead and requires a supported JVM.';
  }

  if (details) {
    healthRange.bind(chart, healthTime, 3000);
    filter.onchange = () => { frozenSamples = undefined; render(); };
    $('net-sort').onchange = render;
    new ResizeObserver(draw).observe(chart);
    document.addEventListener('appearancechange', draw);
  }
  subscribeHealth((next,error) => {
    const time = next?.samples?.at(-1)?.time;
    if (!next?.live || time < history.at(-1)?.time || next.uptime < report?.uptime) {
      history = []; samples = []; lastUpdate = 0; rateScale = undefined;
      sessions.clear();
      allPlayers.length = 0;
    }
    report = next?.live ? next : null;
    if (details) details.hidden = !report || (!report.players && !report.pluginTraffic);
    if (!report) {
      $('net-status').textContent = error || 'Waiting for fresh Paper companion data.';
      $('bandwidth').hidden = true;
      $('net-host').textContent = 'No live network readings.';
      return;
    }
    if (time === lastUpdate) return;
    lastUpdate = time;
    history = history.filter(p => time-p.time <= 605000);
    for (const p of report.samples) if (p.time > (history.at(-1)?.time || 0)) history.push(p);
    renderBandwidth(frozenHistory || history, history.at(-1));
    $('net-host').textContent = $('bandwidth').hidden ? 'Waiting for host network counters.' : hostNote;
    $('net-status').textContent = 'Paper ' + report.minecraft + ' · ' + new Date(time).toLocaleTimeString() +
      (details?.hidden ? ' · Player details require roster access.' : !report.pluginTraffic && details ? ' · No traffic details received. Check the companion version and report size.' : '');
    render();
  });
}

setupNetwork();
