import csv,json,re,sys,statistics,math
from pathlib import Path
from collections import Counter,defaultdict
root=Path(sys.argv[1])
phases=defaultdict(list)
def pct(x,p):
    return sorted(x)[math.ceil(len(x)*p)-1] if x else 0

def metrics(data):
    return dict(ticks=len(data),median=statistics.median(data),p95=pct(data,.95),p99=pct(data,.99),
        maximum=max(data),over50=sum(t>50 for t in data),over100=sum(t>100 for t in data))

def export(name,rows):
    keys=list(dict.fromkeys(k for r in rows for k in r))
    with (root/name).open('w',newline='') as f:
        w=csv.DictWriter(f,keys,restval=0)
        w.writeheader()
        for row in rows:w.writerow({k:round(v,4) if isinstance(v,float) else v for k,v in row.items()})

def read(d):
    a,b=[list(map(int,line.split()[1:])) for line in (d/'stats').read_text().splitlines()]
    elapsed,cpu,alloc,gcs,gc,samp,mem=[y-x for x,y in zip(a,b)]
    dump=[int(ns)/1e6 for ts,ns in re.findall(r'\[(\d+)ms\] Safepoint "ThreadDump".*?Total: (\d+) ns',(d/'vm.log').read_text()) if a[0]<=int(ts)<b[0]]
    rows=list(csv.reader((d/'ticks.csv').open()))
    assert len(rows)==500 and len({r[1] for r in rows})==500
    for _,_,p,t,_ in rows:phases[d.name,p].append(float(t))
    snaps=[json.loads(f.read_text()) for f in sorted((d/'snapshots').glob('*.json'))]
    all_ticks={str(t['number']):t for s in snaps for t in s['spikes']}
    final={str(t['number']):t for t in snaps[-1]['spikes']} if snaps else {}
    replay=json.loads((d/'replay.json').read_text()) if (d/'replay.json').exists() else {}
    prompts=replay.get('investigations') or []
    chosen={str(t['number']):t for ev in prompts for t in ev['ticks']}
    out=dict(run=d.name,**metrics([float(r[3]) for r in rows]),elapsedMS=elapsed,processPct=cpu/elapsed/1e4,
        samplerMS=samp/1e6,samplerPct=samp/elapsed/1e4,totalMB=alloc/1e6,samplerBytes=mem,
        gcCount=gcs,gcMS=gc,dumps=len(dump),dumpHz=len(dump)*1000/elapsed,
        dumpMean=sum(dump)/max(1,len(dump)),dumpP99=pct(dump,.99),dumpMax=max(dump,default=0),
        dumpMS=sum(dump),dumpPct=sum(dump)*100/elapsed,prompts=len(prompts))
    print(d.name, 'first trigger', [t['number'] for t in prompts[0]['ticks']] if prompts else '-')
    for src,ticks in [('archive',all_ticks),('final',final),('eligible',replay.get('eligible',{})),('trigger',chosen),('admitted',{str(t['number']):t for ev in replay.get('admitted') or [] for t in ev['ticks']})]:
        counts=Counter()
        for i,k,p,ms,ids in rows:
            if int(i)<330 or p=='recovery':continue
            counts['injected']+=1
            if k not in ticks:continue
            t=ticks[k]
            traces=t.get('traces') or []
            wall=[tr for tr in traces if tr['path']['event']=='wall']
            def has(tr,name):return 'lab.IncidentLab.'+name in tr['path']['frames']
            counts['retained']+=1
            if p in ('evenLag','oddLag'):
                counts['lagCorrect']+=any(has(tr,p) for tr in wall)
            counts['jfr']+=int(t['jfr'])
            counts['method']+=any(has(tr,p) for tr in wall)
            counts['plugin']+=any(tr['path'].get('plugin')=='IncidentLab' for tr in wall)
            counts['early15']+=any(tr['offsetMs']<15 for tr in wall)
            counts['early30']+=any(tr['offsetMs']<30 for tr in wall)
            counts['light']+=any(tr['path'].get('lockInfoUnavailable') for tr in wall)
            counts['hits']+=sum(tr['hits'] for tr in wall)
            counts['wrongTick']+=any(has(tr,q) for tr in wall for q in incidents if q!=p)
            if p=='onset':
                counts['onset']+=any(has(tr,'onset') for tr in wall)
                counts['bothPhases']+=any(has(tr,'onset') for tr in wall) and any(has(tr,'latePhase') for tr in wall)
            if p=='gcPause':counts['gcEvidence']+=t['gcMs']>0
            if p in ('fileWait','park','monitor','handoff'):
                counts['jfrEvents']+=sum(tr['path']['event'] in ['FileRead','ThreadPark','JavaMonitorEnter'] for tr in traces)
            if ids:
                expected=set(map(int,ids.split('|')))
                counts['ownerExpected']+=len(expected)
                owners={tr['path'].get('owner') for tr in wall}-{None,0}
                workers=[tr for tr in traces if tr['path']['event']=='LockOwnerSample']
                counts['owners']+=len(owners&expected)
                counts['wrongOwners']+=len(owners-expected)
                counts['ownerStacks']+=len({'worker-'+str(o) for o in expected}&{tr['path']['thread'] for tr in workers})
                for q in ['ownerStart','ownerFinish','ownerA','ownerB']:
                    counts[q]+=any(has(tr,q) for tr in workers)
        diagnostic.append(dict(run=d.name,stage=src,**counts))
    return out

incidents={'evenLag','oddLag','cpuSpike','fileWait','databaseWait','monitor','handoff','park','gcPause','deep','onset'}
diagnostic=[]
summary=[read(d) for d in sorted(root.iterdir()) if (d/'ticks.csv').exists()]
export('summary.csv',summary)
export('diagnostics.csv',diagnostic)
export('phases.csv',[dict(run=r,phase=p,**metrics(data)) for (r,p),data in phases.items()])


# Pool tick observations for percentiles. Derive time-weighted rates from original counters.
groups=defaultdict(list)
for r in summary:groups[r['run'][:-1]].append(r)
combined=[]
for mode,runs in groups.items():
    values=[v for (run,p),series in phases.items() if run[:-1]==mode for v in series]
    total=sum(r['elapsedMS'] for r in runs)
    def add(k):return sum(r[k] for r in runs)
    combined.append(dict(mode=mode,**metrics(values),seconds=total/1000,
        cpuPct=sum(r['processPct']*r['elapsedMS'] for r in runs)/total,
        samplerPct=100*add('samplerMS')/total,samplerMS=add('samplerMS'),samplerMB=add('samplerBytes')/1e6,
        totalMB=add('totalMB'),gcCount=add('gcCount'),gcMS=add('gcMS'),dumps=add('dumps'),
        dumpHz=1000*add('dumps')/total,dumpMean=add('dumpMS')/max(1,add('dumps')),
        dumpMax=max(r['dumpMax'] for r in runs),dumpPct=100*add('dumpMS')/total))
export('pooled.csv',combined)
