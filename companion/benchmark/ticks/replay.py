"""Replay saved Paper snapshots through the local dashboard using a Go test overlay."""
import json,os,subprocess,sys
from pathlib import Path
results=Path(sys.argv[1]).resolve()
here=Path(__file__).resolve().parent
repo=here.parents[2]
overlay=results/'overlay.json'
overlay.write_text(json.dumps({'Replace':{str(repo/'ticklab_test.go'):str(here/'replay_test.go.in')}}))
subprocess.run(['go','test','-overlay='+str(overlay),'-count=1','-v','-run','TestSpike|TestTickLabReplay|TestHybrid','.'],
    cwd=repo,env=dict(os.environ,TICK_RESULTS=str(results)),check=True)
